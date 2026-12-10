package fakehcloud

import (
	"cmp"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strconv"

	"github.com/cockroachdb/errors"
	"github.com/hetznercloud/hcloud-go/v2/hcloud/schema"
)

const (
	primaryIPv4    = "ipv4"
	primaryIPv6    = "ipv6"
	unassigned     = "unassigned"
	assigneeLoadLB = "load_balancer"
)

// AddPrimaryIP seeds a copy of seed. Zero fields get defaults: an ID, type
// ipv4, an address of the type, location hel1, no assignee, empty labels
// and the creation time. It returns the ID, and panics when another
// Primary IP has the seed's ID or the ID is one claimID refuses.
func (s *Server) AddPrimaryIP(seed *schema.PrimaryIP) int64 {
	id, err := s.addPrimaryIP(seed)
	if err != nil {
		panic(err)
	}

	return id
}

func (s *Server) addPrimaryIP(seed *schema.PrimaryIP) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, taken := s.primaryIPs[seed.ID]; taken {
		return 0, errors.Errorf("Primary IP %d exists", seed.ID)
	}

	primary := deepCopy(seed)

	var err error

	primary.ID, err = s.claimID(primary.ID)
	if err != nil {
		return 0, err
	}

	if primary.Type == "" {
		primary.Type = primaryIPv4
	}

	if primary.IP == "" {
		primary.IP = fmt.Sprintf("198.51.100.%d", primary.ID%ipOctets)
		if primary.Type == primaryIPv6 {
			primary.IP = fmt.Sprintf("2001:db8:1::%x", primary.ID)
		}
	}

	if primary.Location.Name == "" {
		primary.Location.Name = defaultLocation
	}

	if location, ok := locationByName(primary.Location.Name); ok {
		primary.Location = location
	}

	if primary.AssigneeID == nil {
		primary.AssigneeType = unassigned
	}

	if primary.Labels == nil {
		primary.Labels = map[string]string{}
	}

	if primary.Created.IsZero() {
		primary.Created = createdAt()
	}

	s.primaryIPs[primary.ID] = &primary

	return primary.ID, nil
}

// PrimaryIP returns a copy of the Primary IP with id.
func (s *Server) PrimaryIP(id int64) (schema.PrimaryIP, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	ip, ok := s.primaryIPs[id]
	if !ok {
		return schema.PrimaryIP{}, false
	}

	return deepCopy(ip), true
}

func (s *Server) listPrimaryIPs(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()

	name := r.URL.Query().Get("name")
	found := []schema.PrimaryIP{}

	for _, primary := range s.primaryIPs {
		ok, apiErr := matchesSelector(primary.Labels, r.URL.Query().Get("label_selector"))
		if apiErr != nil {
			apiErr.write(w)

			return
		}

		if ok && (name == "" || primary.Name == name) {
			found = append(found, deepCopy(primary))
		}
	}

	slices.SortFunc(found, func(a, b schema.PrimaryIP) int { return cmp.Compare(a.ID, b.ID) })
	writePage(w, r, "primary_ips", found)
}

func (s *Server) getPrimaryIP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()

	raw := r.PathValue("id")

	primaryID, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		invalidInput("invalid id %q", raw).write(w)

		return
	}

	primary, ok := s.primaryIPs[primaryID]
	if !ok {
		notFound("Primary IP with ID %d not found", primaryID).write(w)

		return
	}

	writeJSON(w, http.StatusOK, schema.PrimaryIPGetResponse{PrimaryIP: deepCopy(primary)})
}

// assignPrimaryIPs gives balancer the Primary IPs the create request asks
// for, after checking every one as the API does; on a refusal nothing is
// assigned. caller holds mu.
func (s *Server) assignPrimaryIPs(balancer *schema.LoadBalancer, req *schema.LoadBalancerCreateRequest) *apiError {
	if req.PublicNet == nil {
		return nil
	}

	if req.PublicInterface != nil && !*req.PublicInterface {
		return invalidInput("public_net is only allowed with the public interface enabled")
	}

	wanted := []struct {
		id     int64
		family string
	}{{req.PublicNet.IPv4, primaryIPv4}, {req.PublicNet.IPv6, primaryIPv6}}

	for _, want := range wanted {
		if want.id == 0 {
			continue
		}

		apiErr := s.checkPrimaryIP(want.id, want.family, balancer.Location.Name)
		if apiErr != nil {
			return apiErr
		}
	}

	for _, want := range wanted {
		if want.id == 0 {
			continue
		}

		primary := s.primaryIPs[want.id]
		primary.AssigneeID = new(balancer.ID)
		primary.AssigneeType = assigneeLoadLB

		if want.family == primaryIPv4 {
			balancer.PublicNet.IPv4 = schema.LoadBalancerPublicNetIPv4{ID: primary.ID, IP: primary.IP}
		} else {
			balancer.PublicNet.IPv6 = schema.LoadBalancerPublicNetIPv6{ID: primary.ID, IP: primary.IP}
		}
	}

	return nil
}

// caller holds mu.
func (s *Server) checkPrimaryIP(primaryID int64, family, location string) *apiError {
	primary, ok := s.primaryIPs[primaryID]

	switch {
	case !ok:
		return notFound("Primary IP with ID %d not found", primaryID)
	case primary.Type != family:
		return &apiError{http.StatusPreconditionFailed, "primary_ip_version_mismatch", "the Primary IP has the wrong IP version"}
	case primary.Blocked:
		return &apiError{http.StatusUnprocessableEntity, "primary_ip_blocked", "the Primary IP is blocked"}
	case primary.AssigneeID != nil:
		return &apiError{http.StatusUnprocessableEntity, "primary_ip_assigned", "the Primary IP is already assigned to a resource"}
	case primary.Location.Name != location:
		return &apiError{http.StatusUnprocessableEntity, "primary_ip_location_mismatch", "the Primary IP is bound to a different location"}
	}

	return nil
}

// releasePrimaryIPs deletes the Primary IPs of a deleted balancer that have
// auto_delete on and unassigns the others. caller holds mu.
func (s *Server) releasePrimaryIPs(balancer *schema.LoadBalancer) {
	for _, primaryID := range []int64{balancer.PublicNet.IPv4.ID, balancer.PublicNet.IPv6.ID} {
		primary, ok := s.primaryIPs[primaryID]
		if !ok || primary.AssigneeID == nil || *primary.AssigneeID != balancer.ID {
			continue
		}

		if primary.AutoDelete {
			delete(s.primaryIPs, primaryID)

			continue
		}

		primary.AssigneeID = nil
		primary.AssigneeType = unassigned
	}
}

// sameIP reports whether two addresses are equal, IPv6 ones in any
// spelling.
func sameIP(a, b string) bool {
	parsedA, parsedB := net.ParseIP(a), net.ParseIP(b)

	return parsedA != nil && parsedA.Equal(parsedB)
}
