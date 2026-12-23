package fakehcloud

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/hetznercloud/hcloud-go/v2/hcloud/schema"
)

const ipOctets = 256

// apiError is an error answer of the API.
type apiError struct {
	status  int
	code    string
	message string
}

func (e *apiError) write(w http.ResponseWriter) {
	writeError(w, e.status, e.code, e.message)
}

func invalidInput(format string, args ...any) *apiError {
	return &apiError{http.StatusBadRequest, "invalid_input", fmt.Sprintf(format, args...)}
}

func notFound(format string, args ...any) *apiError {
	return &apiError{http.StatusNotFound, "not_found", fmt.Sprintf(format, args...)}
}

func decode(body []byte, v any) *apiError {
	err := json.Unmarshal(body, v)
	if err != nil {
		return &apiError{http.StatusBadRequest, codeJSONError, err.Error()}
	}

	return nil
}

func publicNet(id int64) schema.LoadBalancerPublicNet {
	return schema.LoadBalancerPublicNet{
		Enabled: true,
		IPv4:    schema.LoadBalancerPublicNetIPv4{IP: fmt.Sprintf("203.0.113.%d", id%ipOctets)},
		IPv6:    schema.LoadBalancerPublicNetIPv6{IP: fmt.Sprintf("2001:db8::%x", id)},
	}
}

// matchesSelector supports the key=value and key forms, joined by commas.
func matchesSelector(labels map[string]string, selector string) (bool, *apiError) {
	if selector == "" {
		return true, nil
	}

	for term := range strings.SplitSeq(selector, ",") {
		key, value, hasValue := strings.Cut(term, "=")
		if strings.ContainsAny(key, "!<> ") {
			return false, invalidInput("the fake supports only key and key=value selectors, got %q", term)
		}

		got, ok := labels[key]
		if !ok || hasValue && got != value {
			return false, nil
		}
	}

	return true, nil
}

func (s *Server) listBalancers(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()

	name := r.URL.Query().Get("name")
	all := s.sortedBalancers()
	found := []schema.LoadBalancer{}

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

	writePage(w, r, "load_balancers", found)
}

// caller holds mu.
func (s *Server) balancerFromPath(r *http.Request) (*schema.LoadBalancer, *apiError) {
	raw := r.PathValue("id")

	balancerID, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return nil, invalidInput("invalid id %q", raw)
	}

	balancer, ok := s.balancers[balancerID]
	if !ok {
		return nil, notFound("load balancer with ID %d not found", balancerID)
	}

	return balancer, nil
}

// caller holds mu.
func (s *Server) nameTaken(name string, except int64) bool {
	for id, balancer := range s.balancers {
		if id != except && balancer.Name == name {
			return true
		}
	}

	return false
}

func (s *Server) getBalancer(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()

	balancer, apiErr := s.balancerFromPath(r)
	if apiErr != nil {
		apiErr.write(w)

		return
	}

	writeJSON(w, http.StatusOK, schema.LoadBalancerGetResponse{LoadBalancer: clone(balancer)})
}

func (s *Server) createBalancer(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var req schema.LoadBalancerCreateRequest

	balancer, apiErr := s.newBalancer(r, &req)
	if apiErr != nil {
		apiErr.write(w)

		return
	}

	s.balancers[balancer.ID] = balancer

	writeJSON(w, http.StatusCreated, schema.LoadBalancerCreateResponse{
		LoadBalancer: clone(balancer),
		Action:       s.newAction("create_load_balancer", balancer.ID),
	})
}

// caller holds mu.
func (s *Server) newBalancer(r *http.Request, req *schema.LoadBalancerCreateRequest) (*schema.LoadBalancer, *apiError) {
	err := json.UnmarshalRead(r.Body, req)
	if err != nil {
		return nil, &apiError{http.StatusBadRequest, codeJSONError, err.Error()}
	}

	apiErr := s.checkCreate(req)
	if apiErr != nil {
		return nil, apiErr
	}

	lbType, ok := s.typeByName(req.LoadBalancerType.Name)
	if !ok {
		return nil, invalidInput("unknown load balancer type %q", req.LoadBalancerType.Name)
	}

	balancer := &schema.LoadBalancer{
		ID:               s.newID(),
		Name:             req.Name,
		LoadBalancerType: lbType,
		Algorithm:        schema.LoadBalancerAlgorithm{Type: roundRobin},
		Labels:           map[string]string{},
		Created:          createdAt(),
	}

	balancer.Location, apiErr = placement(req)
	if apiErr != nil {
		return nil, apiErr
	}

	if req.Algorithm != nil {
		balancer.Algorithm.Type = req.Algorithm.Type
	}

	if req.Labels != nil {
		balancer.Labels = maps.Clone(*req.Labels)
	}

	balancer.PublicNet = publicNet(balancer.ID)
	balancer.PublicNet.Enabled = req.PublicInterface == nil || *req.PublicInterface

	if req.Network != nil {
		apiErr = s.attach(balancer, *req.Network, nil)
		if apiErr != nil {
			return nil, apiErr
		}
	}

	apiErr = s.assignPrimaryIPs(balancer, req)
	if apiErr != nil {
		return nil, apiErr
	}

	return balancer, nil
}

// placement is the location a create request puts its balancer in: the
// location it names, else the first location of the network zone it
// names, else hel1.
func placement(req *schema.LoadBalancerCreateRequest) (schema.Location, *apiError) {
	switch {
	case req.Location != nil:
		location, ok := locationByName(*req.Location)
		if !ok {
			return schema.Location{}, invalidInput("unknown location %q", *req.Location)
		}

		return location, nil
	case req.NetworkZone != nil:
		location, ok := firstLocationOfZone(*req.NetworkZone)
		if !ok {
			return schema.Location{}, invalidInput("unknown network zone %q", *req.NetworkZone)
		}

		return location, nil
	}

	location, _ := locationByName(defaultLocation)

	return location, nil
}

// caller holds mu.
func (s *Server) checkCreate(req *schema.LoadBalancerCreateRequest) *apiError {
	switch {
	case req.Name == "":
		return invalidInput("name is required")
	case s.nameTaken(req.Name, 0):
		return nameConflict()
	case len(req.Services) > 0 || len(req.Targets) > 0:
		return invalidInput("the fake creates balancers without services or targets")
	case req.PublicInterface != nil && !*req.PublicInterface && req.Network == nil:
		return noInterface()
	}

	return nil
}

// nameConflict is the API's answer to a name another resource has.
func nameConflict() *apiError {
	return &apiError{http.StatusConflict, "uniqueness_error", nameUsed}
}

// noInterface is the fake's answer to a change that would leave a
// balancer with neither a public interface nor a network.
func noInterface() *apiError {
	return invalidInput("the load balancer would have neither a public interface nor a network")
}

func (s *Server) updateBalancer(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()

	balancer, apiErr := s.balancerFromPath(r)
	if apiErr != nil {
		apiErr.write(w)

		return
	}

	var req schema.LoadBalancerUpdateRequest

	err := json.UnmarshalRead(r.Body, &req)
	if err != nil {
		writeError(w, http.StatusBadRequest, codeJSONError, err.Error())

		return
	}

	if req.Name != nil {
		if s.nameTaken(*req.Name, balancer.ID) {
			nameConflict().write(w)

			return
		}

		balancer.Name = *req.Name
	}

	if req.Labels != nil {
		balancer.Labels = maps.Clone(*req.Labels)
	}

	writeJSON(w, http.StatusOK, schema.LoadBalancerUpdateResponse{LoadBalancer: clone(balancer)})
}

func (s *Server) deleteBalancer(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()

	balancer, apiErr := s.balancerFromPath(r)
	if apiErr != nil {
		apiErr.write(w)

		return
	}

	if balancer.Protection.Delete {
		writeError(w, http.StatusForbidden, "protected", "load balancer is protected")

		return
	}

	delete(s.balancers, balancer.ID)
	s.releasePrimaryIPs(balancer)

	writeJSON(w, http.StatusOK, schema.ActionGetResponse{Action: s.newAction("delete_load_balancer", balancer.ID)})
}

// caller holds mu.
func (s *Server) applyAction(command string, balancer *schema.LoadBalancer, body []byte) *apiError {
	switch command {
	case "change_algorithm":
		return changeAlgorithm(balancer, body)
	case "change_type":
		return s.changeType(balancer, body)
	case "attach_to_network":
		return s.attachToNetwork(balancer, body)
	case "detach_from_network":
		return detachFromNetwork(balancer, body)
	case "enable_public_interface":
		balancer.PublicNet.Enabled = true

		return nil
	case "disable_public_interface":
		if len(balancer.PrivateNet) == 0 {
			return noInterface()
		}

		balancer.PublicNet.Enabled = false

		return nil
	case "add_service":
		return s.addService(balancer, body)
	case "update_service":
		return s.updateService(balancer, body)
	case "change_dns_ptr":
		return changeDNSPtr(balancer, body)
	case "delete_service":
		return deleteService(balancer, body)
	case "add_target":
		return s.addTarget(balancer, body)
	case "remove_target":
		return removeTarget(balancer, body)
	}

	return notFound("the fake does not implement %s", command)
}

func (s *Server) balancerAction(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()

	balancer, apiErr := s.balancerFromPath(r)
	if apiErr != nil {
		apiErr.write(w)

		return
	}

	body, err := io.ReadAll(r.Body)
	if err != nil || len(body) > 0 && !jsontext.Value(body).IsValid() {
		writeError(w, http.StatusBadRequest, codeJSONError, "the body is not JSON")

		return
	}

	command := r.PathValue("command")

	apiErr = s.applyAction(command, balancer, body)
	if apiErr != nil {
		apiErr.write(w)

		return
	}

	writeJSON(w, http.StatusCreated, schema.ActionGetResponse{Action: s.newAction(command, balancer.ID)})
}

func changeAlgorithm(balancer *schema.LoadBalancer, body []byte) *apiError {
	var req schema.LoadBalancerActionChangeAlgorithmRequest

	apiErr := decode(body, &req)
	if apiErr != nil {
		return apiErr
	}

	if req.Type != roundRobin && req.Type != leastConnections {
		return invalidInput("unknown algorithm %q", req.Type)
	}

	balancer.Algorithm.Type = req.Type

	return nil
}

// caller holds mu.
func (s *Server) changeType(balancer *schema.LoadBalancer, body []byte) *apiError {
	var req schema.LoadBalancerActionChangeTypeRequest

	apiErr := decode(body, &req)
	if apiErr != nil {
		return apiErr
	}

	i := slices.IndexFunc(s.types, func(t schema.LoadBalancerType) bool {
		return t.Name == req.LoadBalancerType.Name || t.ID == req.LoadBalancerType.ID
	})
	if i < 0 {
		return invalidInput("unknown load balancer type %v", req.LoadBalancerType)
	}

	if len(balancer.Targets) > s.types[i].MaxTargets || len(balancer.Services) > s.types[i].MaxServices {
		return &apiError{http.StatusUnprocessableEntity, "invalid_load_balancer_type", "too many targets or services for the type"}
	}

	balancer.LoadBalancerType = s.types[i]

	return nil
}

// caller holds mu.
func (s *Server) attachToNetwork(balancer *schema.LoadBalancer, body []byte) *apiError {
	var req schema.LoadBalancerActionAttachToNetworkRequest

	apiErr := decode(body, &req)
	if apiErr != nil {
		return apiErr
	}

	return s.attach(balancer, req.Network, req.IP)
}

// attach attaches balancer to the network with networkID at the requested
// address, or at one of the fake's choice when requested is nil. caller
// holds mu.
func (s *Server) attach(balancer *schema.LoadBalancer, networkID int64, requested *string) *apiError {
	i := slices.IndexFunc(s.networks, func(n schema.Network) bool { return n.ID == networkID })
	if i < 0 {
		return notFound("network with ID %d not found", networkID)
	}

	zone := balancer.Location.NetworkZone
	if !slices.ContainsFunc(s.networks[i].Subnets, func(subnet schema.NetworkSubnet) bool { return subnet.NetworkZone == zone }) {
		return &apiError{http.StatusUnprocessableEntity, "no_subnet_available", fmt.Sprintf("network %d has no subnet in network zone %s", networkID, zone)}
	}

	if slices.ContainsFunc(balancer.PrivateNet, func(n schema.LoadBalancerPrivateNet) bool { return n.Network == networkID }) {
		return &apiError{http.StatusConflict, "load_balancer_already_attached", "already attached to the network"}
	}

	address := fmt.Sprintf("10.0.%d.%d", balancer.ID/ipOctets%ipOctets, balancer.ID%ipOctets)
	if requested != nil {
		address = *requested
	}

	balancer.PrivateNet = append(balancer.PrivateNet, schema.LoadBalancerPrivateNet{Network: networkID, IP: address})

	return nil
}

func detachFromNetwork(balancer *schema.LoadBalancer, body []byte) *apiError {
	var req schema.LoadBalancerActionDetachFromNetworkRequest

	apiErr := decode(body, &req)
	if apiErr != nil {
		return apiErr
	}

	i := slices.IndexFunc(balancer.PrivateNet, func(n schema.LoadBalancerPrivateNet) bool { return n.Network == req.Network })
	if i < 0 {
		return &apiError{http.StatusConflict, "load_balancer_not_attached_to_network", "not attached to the network"}
	}

	if !balancer.PublicNet.Enabled && len(balancer.PrivateNet) == 1 {
		return noInterface()
	}

	balancer.PrivateNet = slices.Delete(balancer.PrivateNet, i, i+1)

	return nil
}

// caller holds mu.
func (s *Server) addTarget(balancer *schema.LoadBalancer, body []byte) *apiError {
	var req schema.LoadBalancerActionAddTargetRequest

	apiErr := decode(body, &req)
	if apiErr != nil {
		return apiErr
	}

	if req.Type != targetIP || req.IP == nil {
		return invalidInput("the fake adds only ip targets")
	}

	if targetIndex(balancer, req.IP.IP) >= 0 {
		return &apiError{http.StatusConflict, "target_already_defined", "target is already defined"}
	}

	lbType, ok := s.typeByName(balancer.LoadBalancerType.Name)
	if ok && len(balancer.Targets) >= lbType.MaxTargets {
		return &apiError{http.StatusForbidden, "resource_limit_exceeded", "target limit of the type reached"}
	}

	balancer.Targets = append(balancer.Targets, IPTarget(req.IP.IP))

	return nil
}

func removeTarget(balancer *schema.LoadBalancer, body []byte) *apiError {
	var req schema.LoadBalancerActionRemoveTargetRequest

	apiErr := decode(body, &req)
	if apiErr != nil {
		return apiErr
	}

	if req.Type != targetIP || req.IP == nil {
		return invalidInput("the fake removes only ip targets")
	}

	i := targetIndex(balancer, req.IP.IP)
	if i < 0 {
		return notFound("target %s not found", req.IP.IP)
	}

	balancer.Targets = slices.Delete(balancer.Targets, i, i+1)

	return nil
}

func targetIndex(balancer *schema.LoadBalancer, ip string) int {
	return slices.IndexFunc(balancer.Targets, func(t schema.LoadBalancerTarget) bool {
		return t.Type == targetIP && t.IP != nil && t.IP.IP == ip
	})
}

func changeDNSPtr(balancer *schema.LoadBalancer, body []byte) *apiError {
	var req schema.LoadBalancerActionChangeDNSPtrRequest

	apiErr := decode(body, &req)
	if apiErr != nil {
		return apiErr
	}

	ptr := ""
	if req.DNSPtr != nil {
		ptr = *req.DNSPtr
	}

	switch {
	case sameIP(req.IP, balancer.PublicNet.IPv4.IP):
		balancer.PublicNet.IPv4.DNSPtr = ptr
	case sameIP(req.IP, balancer.PublicNet.IPv6.IP):
		balancer.PublicNet.IPv6.DNSPtr = ptr
	default:
		return invalidInput("%s is not an address of the load balancer", req.IP)
	}

	return nil
}
