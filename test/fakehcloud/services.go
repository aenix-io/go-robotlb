package fakehcloud

import (
	"net/http"
	"slices"

	"github.com/hetznercloud/hcloud-go/v2/hcloud/schema"
)

// The API's defaults for a health check the request leaves out.
const (
	defaultInterval = 15
	defaultTimeout  = 10
	defaultRetries  = 3
	protocolTCP     = "tcp"
	protocolHTTP    = "http"
)

func serviceIndex(balancer *schema.LoadBalancer, listenPort int) int {
	return slices.IndexFunc(balancer.Services, func(svc schema.LoadBalancerService) bool { return svc.ListenPort == listenPort })
}

func addService(balancer *schema.LoadBalancer, body []byte) *apiError {
	var req schema.LoadBalancerActionAddServiceRequest

	apiErr := decode(body, &req)
	if apiErr != nil {
		return apiErr
	}

	if req.Protocol != protocolTCP && req.Protocol != protocolHTTP {
		return invalidInput("the fake supports tcp and http services, got %q", req.Protocol)
	}

	if req.ListenPort == nil || req.DestinationPort == nil {
		return invalidInput("listen_port and destination_port are required")
	}

	if serviceIndex(balancer, *req.ListenPort) >= 0 {
		return &apiError{http.StatusConflict, "source_port_already_used", "listen port is already used"}
	}

	svc := schema.LoadBalancerService{
		Protocol:        req.Protocol,
		ListenPort:      *req.ListenPort,
		DestinationPort: *req.DestinationPort,
		Proxyprotocol:   req.Proxyprotocol != nil && *req.Proxyprotocol,
		HealthCheck:     defaultHealthCheck(*req.DestinationPort),
	}

	if check := req.HealthCheck; check != nil {
		applyHealthCheck(svc.HealthCheck, &check.Protocol, check.Port, check.Interval, check.Timeout, check.Retries)

		if check.HTTP != nil && check.HTTP.Path != nil {
			svc.HealthCheck.HTTP = &schema.LoadBalancerServiceHealthCheckHTTP{Path: *check.HTTP.Path}
		}
	}

	settleHealthCheck(svc.HealthCheck)
	balancer.Services = append(balancer.Services, svc)

	return nil
}

func updateService(balancer *schema.LoadBalancer, body []byte) *apiError {
	var req schema.LoadBalancerActionUpdateServiceRequest

	apiErr := decode(body, &req)
	if apiErr != nil {
		return apiErr
	}

	i := serviceIndex(balancer, req.ListenPort)
	if i < 0 {
		return notFound("no service listens on port %d", req.ListenPort)
	}

	svc := &balancer.Services[i]

	if req.Protocol != nil {
		svc.Protocol = *req.Protocol
	}

	if req.DestinationPort != nil {
		svc.DestinationPort = *req.DestinationPort
	}

	if req.Proxyprotocol != nil {
		svc.Proxyprotocol = *req.Proxyprotocol
	}

	if check := req.HealthCheck; check != nil {
		applyHealthCheck(svc.HealthCheck, check.Protocol, check.Port, check.Interval, check.Timeout, check.Retries)

		if check.HTTP != nil && check.HTTP.Path != nil {
			svc.HealthCheck.HTTP = &schema.LoadBalancerServiceHealthCheckHTTP{Path: *check.HTTP.Path}
		}
	}

	settleHealthCheck(svc.HealthCheck)

	return nil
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

func applyHealthCheck(check *schema.LoadBalancerServiceHealthCheck, protocol *string, port, interval, timeout, retries *int) {
	if protocol != nil && *protocol != "" {
		check.Protocol = *protocol
	}

	for _, field := range []struct {
		value *int
		to    *int
	}{{port, &check.Port}, {interval, &check.Interval}, {timeout, &check.Timeout}, {retries, &check.Retries}} {
		if field.value != nil {
			*field.to = *field.value
		}
	}
}

// settleHealthCheck keeps the HTTP part of a health check exactly when it
// checks over HTTP, as the API reports it.
func settleHealthCheck(check *schema.LoadBalancerServiceHealthCheck) {
	switch {
	case check.Protocol != protocolHTTP:
		check.HTTP = nil
	case check.HTTP == nil:
		check.HTTP = &schema.LoadBalancerServiceHealthCheckHTTP{Path: "/"}
	}
}
