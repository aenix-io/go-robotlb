package fakehcloud

import (
	"cmp"
	json "encoding/json/v2"
	"maps"
	"net/http"
	"slices"
	"strconv"

	"github.com/cockroachdb/errors"
	"github.com/hetznercloud/hcloud-go/v2/hcloud/schema"
)

const (
	certificateUploaded = "uploaded"
	certificateManaged  = "managed"
	issuancePending     = "pending"
	issuanceCompleted   = "completed"
	issuanceFailed      = "failed"
)

// AddCertificate seeds a copy of seed. Zero fields get defaults: an ID,
// type uploaded, a managed certificate already issued, empty labels and
// the creation time. It returns the ID, and panics when another
// certificate has the seed's ID or the ID is one claimID refuses.
func (s *Server) AddCertificate(seed *schema.Certificate) int64 {
	id, err := s.addCertificate(seed)
	if err != nil {
		panic(err)
	}

	return id
}

func (s *Server) addCertificate(seed *schema.Certificate) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, taken := s.certificates[seed.ID]; taken {
		return 0, errors.Errorf("certificate %d exists", seed.ID)
	}

	certificate := deepCopy(seed)

	var err error

	certificate.ID, err = s.claimID(certificate.ID)
	if err != nil {
		return 0, err
	}

	if certificate.Type == "" {
		certificate.Type = certificateUploaded
	}

	if certificate.Type == certificateManaged && certificate.Status == nil {
		certificate.Status = &schema.CertificateStatusRef{Issuance: issuanceCompleted}
	}

	if certificate.Labels == nil {
		certificate.Labels = map[string]string{}
	}

	if certificate.Created.IsZero() {
		certificate.Created = createdAt()
	}

	s.certificates[certificate.ID] = &certificate

	return certificate.ID, nil
}

// Certificate returns a copy of the certificate with id.
func (s *Server) Certificate(id int64) (schema.Certificate, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	certificate, ok := s.certificates[id]
	if !ok {
		return schema.Certificate{}, false
	}

	return s.withUsers(certificate), true
}

// Certificates returns copies of every certificate, ordered by ID.
func (s *Server) Certificates() []schema.Certificate {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.sortedCertificates()
}

// SetCertificateIssuance sets the issuance status of the managed
// certificate with id: pending, completed or failed.
func (s *Server) SetCertificateIssuance(certificateID int64, status string) error {
	return s.setIssuance(certificateID, status, "")
}

// setIssuance sets the issuance as SetCertificateIssuance does; reason,
// when the issuance failed, is the message of its error.
func (s *Server) setIssuance(certificateID int64, status, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	certificate, ok := s.certificates[certificateID]
	if !ok || certificate.Type != certificateManaged {
		return errors.Errorf("no managed certificate has ID %d", certificateID)
	}

	if status != issuancePending && status != issuanceCompleted && status != issuanceFailed {
		return errors.Errorf("issuance is pending, completed or failed, not %q", status)
	}

	certificate.Status = &schema.CertificateStatusRef{Issuance: status}
	if status == issuanceFailed && reason != "" {
		certificate.Status.Error = &schema.Error{Message: reason}
	}

	return nil
}

// caller holds mu.
func (s *Server) sortedCertificates() []schema.Certificate {
	all := make([]schema.Certificate, 0, len(s.certificates))
	for _, certificate := range s.certificates {
		all = append(all, s.withUsers(certificate))
	}

	slices.SortFunc(all, func(a, b schema.Certificate) int { return cmp.Compare(a.ID, b.ID) })

	return all
}

// withUsers copies certificate with the balancers that use it. caller
// holds mu.
func (s *Server) withUsers(certificate *schema.Certificate) schema.Certificate {
	out := deepCopy(certificate)
	out.UsedBy = []schema.CertificateUsedByRef{}

	balancers := s.sortedBalancers()
	for i := range balancers {
		if usesCertificate(&balancers[i], certificate.ID) {
			out.UsedBy = append(out.UsedBy, schema.CertificateUsedByRef{ID: balancers[i].ID, Type: "load_balancer"})
		}
	}

	return out
}

func usesCertificate(balancer *schema.LoadBalancer, id int64) bool {
	for _, svc := range balancer.Services {
		if svc.HTTP != nil && slices.Contains(svc.HTTP.Certificates, id) {
			return true
		}
	}

	return false
}

func (s *Server) listCertificates(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()

	name := r.URL.Query().Get("name")
	found := []schema.Certificate{}

	all := s.sortedCertificates()
	for i := range all {
		ok, apiErr := matchesSelector(all[i].Labels, r.URL.Query().Get("label_selector"))
		if apiErr != nil {
			apiErr.write(w)

			return
		}

		if ok && (name == "" || all[i].Name == name) {
			found = append(found, all[i])
		}
	}

	writePage(w, r, "certificates", found)
}

// caller holds mu.
func (s *Server) certificateFromPath(r *http.Request) (*schema.Certificate, *apiError) {
	raw := r.PathValue("id")

	certificateID, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return nil, invalidInput("invalid id %q", raw)
	}

	certificate, ok := s.certificates[certificateID]
	if !ok {
		return nil, notFound("certificate with ID %d not found", certificateID)
	}

	return certificate, nil
}

func (s *Server) getCertificate(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()

	certificate, apiErr := s.certificateFromPath(r)
	if apiErr != nil {
		apiErr.write(w)

		return
	}

	writeJSON(w, http.StatusOK, schema.CertificateGetResponse{Certificate: s.withUsers(certificate)})
}

// createCertificate creates a managed certificate, pending until
// SetCertificateIssuance; the fake does not take uploads.
func (s *Server) createCertificate(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var req schema.CertificateCreateRequest

	err := json.UnmarshalRead(r.Body, &req)
	if err != nil {
		writeError(w, http.StatusBadRequest, codeJSONError, err.Error())

		return
	}

	apiErr := s.checkCertificate(&req)
	if apiErr != nil {
		apiErr.write(w)

		return
	}

	certificate := &schema.Certificate{
		ID:          s.newID(),
		Name:        req.Name,
		Labels:      map[string]string{},
		Type:        certificateManaged,
		Created:     createdAt(),
		DomainNames: slices.Clone(req.DomainNames),
		Status:      &schema.CertificateStatusRef{Issuance: issuancePending},
	}

	if req.Labels != nil {
		certificate.Labels = maps.Clone(*req.Labels)
	}

	s.certificates[certificate.ID] = certificate
	act := s.newActionOn("create_certificate", certificate.ID, "certificate")

	writeJSON(w, http.StatusCreated, schema.CertificateCreateResponse{Certificate: s.withUsers(certificate), Action: &act})
}

// caller holds mu.
func (s *Server) checkCertificate(req *schema.CertificateCreateRequest) *apiError {
	switch {
	case req.Name == "":
		return invalidInput("name is required")
	case req.Type != certificateManaged:
		return invalidInput("the fake creates only managed certificates")
	case len(req.DomainNames) == 0:
		return invalidInput("a managed certificate needs domain_names")
	}

	for _, certificate := range s.certificates {
		if certificate.Name == req.Name {
			return nameConflict()
		}
	}

	return nil
}

func (s *Server) deleteCertificate(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()

	certificate, apiErr := s.certificateFromPath(r)
	if apiErr != nil {
		apiErr.write(w)

		return
	}

	// The fake's choice: refusing to delete a certificate in use catches
	// a caller that deletes before it switches the listeners away.
	for _, balancer := range s.balancers {
		if usesCertificate(balancer, certificate.ID) {
			writeError(w, http.StatusUnprocessableEntity, "resource_in_use", "the certificate is used by a load balancer")

			return
		}
	}

	delete(s.certificates, certificate.ID)
	w.WriteHeader(http.StatusNoContent)
}

// retryCertificate starts the issuance of a managed certificate whose
// issuance failed over: it is pending again.
func (s *Server) retryCertificate(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()

	certificate, apiErr := s.certificateFromPath(r)
	if apiErr != nil {
		apiErr.write(w)

		return
	}

	if certificate.Type != certificateManaged || certificate.Status == nil || certificate.Status.Issuance != issuanceFailed {
		invalidInput("only a managed certificate whose issuance failed can be retried").write(w)

		return
	}

	certificate.Status = &schema.CertificateStatusRef{Issuance: issuancePending}
	act := s.newActionOn("issue_certificate", certificate.ID, "certificate")

	writeJSON(w, http.StatusCreated, schema.ActionGetResponse{Action: act})
}
