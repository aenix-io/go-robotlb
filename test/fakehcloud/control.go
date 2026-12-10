package fakehcloud

import (
	json "encoding/json/v2"
	"net/http"
	"strconv"
	"strings"
)

// ControlPrefix is where Handler serves the fake's own endpoints.
const ControlPrefix = "/_fake/"

const (
	idKey          = "id"
	maxErrorStatus = 599
)

// FaultSpec is a Fault as the control endpoint takes it: a request matches
// when every field that is set matches.
type FaultSpec struct {
	Method       string      `json:"method"`
	PathSuffix   string      `json:"pathSuffix"`
	BodyContains string      `json:"bodyContains"`
	Times        int         `json:"times"`
	Status       int         `json:"status"`
	Code         string      `json:"code"`
	Header       http.Header `json:"header"`
	Body         string      `json:"body"`
}

// Fault returns the Fault the spec describes, independent of later changes
// to the spec.
func (f *FaultSpec) Fault() Fault {
	spec := *f

	return Fault{
		Match: func(r Request) bool {
			return (spec.Method == "" || r.Method == spec.Method) &&
				strings.HasSuffix(r.Path, spec.PathSuffix) &&
				strings.Contains(r.Body, spec.BodyContains)
		},
		Times:  spec.Times,
		Status: spec.Status,
		Code:   spec.Code,
		Header: spec.Header.Clone(),
		Body:   spec.Body,
	}
}

// Handler serves the API, and under ControlPrefix the endpoints a test in
// another process drives the fake through. A body with a key the endpoint
// does not know is refused with 400 json_error.
//
//	GET    /_fake/health                       200
//	POST   /_fake/balancers                    a schema.LoadBalancer to seed, under a free ID; answers {"id": n}
//	GET    /_fake/balancers                    every balancer
//	POST   /_fake/certificates                 a schema.Certificate to seed, as AddCertificate; answers {"id": n}
//	GET    /_fake/certificates                 every certificate, with its users
//	POST   /_fake/certificates/{id}/issuance   {"status": ..., "reason": ...}, as SetCertificateIssuance; the reason of a failed one is its error message
//	POST   /_fake/primary_ips                  a schema.PrimaryIP to seed, as AddPrimaryIP; answers {"id": n}
//	POST   /_fake/networks                     {"name": ...} with a name, as AddNetwork; answers {"id": n}
//	POST   /_fake/types                        {"name": ..., "maxTargets": n}; a new name, n of 1 or more
//	POST   /_fake/faults                       a FaultSpec with a status from 400 to 599
//	POST   /_fake/actions                      {"runningPolls": n}, as KeepActionsRunning
//	GET    /_fake/journal                      the journal of API requests
//	DELETE /_fake/journal                      clears the journal
func (s *Server) Handler() http.Handler {
	control := http.NewServeMux()
	control.HandleFunc("GET /_fake/health", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	control.HandleFunc("POST /_fake/balancers", s.seedBalancer)
	control.HandleFunc("GET /_fake/balancers", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, s.Balancers())
	})
	control.HandleFunc("POST /_fake/certificates", func(w http.ResponseWriter, r *http.Request) {
		seed(w, r, s.addCertificate)
	})
	control.HandleFunc("GET /_fake/certificates", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, s.Certificates())
	})
	control.HandleFunc("POST /_fake/certificates/{id}/issuance", s.setIssuanceOf)
	control.HandleFunc("POST /_fake/primary_ips", func(w http.ResponseWriter, r *http.Request) {
		seed(w, r, s.addPrimaryIP)
	})
	control.HandleFunc("POST /_fake/networks", s.seedNetwork)
	control.HandleFunc("POST /_fake/types", s.seedType)
	control.HandleFunc("POST /_fake/faults", s.scriptFault)
	control.HandleFunc("POST /_fake/actions", s.setActionPolls)
	control.HandleFunc("GET /_fake/journal", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, s.Journal())
	})
	control.HandleFunc("DELETE /_fake/journal", func(w http.ResponseWriter, _ *http.Request) {
		s.ResetJournal()
		w.WriteHeader(http.StatusNoContent)
	})

	// The API stays out of the control paths, so the control mux answers
	// 404 and 405 for them itself.
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, ControlPrefix) {
			control.ServeHTTP(w, r)

			return
		}

		s.ServeHTTP(w, r)
	})
}

// decodeControl decodes the request body into v, or answers 400 and
// reports false. A key v does not know is refused: names are matched
// case-sensitively, and a misspelt one would leave its field empty.
func decodeControl(w http.ResponseWriter, r *http.Request, v any) bool {
	err := json.UnmarshalRead(r.Body, v, json.RejectUnknownMembers(true))
	if err != nil {
		writeError(w, http.StatusBadRequest, codeJSONError, err.Error())

		return false
	}

	return true
}

func (s *Server) seedBalancer(w http.ResponseWriter, r *http.Request) {
	seed(w, r, s.addBalancer)
}

// seed decodes a T from the request body, seeds it with add and answers
// its ID, or 400 when add refuses it.
func seed[T any](w http.ResponseWriter, r *http.Request, add func(*T) (int64, error)) {
	var item T
	if !decodeControl(w, r, &item) {
		return
	}

	seeded, err := add(&item)
	if err != nil {
		invalidInput("%v", err).write(w)

		return
	}

	writeJSON(w, http.StatusCreated, map[string]int64{idKey: seeded})
}

func (s *Server) setIssuanceOf(w http.ResponseWriter, r *http.Request) {
	var issuance struct {
		Status string `json:"status"`
		Reason string `json:"reason"`
	}
	if !decodeControl(w, r, &issuance) {
		return
	}

	id, err := strconv.ParseInt(r.PathValue(idKey), 10, 64)
	if err == nil {
		err = s.setIssuance(id, issuance.Status, issuance.Reason)
	}

	if err != nil {
		invalidInput("%v", err).write(w)

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) seedNetwork(w http.ResponseWriter, r *http.Request) {
	var seed struct {
		Name string `json:"name"`
	}
	if !decodeControl(w, r, &seed) {
		return
	}

	seeded, err := s.addNetwork(seed.Name, defaultSubnet())
	if err != nil {
		invalidInput("%v", err).write(w)

		return
	}

	writeJSON(w, http.StatusCreated, map[string]int64{idKey: seeded})
}

func (s *Server) seedType(w http.ResponseWriter, r *http.Request) {
	var seed struct {
		Name       string `json:"name"`
		MaxTargets int    `json:"maxTargets"`
	}
	if !decodeControl(w, r, &seed) {
		return
	}

	err := s.AddType(seed.Name, seed.MaxTargets)
	if err != nil {
		invalidInput("%v", err).write(w)

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) scriptFault(w http.ResponseWriter, r *http.Request) {
	var spec FaultSpec
	if !decodeControl(w, r, &spec) {
		return
	}

	err := checkFault(spec.Status, spec.Times)
	if err != nil {
		invalidInput("%v", err).write(w)

		return
	}

	s.Fail(spec.Fault())
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) setActionPolls(w http.ResponseWriter, r *http.Request) {
	var spec struct {
		RunningPolls int `json:"runningPolls"`
	}
	if decodeControl(w, r, &spec) {
		s.KeepActionsRunning(spec.RunningPolls)
		w.WriteHeader(http.StatusNoContent)
	}
}
