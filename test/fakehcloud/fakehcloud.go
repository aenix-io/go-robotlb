// Package fakehcloud is an in-memory Hetzner Cloud API: the load balancer,
// load balancer type, location, network, Primary IP, certificate and
// action endpoints, served by an http.Handler for the real hcloud-go
// client. It keeps a journal of every request, can be seeded with existing
// resources, and answers scripted faults.
package fakehcloud

import (
	"bytes"
	"cmp"
	"crypto/rand"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/hetznercloud/hcloud-go/v2/hcloud/schema"
)

// Request is one request the fake received.
type Request struct {
	Method    string     `json:"method"`
	Path      string     `json:"path"`
	Query     url.Values `json:"query"`
	Body      string     `json:"body"`
	UserAgent string     `json:"userAgent"`
}

// Mutating reports whether the request asks for a change.
func (r Request) Mutating() bool {
	return r.Method != http.MethodGet
}

// Fault answers matching requests with an error instead of handling them.
type Fault struct {
	// Match selects the requests the fault answers; nil matches every one.
	Match func(Request) bool
	// Times is how many matching requests the fault answers; 0 is all.
	Times  int
	Status int
	Code   string
	Header http.Header
	// Body, when set, is sent as text/html instead of the API's JSON error,
	// as a proxy in front of the API would answer.
	Body string
}

// Call matches requests with method whose path ends in pathSuffix.
func Call(method, pathSuffix string) func(Request) bool {
	return func(r Request) bool {
		return r.Method == method && strings.HasSuffix(r.Path, pathSuffix)
	}
}

const (
	defaultType = "lb11"
	// defaultMaxServices is how many services defaultType holds.
	defaultMaxServices = 5
	defaultLocation    = "hel1"
	roundRobin         = "round_robin"
	leastConnections   = "least_connections"
	targetIP           = "ip"
	statusSuccess      = "success"
	codeJSONError      = "json_error"
	codeLimitExceeded  = "resource_limit_exceeded"
	nameUsed           = "name is already used"
	defaultPerPage     = 25
	// createdUnix is when every seeded and created resource was created.
	createdUnix = 1767225600
)

type action struct {
	schema.Action

	pollsLeft int
}

// Server is the fake API. The zero value is not usable; call New.
type Server struct {
	mu           sync.Mutex
	mux          *http.ServeMux
	nextID       int64
	balancers    map[int64]*schema.LoadBalancer
	types        []schema.LoadBalancerType
	networks     []schema.Network
	primaryIPs   map[int64]*schema.PrimaryIP
	certificates map[int64]*schema.Certificate
	actions      map[int64]*action
	actionPolls  int
	journal      []Request
	faults       []*Fault
}

// New returns a fake with the lb11, lb21 and lb31 balancer types, their
// real target and service limits, and nothing else.
func New() *Server {
	server := &Server{
		mux:          http.NewServeMux(),
		balancers:    map[int64]*schema.LoadBalancer{},
		primaryIPs:   map[int64]*schema.PrimaryIP{},
		certificates: map[int64]*schema.Certificate{},
		actions:      map[int64]*action{},
	}

	for _, lbType := range []struct {
		name                    string
		maxTargets, maxServices int
	}{{defaultType, 25, defaultMaxServices}, {"lb21", 75, 15}, {"lb31", 150, 30}} {
		server.types = append(server.types, schema.LoadBalancerType{
			ID: server.newID(), Name: lbType.name, MaxTargets: lbType.maxTargets, MaxServices: lbType.maxServices,
		})
	}

	server.mux.HandleFunc("GET /load_balancers", server.listBalancers)
	server.mux.HandleFunc("GET /load_balancers/{id}", server.getBalancer)
	server.mux.HandleFunc("POST /load_balancers", server.createBalancer)
	server.mux.HandleFunc("PUT /load_balancers/{id}", server.updateBalancer)
	server.mux.HandleFunc("DELETE /load_balancers/{id}", server.deleteBalancer)
	server.mux.HandleFunc("POST /load_balancers/{id}/actions/{command}", server.balancerAction)
	server.mux.HandleFunc("GET /load_balancer_types", server.listTypes)
	server.mux.HandleFunc("GET /locations", listLocations)
	server.mux.HandleFunc("GET /networks", server.listNetworks)
	server.mux.HandleFunc("GET /actions", server.listActions)
	server.mux.HandleFunc("GET /primary_ips", server.listPrimaryIPs)
	server.mux.HandleFunc("GET /primary_ips/{id}", server.getPrimaryIP)
	server.mux.HandleFunc("GET /certificates", server.listCertificates)
	server.mux.HandleFunc("GET /certificates/{id}", server.getCertificate)
	server.mux.HandleFunc("POST /certificates", server.createCertificate)
	server.mux.HandleFunc("DELETE /certificates/{id}", server.deleteCertificate)
	server.mux.HandleFunc("POST /certificates/{id}/actions/retry", server.retryCertificate)

	return server
}

// ServeHTTP records the request, answers it with the first matching fault,
// or else handles it.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, codeJSONError, err.Error())

		return
	}

	request := Request{Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(), Body: string(body), UserAgent: r.UserAgent()}

	fault := s.record(request)
	if fault != nil {
		maps.Copy(w.Header(), fault.Header)

		if fault.Body != "" {
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(fault.Status)
			_, _ = io.WriteString(w, fault.Body)

			return
		}

		writeError(w, fault.Status, fault.Code, "scripted fault")

		return
	}

	r.Body = io.NopCloser(bytes.NewReader(body))

	// Handler only finds the route; ServeHTTP of the mux also fills in the
	// path values the handlers read.
	handler, pattern := s.mux.Handler(r)
	if pattern == "" {
		writeUnrouted(w, r, handler)

		return
	}

	s.mux.ServeHTTP(w, r)
}

// writeUnrouted answers a request no route takes with the API's JSON
// error, in place of the plain text of handler, which the mux returns for
// it. The code for a method a path does not take is the fake's choice.
func writeUnrouted(w http.ResponseWriter, r *http.Request, handler http.Handler) {
	recorded := &statusRecorder{header: http.Header{}}
	handler.ServeHTTP(recorded, r)

	if recorded.status == http.StatusMethodNotAllowed {
		w.Header().Set("Allow", recorded.header.Get("Allow"))
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", r.Method+" is not allowed on "+r.URL.Path)

		return
	}

	writeError(w, http.StatusNotFound, "not_found", r.URL.Path+" not found")
}

// statusRecorder keeps the status and headers a handler writes.
type statusRecorder struct {
	header http.Header
	status int
}

func (r *statusRecorder) Header() http.Header { return r.header }

func (r *statusRecorder) Write(body []byte) (int, error) { return len(body), nil }

func (r *statusRecorder) WriteHeader(status int) { r.status = status }

// canonical copies header with canonical keys, so that a key written in
// another case still replaces the header the fake sets itself.
func canonical(header http.Header) http.Header {
	out := http.Header{}

	for key, values := range header {
		for _, value := range values {
			out.Add(key, value)
		}
	}

	return out
}

// Fail adds a fault; faults are tried in the order they were added. It
// panics on negative Times and on a Status outside 400 to 599.
func (s *Server) Fail(fault Fault) {
	err := checkFault(fault.Status, fault.Times)
	if err != nil {
		panic(err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	fault.Header = canonical(fault.Header)
	s.faults = append(s.faults, &fault)
}

// KeepActionsRunning makes every action created from now on report running
// for the given number of GET /actions polls before it succeeds; 0 makes
// actions succeed at once.
func (s *Server) KeepActionsRunning(polls int) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.actionPolls = polls
}

// Journal returns every request received so far, in order.
func (s *Server) Journal() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()

	return slices.Clone(s.journal)
}

// Mutations returns the requests of the journal that ask for a change.
func (s *Server) Mutations() []Request {
	return slices.DeleteFunc(s.Journal(), func(r Request) bool { return !r.Mutating() })
}

// ResetJournal forgets every request received so far.
func (s *Server) ResetJournal() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.journal = nil
}

// AddType adds a balancer type that holds as many services as lb11, or
// fails when it has no name, no room for a target, or the name of a type
// that exists.
func (s *Server) AddType(name string, maxTargets int) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if name == "" || maxTargets < 1 {
		return errors.Errorf("a balancer type needs a name and room for a target, not %q with %d", name, maxTargets)
	}

	if _, ok := s.typeByName(name); ok {
		return errors.Errorf("a balancer type named %q exists", name)
	}

	s.types = append(s.types, schema.LoadBalancerType{ID: s.newID(), Name: name, MaxTargets: maxTargets, MaxServices: defaultMaxServices})

	return nil
}

const (
	euCentral         = "eu-central"
	subnetCloud       = "cloud"
	correlationHeader = "X-Correlation-ID"
)

// defaultSubnet is the subnet of a network seeded by name.
func defaultSubnet() schema.NetworkSubnet {
	return schema.NetworkSubnet{Type: subnetCloud, IPRange: "10.0.0.0/24", NetworkZone: euCentral}
}

// AddNetwork adds a private network with a cloud subnet in eu-central, the
// zone of the default location, and returns its ID. Names need not be
// unique, so a test can seed an ambiguous one, but it panics on an empty
// name. AddNetworkInZones without zones adds one without a subnet.
func (s *Server) AddNetwork(name string) int64 {
	id, err := s.addNetwork(name, defaultSubnet())
	if err != nil {
		panic(err)
	}

	return id
}

// AddNetworkInZones adds a private network as AddNetwork does, with one
// cloud subnet in each of zones instead, and returns its ID.
func (s *Server) AddNetworkInZones(name string, zones ...string) int64 {
	subnets := make([]schema.NetworkSubnet, 0, len(zones))
	for i, zone := range zones {
		subnets = append(subnets, schema.NetworkSubnet{Type: subnetCloud, IPRange: fmt.Sprintf("10.0.%d.0/24", i), NetworkZone: zone})
	}

	id, err := s.addNetwork(name, subnets...)
	if err != nil {
		panic(err)
	}

	return id
}

// AddBalancer seeds a copy of seed without the API's checks, so a test can
// set up states the API would refuse to create, such as two balancers of
// one name. Zero fields get defaults: an ID, type lb11, location hel1,
// round_robin, a public interface with addresses, empty labels and the
// creation time, and a service without a health check gets the one a
// created service has. It returns the ID, and panics when another balancer
// has the seed's ID or the ID is one claimID refuses.
func (s *Server) AddBalancer(seed *schema.LoadBalancer) int64 {
	id, err := s.addBalancer(seed)
	if err != nil {
		panic(err)
	}

	return id
}

// Balancer returns a copy of the balancer with id.
func (s *Server) Balancer(id int64) (schema.LoadBalancer, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	balancer, ok := s.balancers[id]
	if !ok {
		return schema.LoadBalancer{}, false
	}

	return clone(balancer), true
}

// Balancers returns copies of every balancer, ordered by ID.
func (s *Server) Balancers() []schema.LoadBalancer {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.sortedBalancers()
}

func (s *Server) addNetwork(name string, subnets ...schema.NetworkSubnet) (int64, error) {
	if name == "" {
		return 0, errors.New("a network needs a name")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	id := s.newID()
	s.networks = append(s.networks, schema.Network{ID: id, Name: name, IPRange: "10.0.0.0/16", Subnets: subnets, Created: createdAt()})

	return id, nil
}

func (s *Server) addBalancer(seed *schema.LoadBalancer) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, taken := s.balancers[seed.ID]; taken {
		return 0, errors.Errorf("balancer %d exists", seed.ID)
	}

	balancer := clone(seed)

	var err error

	balancer.ID, err = s.claimID(balancer.ID)
	if err != nil {
		return 0, err
	}

	if balancer.LoadBalancerType.Name == "" {
		balancer.LoadBalancerType.Name = defaultType
	}

	if lbType, ok := s.typeByName(balancer.LoadBalancerType.Name); ok {
		balancer.LoadBalancerType = lbType
	}

	if balancer.Location.Name == "" {
		balancer.Location.Name = defaultLocation
	}

	if location, ok := locationByName(balancer.Location.Name); ok {
		balancer.Location = location
	}

	if balancer.Algorithm.Type == "" {
		balancer.Algorithm.Type = roundRobin
	}

	if balancer.PublicNet.IPv4.IP == "" {
		balancer.PublicNet = publicNet(balancer.ID)
	}

	if balancer.Labels == nil {
		balancer.Labels = map[string]string{}
	}

	for i := range balancer.Services {
		svc := &balancer.Services[i]
		if svc.HealthCheck == nil {
			svc.HealthCheck = defaultHealthCheck(svc.DestinationPort)
		}
	}

	if balancer.Created.IsZero() {
		balancer.Created = createdAt()
	}

	s.balancers[balancer.ID] = &balancer

	return balancer.ID, nil
}

// record journals request and returns the fault that answers it, if any.
// A matcher may panic, so the lock is released by defer.
func (s *Server) record(request Request) *Fault {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.journal = append(s.journal, request)

	return s.takeFault(request)
}

// caller holds mu.
func (s *Server) takeFault(request Request) *Fault {
	for i, fault := range s.faults {
		if fault.Match != nil && !fault.Match(request) {
			continue
		}

		if fault.Times > 0 {
			fault.Times--
			if fault.Times == 0 {
				s.faults = slices.Delete(s.faults, i, i+1)
			}
		}

		return fault
	}

	return nil
}

// caller holds mu.
func (s *Server) sortedBalancers() []schema.LoadBalancer {
	all := make([]schema.LoadBalancer, 0, len(s.balancers))
	for _, balancer := range s.balancers {
		all = append(all, clone(balancer))
	}

	slices.SortFunc(all, func(a, b schema.LoadBalancer) int { return cmp.Compare(a.ID, b.ID) })

	return all
}

// caller holds mu.
func (s *Server) newID() int64 {
	s.nextID++

	return s.nextID
}

// maxSeedID is the largest ID a seed may take, so that the IDs the fake
// hands out after it never wrap.
const maxSeedID = math.MaxInt64 - 1<<32

// claimID returns seedID, or a new ID when it is 0, and keeps the IDs
// handed out later above it. It refuses a seedID above maxSeedID. caller
// holds mu.
func (s *Server) claimID(seedID int64) (int64, error) {
	if seedID == 0 {
		return s.newID(), nil
	}

	if seedID > maxSeedID {
		return 0, errors.Errorf("ID %d leaves no room for the IDs after it; a seed takes %d at most", seedID, maxSeedID)
	}

	s.nextID = max(s.nextID, seedID)

	return seedID, nil
}

// caller holds mu.
func (s *Server) typeByName(name string) (schema.LoadBalancerType, bool) {
	i := slices.IndexFunc(s.types, func(t schema.LoadBalancerType) bool { return t.Name == name })
	if i < 0 {
		return schema.LoadBalancerType{}, false
	}

	return s.types[i], true
}

// caller holds mu.
func (s *Server) newAction(command string, balancerID int64) schema.Action {
	return s.newActionOn(command, balancerID, "load_balancer")
}

// caller holds mu.
func (s *Server) newActionOn(command string, resourceID int64, resourceType string) schema.Action {
	finished := createdAt()
	act := &action{
		ID:        s.newID(),
		Command:   command,
		Status:    statusSuccess,
		Progress:  100,
		Started:   createdAt(),
		Finished:  &finished,
		Resources: []schema.ActionResourceReference{{ID: resourceID, Type: resourceType}},
		pollsLeft: s.actionPolls,
	}

	if act.pollsLeft > 0 {
		act.Status = "running"
		act.Progress = 0
		act.Finished = nil
	}

	s.actions[act.ID] = act

	return act.Action
}

func (s *Server) listActions(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()

	found := []schema.Action{}

	for _, raw := range r.URL.Query()["id"] {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			continue
		}

		act, ok := s.actions[id]
		if !ok {
			continue
		}

		if act.pollsLeft > 0 {
			act.pollsLeft--
			if act.pollsLeft == 0 {
				finished := createdAt()
				act.Status = statusSuccess
				act.Progress = 100
				act.Finished = &finished
			}
		}

		found = append(found, act.Action)
	}

	writePage(w, r, "actions", found)
}

func (s *Server) listTypes(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()

	name := r.URL.Query().Get("name")
	found := slices.DeleteFunc(slices.Clone(s.types), func(t schema.LoadBalancerType) bool {
		return name != "" && t.Name != name
	})

	writePage(w, r, "load_balancer_types", found)
}

func listLocations(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	found := slices.DeleteFunc(locations(), func(l schema.Location) bool { return name != "" && l.Name != name })

	writePage(w, r, "locations", found)
}

func (s *Server) listNetworks(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()

	name := r.URL.Query().Get("name")
	found := slices.DeleteFunc(slices.Clone(s.networks), func(n schema.Network) bool {
		return name != "" && n.Name != name
	})

	writePage(w, r, "networks", found)
}

// IPTarget returns an IP target as the API reports one.
func IPTarget(ip string) schema.LoadBalancerTarget {
	return schema.LoadBalancerTarget{Type: targetIP, IP: &schema.LoadBalancerTargetIP{IP: ip}}
}

// ServerTarget returns a server target as the API reports one.
func ServerTarget(id int64) schema.LoadBalancerTarget {
	return schema.LoadBalancerTarget{Type: "server", Server: &schema.LoadBalancerTargetServer{ID: id}}
}

// LabelSelectorTarget returns a label selector target as the API reports
// one.
func LabelSelectorTarget(selector string) schema.LoadBalancerTarget {
	return schema.LoadBalancerTarget{
		Type:          "label_selector",
		LabelSelector: &schema.LoadBalancerTargetLabelSelector{Selector: selector},
	}
}

// checkFault refuses a fault the API could not answer with: a status that
// is not an error, or a negative number of times.
func checkFault(status, times int) error {
	if times < 0 || status < http.StatusBadRequest || status > maxErrorStatus {
		return errors.Errorf("a fault needs a status from 400 to 599 and times of 0 or more, not status %d and times %d", status, times)
	}

	return nil
}

func createdAt() time.Time {
	return time.Unix(createdUnix, 0).UTC()
}

// writePage answers a list request with the page the query asks for and
// the API's pagination meta.
func writePage[T any](w http.ResponseWriter, r *http.Request, key string, items []T) {
	page, err := strconv.Atoi(r.URL.Query().Get("page"))
	if err != nil || page < 1 {
		page = 1
	}

	perPage, err := strconv.Atoi(r.URL.Query().Get("per_page"))
	if err != nil || perPage < 1 {
		perPage = defaultPerPage
	}

	// Written so that no page or per_page a client sends overflows.
	lastPage := max(1, (len(items)-1)/perPage+1)
	start := len(items)

	if page <= lastPage {
		start = (page - 1) * perPage
	}

	end := start + min(perPage, len(items)-start)

	pagination := schema.MetaPagination{Page: page, PerPage: perPage, LastPage: lastPage, TotalEntries: len(items)}
	if page > 1 {
		pagination.PreviousPage = page - 1
	}

	if page < lastPage {
		pagination.NextPage = page + 1
	}

	writeJSON(w, http.StatusOK, map[string]any{
		key:    items[start:end],
		"meta": schema.Meta{Pagination: &pagination},
	})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	// A journalled path or body may hold bytes that are not UTF-8; they
	// go out as U+FFFD instead of cutting the answer after its status.
	_ = json.MarshalWrite(w, body, jsontext.AllowInvalidUTF8(true))
}

// writeError answers with the API's error and, as the API does, an
// X-Correlation-Id of its own unless a fault scripted one.
func writeError(w http.ResponseWriter, status int, code, message string) {
	if w.Header().Get(correlationHeader) == "" {
		w.Header().Set(correlationHeader, rand.Text())
	}

	writeJSON(w, status, schema.ErrorResponse{Error: schema.Error{Code: code, Message: message}})
}

// clone copies balancer through JSON. A copy keeps nil slices and maps
// nil, where the API's own encoding writes [] and {}.
func clone(balancer *schema.LoadBalancer) schema.LoadBalancer {
	return deepCopy(balancer)
}

func deepCopy[T any](value *T) T {
	data, err := json.Marshal(value, json.FormatNilSliceAsNull(true), json.FormatNilMapAsNull(true))
	if err != nil {
		panic(err)
	}

	var out T

	err = json.Unmarshal(data, &out)
	if err != nil {
		panic(err)
	}

	return out
}

// locations are the Hetzner Cloud locations and their network zones; the
// first location of a zone is where a balancer created in the zone goes.
func locations() []schema.Location {
	all := []schema.Location{
		{Name: "fsn1", NetworkZone: euCentral},
		{Name: "nbg1", NetworkZone: euCentral},
		{Name: defaultLocation, NetworkZone: euCentral},
		{Name: "ash", NetworkZone: "us-east"},
		{Name: "hil", NetworkZone: "us-west"},
		{Name: "sin", NetworkZone: "ap-southeast"},
	}

	for i := range all {
		all[i].ID = int64(i + 1)
	}

	return all
}

func locationByName(name string) (schema.Location, bool) {
	all := locations()

	i := slices.IndexFunc(all, func(l schema.Location) bool { return l.Name == name })
	if i < 0 {
		return schema.Location{}, false
	}

	return all[i], true
}

func firstLocationOfZone(zone string) (schema.Location, bool) {
	all := locations()

	i := slices.IndexFunc(all, func(l schema.Location) bool { return l.NetworkZone == zone })
	if i < 0 {
		return schema.Location{}, false
	}

	return all[i], true
}
