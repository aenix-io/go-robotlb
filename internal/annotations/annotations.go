// Package annotations turns a Service and the configured defaults into the
// balancer settings, targets mode and listeners the controller acts on.
package annotations

import (
	"github.com/cockroachdb/errors"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"

	"github.com/aenix-io/go-robotlb/internal/config"
	"github.com/aenix-io/go-robotlb/internal/hetzner"
	"github.com/aenix-io/go-robotlb/internal/targets"
)

// Prefix starts every annotation key the controller reads.
const Prefix = "robotlb/"

// Annotation keys. An annotation always wins over the configured default.
const (
	Balancer      = Prefix + "balancer"
	NodeSelector  = Prefix + "node-selector"
	CheckInterval = Prefix + "lb-check-interval"
	Timeout       = Prefix + "lb-timeout"
	Retries       = Prefix + "lb-retries"
	ProxyMode     = Prefix + "lb-proxy-mode"
	Network       = Prefix + "lb-network"
	PrivateIP     = Prefix + "lb-private-ip"
	Location      = Prefix + "lb-location"
	BalancerType  = Prefix + "balancer-type"
	Algorithm     = Prefix + "lb-algorithm"
	IPMode        = Prefix + "ip-mode"
	// PublicInterface "false" asks for a balancer reachable only through its
	// private network.
	PublicInterface = Prefix + "lb-public-interface"
)

// Port error codes, written to status.loadBalancer.ingress[].ports[].error.
const (
	PortErrorProtocolNotSupported = "robotlb.aenix.io/ProtocolNotSupported"
	PortErrorNodePortNotAllocated = "robotlb.aenix.io/NodePortNotAllocated"
)

// ErrInvalid marks every error Parse returns for an annotation it rejects.
var ErrInvalid = errors.New("invalid annotation")

// Settings is what a Service asks of its balancer.
type Settings struct {
	// Name is the robotlb/balancer annotation; empty when it is not set.
	Name string
	// Selector filters the target nodes; nil when the service has none.
	Selector  labels.Selector
	Location  string
	Type      string
	Algorithm hetzner.Algorithm
	// Network is the private network of the balancer; empty means none.
	Network string
	// PrivateIP is the balancer's address in Network; empty lets Hetzner
	// pick one, and it is always empty without a network.
	PrivateIP string
	// PublicInterface is false for a balancer reachable only through
	// Network.
	PublicInterface bool
	ProxyProtocol   bool
	IPMode          corev1.LoadBalancerIPMode
	Mode            targets.Mode
	// Listeners are the balancer services of the exposable ports, in the
	// order of the service's ports; empty when no port can be exposed.
	Listeners []hetzner.Service
	// PortErrors are the ports that are not exposed, each with the reason.
	PortErrors []corev1.PortStatus
}

// Private reports whether the balancer targets the nodes' private
// addresses, which it does in a private network.
func (s *Settings) Private() bool {
	return false
}

// Parse reads the robotlb/* annotations and ports of svc over the defaults
// in cfg. Every rejected annotation is reported, marked with ErrInvalid and
// named by its key and its value.
//
//nolint:revive // the stub keeps the parameter names its implementation documents and uses
func Parse(svc *corev1.Service, cfg *config.Config) (*Settings, error) {
	return &Settings{}, nil
}
