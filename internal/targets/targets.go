// Package targets decides which nodes and addresses a balancer targets.
package targets

import (
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/sets"
)

// Mode is where the nodes of a service come from.
type Mode int

const (
	// ModeCluster takes every admitted node, for externalTrafficPolicy
	// Cluster.
	ModeCluster Mode = iota
	// ModeLocal takes the admitted nodes that host the service's endpoints,
	// for externalTrafficPolicy Local.
	ModeLocal
	// ModeSelectorOnly ignores the traffic policy and takes every admitted
	// node, as ROBOTLB_DYNAMIC_NODE_SELECTOR=false asks.
	ModeSelectorOnly
)

// Admitted reports whether node may be a target at all. The
// node.kubernetes.io/exclude-from-external-load-balancers label, a deletion
// timestamp and the ToBeDeletedByClusterAutoscaler taint keep a node out;
// readiness and cordoning do not.
//
//nolint:revive // the stub keeps the parameter names its implementation documents and uses
func Admitted(node *corev1.Node) bool {
	return false
}

// NodeChanged reports whether an update of a node can change what any
// balancer targets: its labels, its addresses, whether it has a deletion
// timestamp, or whether it has the ToBeDeletedByClusterAutoscaler taint.
// Readiness, cordoning and heartbeats change nothing.
//
//nolint:revive // the stub keeps the parameter names its implementation documents and uses
func NodeChanged(previous, current *corev1.Node) bool {
	return false
}

// SliceNodes returns the names of the nodes that host endpoints of slice
// that are ready, or serving and terminating; an unset ready or serving
// condition counts as true, an unset terminating one as false.
//
//nolint:revive // the stub keeps the parameter names its implementation documents and uses
func SliceNodes(slice *discoveryv1.EndpointSlice) sets.Set[string] {
	return nil
}

// SliceChanged reports whether an update of an EndpointSlice changes the
// nodes SliceNodes returns for it.
//
//nolint:revive // the stub keeps the parameter names its implementation documents and uses
func SliceChanged(previous, current *discoveryv1.EndpointSlice) bool {
	return false
}

// Select returns the admitted nodes mode takes that selector matches; under
// ModeLocal those are the nodes in endpointNodes. A nil selector matches
// every node.
//
//nolint:revive // the stub keeps the parameter names its implementation documents and uses
func Select(nodes []corev1.Node, mode Mode, endpointNodes sets.Set[string], selector labels.Selector) []corev1.Node {
	return nil
}

// Addresses returns the target IPs of nodes: only their IPv4 InternalIP
// addresses when the balancer is in a private network, their ExternalIP
// addresses of both families otherwise.
//
//nolint:revive // the stub keeps the parameter names its implementation documents and uses
func Addresses(nodes []corev1.Node, private bool) []string {
	return nil
}

// Plan returns ips sorted as strings, without duplicates, and at most limit
// of them; ordering before the cut keeps the chosen set stable. The second
// result is how many unique addresses the cut removed.
//
//nolint:revive // the stub keeps the parameter names its implementation documents and uses
func Plan(ips []string, limit int) ([]string, int) {
	return nil, 0
}
