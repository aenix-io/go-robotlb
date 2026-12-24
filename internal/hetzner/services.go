package hetzner

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/hetznercloud/hcloud-go/v2/hcloud"
)

// The API's defaults for what a service leaves out.
const (
	defaultCookieName     = "HCLBSTICKY"
	defaultCookieLifetime = 300 * time.Second
	redirectPort          = 80
)

func defaultStatusCodes() []string { return []string{"2??", "3??"} }

// certificateIDs knows the IDs of the certificates services use.
type certificateIDs struct {
	named map[string]int64
	// managed is the issued managed certificate; 0 while there is none.
	managed int64
}

func certificatesOf(named map[string]int64, managed int64) certificateIDs {
	return certificateIDs{named: named, managed: managed}
}

// of returns the sorted IDs of the certificates of svc, and false when svc
// needs the managed certificate before it is issued.
func (ids certificateIDs) of(svc *Service) ([]int64, bool) {
	if protocolOf(svc) != ServiceHTTPS {
		return nil, true
	}

	if svc.HTTP == nil || len(svc.HTTP.Certificates) == 0 {
		return []int64{ids.managed}, ids.managed != 0
	}

	out := make([]int64, 0, len(svc.HTTP.Certificates))
	for _, ref := range svc.HTTP.Certificates {
		out = append(out, ids.named[ref])
	}

	slices.Sort(out)

	return slices.Compact(out), true
}

// on is of, except that an existing https service keeps its certificates
// while the managed one is not issued; existing is nil when no service
// listens on the port of svc.
func (ids certificateIDs) on(svc *Service, existing *hcloud.LoadBalancerService) ([]int64, bool) {
	out, ready := ids.of(svc)
	if ready || existing == nil {
		return out, ready
	}

	out = certificateIDsOf(existing.HTTP.Certificates)

	return out, len(out) > 0
}

func protocolOf(svc *Service) ServiceProtocol {
	if svc.Protocol == "" {
		return ServiceTCP
	}

	return svc.Protocol
}

// convergeServices deletes the balancer services on unwanted ports first,
// so that a redirect or a new listener finds its port free, then updates
// those on wanted ports that differ, and adds the missing ones. A service
// on a wanted port is never deleted and added again. Port 80 is kept while
// a service of the balancer redirects HTTP to HTTPS, since the redirect
// holds it. A listener of the spec on port 80 is wanted only until the
// redirect the spec asks for can be turned on. An https service that
// waits for the managed certificate keeps the certificates it has, or is
// not added yet. The balancer never gets more than limit services: while
// the redirect waits, the one on port 80 can be one too many.
func (c *Client) convergeServices(ctx context.Context, balancer *hcloud.LoadBalancer, services []Service, limit int, certificates certificateIDs) error {
	wanted := byPort(services)

	if redirectReady(balancer, wanted, certificates) {
		delete(wanted, redirectPort)
	}

	err := c.deleteUnwantedServices(ctx, balancer, wanted)
	if err != nil {
		return err
	}

	// What frees port 80 goes before what takes it: a redirect turned off
	// before one turned on elsewhere.
	for _, takesPort80 := range []bool{false, true} {
		err = c.updateServices(ctx, balancer, wanted, certificates, takesPort80)
		if err != nil {
			return err
		}
	}

	return c.addServices(ctx, balancer, services, wanted, limit, certificates)
}

// addServices adds the wanted services balancer does not have, in their
// order, until it has limit services. Next to a redirect port 80 goes last:
// it takes no place of its own, only one that is left over.
func (c *Client) addServices(ctx context.Context, balancer *hcloud.LoadBalancer, services []Service, wanted map[int]*Service, limit int, certificates certificateIDs) error {
	i := slices.IndexFunc(services, func(svc Service) bool { return svc.ListenPort == redirectPort })
	if i >= 0 && redirectsHTTP(services) {
		services = append(slices.Delete(slices.Clone(services), i, i+1), services[i])
	}

	count := len(balancer.Services)

	for i := range services {
		svc := &services[i]
		if wanted[svc.ListenPort] == nil || serviceOn(balancer, svc.ListenPort) != nil {
			continue
		}

		ids, ready := certificates.of(svc)
		if !ready || count >= limit {
			continue
		}

		err := c.addService(ctx, balancer, svc, ids)
		if err != nil {
			return err
		}

		count++
	}

	return nil
}

func byPort(services []Service) map[int]*Service {
	wanted := make(map[int]*Service, len(services))
	for i := range services {
		wanted[services[i].ListenPort] = &services[i]
	}

	return wanted
}

// fit returns the services a balancer that holds limit of them gets, in
// their order, and the listen ports of the others. A service that redirects
// HTTP to HTTPS keeps its place whatever its order: without it port 80
// would serve plain HTTP for good. Port 80 next to it takes no place, since
// it gives way to the redirect.
func fit(services []Service, limit int) ([]Service, []int) {
	redirects := redirectsHTTP(services)
	if redirects {
		limit--
	}

	var (
		kept    []Service
		dropped []int
	)

	for i := range services {
		svc := services[i]

		switch {
		case redirects && takesPort(&svc, redirectPort):
			kept = append(kept, svc)
		case limit > 0:
			kept = append(kept, svc)
			limit--
		default:
			dropped = append(dropped, svc.ListenPort)
		}
	}

	return kept, dropped
}

func redirectsHTTP(services []Service) bool {
	for i := range services {
		if services[i].HTTP != nil && services[i].HTTP.RedirectHTTP {
			return true
		}
	}

	return false
}

// shrinkServices makes balancer ready for a type that holds limit services:
// when it has more, the services nothing wants are deleted, and when that
// is not enough, the one on port 80 that gives way to a redirect.
func (c *Client) shrinkServices(ctx context.Context, balancer *hcloud.LoadBalancer, services []Service, limit int) error {
	wanted := byPort(services)

	if len(balancer.Services) > limit {
		err := c.deleteUnwantedServices(ctx, balancer, wanted)
		if err != nil {
			return err
		}
	}

	if len(balancer.Services) > limit && redirectsHTTP(services) {
		delete(wanted, redirectPort)

		return c.deleteUnwantedServices(ctx, balancer, wanted)
	}

	return nil
}

// redirectReady reports whether the redirect the spec asks for is on or
// can be turned on, so that it takes port 80. A redirect of the balancer
// that stays is ready: it already speaks HTTPS.
func redirectReady(balancer *hcloud.LoadBalancer, wanted map[int]*Service, certificates certificateIDs) bool {
	for _, svc := range wanted {
		if svc.HTTP != nil && svc.HTTP.RedirectHTTP {
			_, ready := certificates.on(svc, serviceOn(balancer, svc.ListenPort))

			return ready
		}
	}

	return false
}

// updateServices updates the balancer services that differ from what is
// wanted, those that take port 80 or the others.
func (c *Client) updateServices(ctx context.Context, balancer *hcloud.LoadBalancer, wanted map[int]*Service, certificates certificateIDs, takesPort80 bool) error {
	for i := range balancer.Services {
		existing := &balancer.Services[i]

		svc, ok := wanted[existing.ListenPort]
		if !ok || takesPort(svc, redirectPort) != takesPort80 {
			continue
		}

		ids, ready := certificates.on(svc, existing)
		if !ready || matches(existing, svc, ids) {
			continue
		}

		err := c.updateService(ctx, balancer, svc, ids)
		if err != nil {
			return err
		}
	}

	return nil
}

// takesPort reports whether svc listens on port or holds it with a
// redirect.
func takesPort(svc *Service, port int) bool {
	return svc.ListenPort == port || port == redirectPort && svc.HTTP != nil && svc.HTTP.RedirectHTTP
}

// deleteUnwantedServices deletes the services on ports nothing wants,
// except port 80 while a service of the balancer redirects HTTP to HTTPS.
func (c *Client) deleteUnwantedServices(ctx context.Context, balancer *hcloud.LoadBalancer, wanted map[int]*Service) error {
	hold := slices.ContainsFunc(balancer.Services, func(svc hcloud.LoadBalancerService) bool { return svc.HTTP.RedirectHTTP })

	kept := balancer.Services[:0]

	for i := range balancer.Services {
		port := balancer.Services[i].ListenPort

		_, ok := wanted[port]
		if ok || hold && port == redirectPort {
			kept = append(kept, balancer.Services[i])

			continue
		}

		err := c.deleteService(ctx, balancer, port)
		if err != nil {
			return err
		}
	}

	balancer.Services = kept

	return nil
}

func serviceOn(balancer *hcloud.LoadBalancer, port int) *hcloud.LoadBalancerService {
	i := slices.IndexFunc(balancer.Services, func(svc hcloud.LoadBalancerService) bool { return svc.ListenPort == port })
	if i < 0 {
		return nil
	}

	return &balancer.Services[i]
}

// check rejects a spec that could never converge: a balancer without a
// public interface and without a network would have no interface at all,
// a Primary IP needs the public interface, of two services on one listen
// port the second would fail to be added on every reconcile, and the API
// refuses services whose settings do not fit their protocol. A redirect
// to HTTPS holds port 80, so only one service may redirect, and not the
// one listening on port 80.
func check(spec *Spec) error {
	if !spec.PublicInterface && spec.Network == "" {
		return errors.Errorf("load balancer %q has no public interface, so it needs a network", spec.Name)
	}

	for _, ref := range []string{spec.PrimaryIPv4, spec.PrimaryIPv6} {
		if ref != "" && !spec.PublicInterface {
			return errors.Errorf("Primary IP %q needs the public interface of the load balancer", ref)
		}
	}

	seen := make(map[int]bool, len(spec.Services))
	redirects := 0

	for i := range spec.Services {
		svc := &spec.Services[i]
		if seen[svc.ListenPort] {
			return errors.Errorf("two services listen on port %d", svc.ListenPort)
		}

		seen[svc.ListenPort] = true

		if svc.HTTP != nil && svc.HTTP.RedirectHTTP {
			redirects++

			if svc.ListenPort == redirectPort {
				return errors.Errorf("the service on port %d redirects HTTP to HTTPS, which holds that port for the redirect", redirectPort)
			}
		}

		err := checkService(svc, len(spec.ManagedCertificateDomains) > 0)
		if err != nil {
			return err
		}
	}

	if redirects > 1 {
		return errors.Errorf("%d services redirect to HTTPS, and the redirect holds port %d for one", redirects, redirectPort)
	}

	return nil
}

func checkService(svc *Service, managed bool) error {
	problem := httpProblem(protocolOf(svc), svc.HTTP, managed)
	if problem == "" {
		problem = checkProblem(&svc.HealthCheck)
	}

	if problem != "" {
		return errors.Errorf("the service on port %d %s", svc.ListenPort, problem)
	}

	return nil
}

// checkProblem says what the API would refuse in check, or nothing.
func checkProblem(check *HealthCheck) string {
	options := httpCheck(check)

	switch {
	case check.Protocol != HealthCheckHTTP && check.HTTP != nil:
		return "has HTTP options on a health check that is not HTTP"
	case check.Protocol != HealthCheckHTTP:
		return ""
	case check.Path == "" || len(check.Path) > MaxCheckPath:
		return fmt.Sprintf("has a health check path of %d characters, not 1 to %d", len(check.Path), MaxCheckPath)
	case strings.Contains(check.Path, " "):
		return "has a space in its health check path"
	case len(options.Domain) > MaxCheckDomain:
		return fmt.Sprintf("has a health check domain longer than %d characters", MaxCheckDomain)
	case strings.ContainsAny(options.Domain, ` %\`):
		return "has a space, a percent sign or a backslash in its health check domain"
	case len(options.StatusCodes) > MaxStatusCodes:
		return fmt.Sprintf("has %d health check status codes, more than %d", len(options.StatusCodes), MaxStatusCodes)
	}

	return ""
}

// httpProblem says what is wrong with the HTTP options of a service that
// speaks protocol, or nothing.
func httpProblem(protocol ServiceProtocol, options *HTTPOptions, managed bool) string {
	if protocol != ServiceTCP && protocol != ServiceHTTP && protocol != ServiceHTTPS {
		return "has unknown protocol " + quote(string(protocol))
	}

	if options == nil {
		options = &HTTPOptions{}
	}

	certificates := len(options.Certificates) > 0
	sticky := options.StickySessions || options.CookieName != "" || options.CookieLifetime != 0

	switch {
	case (certificates || options.RedirectHTTP) && protocol != ServiceHTTPS:
		return "has certificates or a redirect, which need HTTPS"
	case sticky && protocol == ServiceTCP:
		return "has sticky sessions, which need HTTP or HTTPS"
	case protocol == ServiceHTTPS && !certificates && !managed:
		return "speaks HTTPS without a certificate"
	}

	return cookieProblem(options)
}

// cookieProblem says what the API would refuse in the sticky session
// cookie of options, or nothing; a lifetime must be whole seconds, since
// the API keeps no fraction and the service would differ on every
// reconcile.
func cookieProblem(options *HTTPOptions) string {
	lifetime := options.CookieLifetime

	switch {
	case len(options.CookieName) > MaxCookieName:
		return fmt.Sprintf("has a cookie name longer than %d characters", MaxCookieName)
	case lifetime != 0 && (lifetime < MinCookieLifetime || lifetime > MaxCookieLifetime || lifetime%time.Second != 0):
		return fmt.Sprintf("has a cookie lifetime of %s, not whole seconds from %s to %s", lifetime, MinCookieLifetime, MaxCookieLifetime)
	}

	return ""
}

// matches reports whether existing is svc with certificates, settings the
// spec leaves empty counting as the API's defaults.
func matches(existing *hcloud.LoadBalancerService, svc *Service, certificates []int64) bool {
	protocol := protocolOf(svc)

	same := existing.Protocol == hcloud.LoadBalancerServiceProtocol(protocol) &&
		existing.DestinationPort == svc.DestinationPort &&
		existing.Proxyprotocol == svc.ProxyProtocol &&
		checkMatches(&existing.HealthCheck, &svc.HealthCheck)
	if !same || protocol == ServiceTCP {
		return same
	}

	want := httpOptions(svc)
	have := existing.HTTP

	return have.RedirectHTTP == want.RedirectHTTP &&
		have.StickySessions == want.StickySessions &&
		have.CookieName == want.CookieName &&
		have.CookieLifetime == want.CookieLifetime &&
		slices.Equal(certificateIDsOf(have.Certificates), certificates)
}

func checkMatches(existing *hcloud.LoadBalancerServiceHealthCheck, want *HealthCheck) bool {
	same := existing.Protocol == hcloud.LoadBalancerServiceProtocol(want.Protocol) &&
		existing.Port == want.Port &&
		existing.Interval == want.Interval &&
		existing.Timeout == want.Timeout &&
		existing.Retries == want.Retries
	if !same || want.Protocol != HealthCheckHTTP {
		return same
	}

	options := httpCheck(want)

	return existing.HTTP != nil &&
		existing.HTTP.Path == want.Path &&
		existing.HTTP.Domain == options.Domain &&
		slices.Equal(existing.HTTP.StatusCodes, options.StatusCodes) &&
		existing.HTTP.TLS == options.TLS
}

// httpOptions returns the HTTP options of svc with the API's defaults
// for what it leaves empty.
func httpOptions(svc *Service) HTTPOptions {
	options := HTTPOptions{}
	if svc.HTTP != nil {
		options = *svc.HTTP
	}

	if options.CookieName == "" {
		options.CookieName = defaultCookieName
	}

	if options.CookieLifetime == 0 {
		options.CookieLifetime = defaultCookieLifetime
	}

	return options
}

// httpCheck returns the HTTP side of check with the API's defaults for
// what it leaves empty.
func httpCheck(check *HealthCheck) HTTPCheck {
	options := HTTPCheck{}
	if check.HTTP != nil {
		options = *check.HTTP
	}

	if len(options.StatusCodes) == 0 {
		options.StatusCodes = defaultStatusCodes()
	}

	return options
}

func certificateIDsOf(certificates []*hcloud.Certificate) []int64 {
	out := make([]int64, 0, len(certificates))
	for _, certificate := range certificates {
		out = append(out, certificate.ID)
	}

	slices.Sort(out)

	return out
}

func certificateRefs(ids []int64) []*hcloud.Certificate {
	out := make([]*hcloud.Certificate, 0, len(ids))
	for _, id := range ids {
		out = append(out, &hcloud.Certificate{ID: id})
	}

	return out
}

func listener(balancer *hcloud.LoadBalancer, port int) string {
	return "port " + strconv.Itoa(port) + " of load balancer " + quote(balancer.Name)
}

func (c *Client) deleteService(ctx context.Context, balancer *hcloud.LoadBalancer, port int) error {
	return c.act(ctx, "delete the service on "+listener(balancer, port), func() (*hcloud.Action, *hcloud.Response, error) {
		return c.api.LoadBalancer.DeleteService(ctx, balancer, port)
	})
}

// updateService updates the service on svc's port to svc with
// certificates, and records the certificates on balancer, where the later
// steps of the reconcile read which certificates its services use.
func (c *Client) updateService(ctx context.Context, balancer *hcloud.LoadBalancer, svc *Service, certificates []int64) error {
	check := svc.HealthCheck
	opts := hcloud.LoadBalancerUpdateServiceOpts{
		Protocol:        hcloud.LoadBalancerServiceProtocol(protocolOf(svc)),
		DestinationPort: new(svc.DestinationPort),
		Proxyprotocol:   new(svc.ProxyProtocol),
		HealthCheck: &hcloud.LoadBalancerUpdateServiceOptsHealthCheck{
			Protocol: hcloud.LoadBalancerServiceProtocol(check.Protocol),
			Port:     new(check.Port),
			Interval: new(check.Interval),
			Timeout:  new(check.Timeout),
			Retries:  new(check.Retries),
		},
	}

	if check.Protocol == HealthCheckHTTP {
		options := httpCheck(&check)
		opts.HealthCheck.HTTP = &hcloud.LoadBalancerUpdateServiceOptsHealthCheckHTTP{
			Domain: new(options.Domain), Path: new(check.Path), StatusCodes: options.StatusCodes, TLS: new(options.TLS),
		}
	}

	if protocolOf(svc) != ServiceTCP {
		options := httpOptions(svc)
		opts.HTTP = &hcloud.LoadBalancerUpdateServiceOptsHTTP{
			CookieName:     new(options.CookieName),
			CookieLifetime: new(options.CookieLifetime),
			Certificates:   certificateRefs(certificates),
			RedirectHTTP:   new(options.RedirectHTTP),
			StickySessions: new(options.StickySessions),
		}
	}

	err := c.act(ctx, "update the service on "+listener(balancer, svc.ListenPort), func() (*hcloud.Action, *hcloud.Response, error) {
		return c.api.LoadBalancer.UpdateService(ctx, balancer, svc.ListenPort, opts)
	})
	if err != nil {
		return err
	}

	serviceOn(balancer, svc.ListenPort).HTTP.Certificates = certificateRefs(certificates)

	return nil
}

// addService adds svc with certificates, and records it on balancer as
// updateService does.
func (c *Client) addService(ctx context.Context, balancer *hcloud.LoadBalancer, svc *Service, certificates []int64) error {
	check := svc.HealthCheck
	opts := hcloud.LoadBalancerAddServiceOpts{
		Protocol:        hcloud.LoadBalancerServiceProtocol(protocolOf(svc)),
		ListenPort:      new(svc.ListenPort),
		DestinationPort: new(svc.DestinationPort),
		Proxyprotocol:   new(svc.ProxyProtocol),
		HealthCheck: &hcloud.LoadBalancerAddServiceOptsHealthCheck{
			Protocol: hcloud.LoadBalancerServiceProtocol(check.Protocol),
			Port:     new(check.Port),
			Interval: new(check.Interval),
			Timeout:  new(check.Timeout),
			Retries:  new(check.Retries),
		},
	}

	if check.Protocol == HealthCheckHTTP {
		options := httpCheck(&check)
		opts.HealthCheck.HTTP = &hcloud.LoadBalancerAddServiceOptsHealthCheckHTTP{
			Path: new(check.Path), StatusCodes: options.StatusCodes, TLS: new(options.TLS),
		}

		if options.Domain != "" {
			opts.HealthCheck.HTTP.Domain = new(options.Domain)
		}
	}

	if protocolOf(svc) != ServiceTCP {
		options := httpOptions(svc)
		opts.HTTP = &hcloud.LoadBalancerAddServiceOptsHTTP{
			CookieName:     new(options.CookieName),
			CookieLifetime: new(options.CookieLifetime),
			Certificates:   certificateRefs(certificates),
			RedirectHTTP:   new(options.RedirectHTTP),
			StickySessions: new(options.StickySessions),
		}
	}

	err := c.act(ctx, "add a service on "+listener(balancer, svc.ListenPort), func() (*hcloud.Action, *hcloud.Response, error) {
		return c.api.LoadBalancer.AddService(ctx, balancer, opts)
	})
	if err != nil {
		return err
	}

	balancer.Services = append(balancer.Services, hcloud.LoadBalancerService{
		ListenPort: svc.ListenPort,
		HTTP:       hcloud.LoadBalancerServiceHTTP{Certificates: certificateRefs(certificates)},
	})

	return nil
}
