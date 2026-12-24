package fakehcloud

import (
	"fmt"
	"net/http"
	"slices"

	"github.com/hetznercloud/hcloud-go/v2/hcloud/schema"
)

// The API's defaults for what a request leaves out.
const (
	defaultInterval       = 15
	defaultTimeout        = 10
	defaultRetries        = 3
	defaultCookieName     = "HCLBSTICKY"
	defaultCookieLifetime = 300
	protocolTCP           = "tcp"
	protocolHTTP          = "http"
	protocolHTTPS         = "https"
	redirectPort          = 80
)

func defaultStatusCodes() []string { return []string{"2??", "3??"} }

func serviceIndex(balancer *schema.LoadBalancer, listenPort int) int {
	return slices.IndexFunc(balancer.Services, func(svc schema.LoadBalancerService) bool { return svc.ListenPort == listenPort })
}

// httpOptions is what add and update requests may say about the HTTP side
// of a service.
type httpOptions struct {
	cookieName     *string
	cookieLifetime *int
	certificates   *[]int64
	redirectHTTP   *bool
	stickySessions *bool
}

// healthCheckOptions is what add and update requests may say about a
// health check.
type healthCheckOptions struct {
	protocol                     *string
	port, interval, timeout, try *int
	domain, path, response       *string
	statusCodes                  *[]string
	tls                          *bool
	hasHTTP                      bool
}

func addHTTPOptions(req *schema.LoadBalancerActionAddServiceRequestHTTP) httpOptions {
	if req == nil {
		return httpOptions{}
	}

	return httpOptions{req.CookieName, req.CookieLifetime, req.Certificates, req.RedirectHTTP, req.StickySessions}
}

func updateHTTPOptions(req *schema.LoadBalancerActionUpdateServiceRequestHTTP) httpOptions {
	if req == nil {
		return httpOptions{}
	}

	return httpOptions{req.CookieName, req.CookieLifetime, req.Certificates, req.RedirectHTTP, req.StickySessions}
}

func addCheckOptions(req *schema.LoadBalancerActionAddServiceRequestHealthCheck) healthCheckOptions {
	if req == nil {
		return healthCheckOptions{}
	}

	options := healthCheckOptions{protocol: &req.Protocol, port: req.Port, interval: req.Interval, timeout: req.Timeout, try: req.Retries}
	if req.HTTP != nil {
		options.domain, options.path, options.response = req.HTTP.Domain, req.HTTP.Path, req.HTTP.Response
		options.statusCodes, options.tls, options.hasHTTP = req.HTTP.StatusCodes, req.HTTP.TLS, true
	}

	return options
}

func updateCheckOptions(req *schema.LoadBalancerActionUpdateServiceRequestHealthCheck) healthCheckOptions {
	if req == nil {
		return healthCheckOptions{}
	}

	options := healthCheckOptions{protocol: req.Protocol, port: req.Port, interval: req.Interval, timeout: req.Timeout, try: req.Retries}
	if req.HTTP != nil {
		options.domain, options.path, options.response = req.HTTP.Domain, req.HTTP.Path, req.HTTP.Response
		options.statusCodes, options.tls, options.hasHTTP = req.HTTP.StatusCodes, req.HTTP.TLS, true
	}

	return options
}

// caller holds mu.
func (s *Server) addService(balancer *schema.LoadBalancer, body []byte) *apiError {
	var req schema.LoadBalancerActionAddServiceRequest

	apiErr := decode(body, &req)
	if apiErr != nil {
		return apiErr
	}

	if req.ListenPort == nil || req.DestinationPort == nil {
		return invalidInput("listen_port and destination_port are required")
	}

	// The API answers with the limit even when the port is taken too.
	lbType, ok := s.typeByName(balancer.LoadBalancerType.Name)
	if ok && len(balancer.Services) >= lbType.MaxServices {
		return &apiError{
			http.StatusForbidden, codeLimitExceeded,
			fmt.Sprintf("a load balancer cannot have more than %d listeners", lbType.MaxServices),
		}
	}

	if portTaken(balancer, *req.ListenPort, -1) {
		return portInUse(-1)
	}

	svc := schema.LoadBalancerService{
		Protocol:        req.Protocol,
		ListenPort:      *req.ListenPort,
		DestinationPort: *req.DestinationPort,
		Proxyprotocol:   req.Proxyprotocol != nil && *req.Proxyprotocol,
		HealthCheck:     defaultHealthCheck(*req.DestinationPort),
	}

	options, check := addHTTPOptions(req.HTTP), addCheckOptions(req.HealthCheck)

	apiErr = s.settle(balancer, &svc, &options, &check, -1)
	if apiErr != nil {
		return apiErr
	}

	balancer.Services = append(balancer.Services, svc)

	return nil
}

// caller holds mu.
func (s *Server) updateService(balancer *schema.LoadBalancer, body []byte) *apiError {
	var req schema.LoadBalancerActionUpdateServiceRequest

	apiErr := decode(body, &req)
	if apiErr != nil {
		return apiErr
	}

	i := serviceIndex(balancer, req.ListenPort)
	if i < 0 {
		return notFound("no service listens on port %d", req.ListenPort)
	}

	svc := deepCopy(&balancer.Services[i])

	if req.Protocol != nil {
		svc.Protocol = *req.Protocol
	}

	if req.DestinationPort != nil {
		svc.DestinationPort = *req.DestinationPort
	}

	if req.Proxyprotocol != nil {
		svc.Proxyprotocol = *req.Proxyprotocol
	}

	options, check := updateHTTPOptions(req.HTTP), updateCheckOptions(req.HealthCheck)

	apiErr = s.settle(balancer, &svc, &options, &check, i)
	if apiErr != nil {
		return apiErr
	}

	balancer.Services[i] = svc

	return nil
}

// settle applies the HTTP and health check options to svc and refuses
// what the API refuses; the service at index self, -1 for a new one, does
// not count as taking a port. caller holds mu.
func (s *Server) settle(balancer *schema.LoadBalancer, svc *schema.LoadBalancerService, options *httpOptions, check *healthCheckOptions, self int) *apiError {
	if svc.Protocol != protocolTCP && svc.Protocol != protocolHTTP && svc.Protocol != protocolHTTPS {
		return invalidInput("unknown protocol %q", svc.Protocol)
	}

	apiErr := s.applyHTTP(svc, options)
	if apiErr != nil {
		return apiErr
	}

	if svc.HTTP != nil && svc.HTTP.RedirectHTTP && portTaken(balancer, redirectPort, self) {
		return portInUse(self)
	}

	applyHealthCheck(svc.HealthCheck, check)

	if svc.HealthCheck.Protocol != protocolTCP && svc.HealthCheck.Protocol != protocolHTTP {
		return invalidInput("unknown health check protocol %q", svc.HealthCheck.Protocol)
	}

	settleHealthCheck(svc.HealthCheck)

	return nil
}

// caller holds mu.
func (s *Server) applyHTTP(svc *schema.LoadBalancerService, options *httpOptions) *apiError {
	if svc.Protocol == protocolTCP {
		if *options != (httpOptions{}) {
			return invalidInput("http options need protocol http or https")
		}

		svc.HTTP = nil

		return nil
	}

	if svc.HTTP == nil {
		svc.HTTP = &schema.LoadBalancerServiceHTTP{CookieName: defaultCookieName, CookieLifetime: defaultCookieLifetime, Certificates: []int64{}}
	}

	set(&svc.HTTP.CookieName, options.cookieName)
	set(&svc.HTTP.CookieLifetime, options.cookieLifetime)
	set(&svc.HTTP.Certificates, options.certificates)
	set(&svc.HTTP.RedirectHTTP, options.redirectHTTP)
	set(&svc.HTTP.StickySessions, options.stickySessions)

	if svc.Protocol == protocolHTTP && (svc.HTTP.RedirectHTTP || len(svc.HTTP.Certificates) > 0) {
		return invalidInput("certificates and redirect_http need protocol https")
	}

	if svc.Protocol == protocolHTTPS && len(svc.HTTP.Certificates) == 0 {
		return invalidInput("protocol https needs certificates")
	}

	for _, id := range svc.HTTP.Certificates {
		if _, ok := s.certificates[id]; !ok {
			return notFound("certificate with ID %d not found", id)
		}
	}

	return nil
}

// portTaken reports whether port is the listen port of a service other
// than the one at index self, or the port a redirect to HTTPS holds.
func portTaken(balancer *schema.LoadBalancer, port, self int) bool {
	for i, svc := range balancer.Services {
		if i == self {
			continue
		}

		if svc.ListenPort == port || port == redirectPort && svc.HTTP != nil && svc.HTTP.RedirectHTTP {
			return true
		}
	}

	return false
}

// portInUse is the API's answer to a port another service holds: 412 to
// adding the service at index -1, 422 to updating the one at self.
func portInUse(self int) *apiError {
	status := http.StatusUnprocessableEntity
	if self < 0 {
		status = http.StatusPreconditionFailed
	}

	return &apiError{status, "source_port_already_used", "listen port is already used"}
}

func set[T any](to, value *T) {
	if value != nil {
		*to = *value
	}
}

func deleteService(balancer *schema.LoadBalancer, body []byte) *apiError {
	var req schema.LoadBalancerDeleteServiceRequest

	apiErr := decode(body, &req)
	if apiErr != nil {
		return apiErr
	}

	i := serviceIndex(balancer, req.ListenPort)
	if i < 0 {
		return notFound("no service listens on port %d", req.ListenPort)
	}

	balancer.Services = slices.Delete(balancer.Services, i, i+1)

	return nil
}

// defaultHealthCheck is the check the API gives a service created
// without one.
func defaultHealthCheck(port int) *schema.LoadBalancerServiceHealthCheck {
	return &schema.LoadBalancerServiceHealthCheck{
		Protocol: protocolTCP,
		Port:     port,
		Interval: defaultInterval,
		Timeout:  defaultTimeout,
		Retries:  defaultRetries,
	}
}

func applyHealthCheck(check *schema.LoadBalancerServiceHealthCheck, options *healthCheckOptions) {
	if options.protocol != nil && *options.protocol != "" {
		check.Protocol = *options.protocol
	}

	set(&check.Port, options.port)
	set(&check.Interval, options.interval)
	set(&check.Timeout, options.timeout)
	set(&check.Retries, options.try)

	if !options.hasHTTP {
		return
	}

	if check.HTTP == nil {
		check.HTTP = &schema.LoadBalancerServiceHealthCheckHTTP{}
	}

	set(&check.HTTP.Domain, options.domain)
	set(&check.HTTP.Path, options.path)
	set(&check.HTTP.Response, options.response)
	set(&check.HTTP.StatusCodes, options.statusCodes)
	set(&check.HTTP.TLS, options.tls)
}

// settleHealthCheck keeps the HTTP part of a health check exactly when it
// checks over HTTP, with the API's defaults, as the API reports it.
func settleHealthCheck(check *schema.LoadBalancerServiceHealthCheck) {
	if check.Protocol != protocolHTTP {
		check.HTTP = nil

		return
	}

	if check.HTTP == nil {
		check.HTTP = &schema.LoadBalancerServiceHealthCheckHTTP{}
	}

	if check.HTTP.Path == "" {
		check.HTTP.Path = "/"
	}

	if len(check.HTTP.StatusCodes) == 0 {
		check.HTTP.StatusCodes = defaultStatusCodes()
	}
}
