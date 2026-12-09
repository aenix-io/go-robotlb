// Package targets decides which nodes and addresses a balancer targets.
package targets

import (
	"maps"
	"net/netip"
	"slices"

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

const (
	excludeLabel    = "node.kubernetes.io/exclude-from-external-load-balancers"
	autoscalerTaint = "ToBeDeletedByClusterAutoscaler"
)

// Admitted reports whether node may be a target at all. The
// node.kubernetes.io/exclude-from-external-load-balancers label, a deletion
// timestamp and the ToBeDeletedByClusterAutoscaler taint keep a node out;
// readiness and cordoning do not.
func Admitted(node *corev1.Node) bool {
	_, excluded := node.Labels[excludeLabel]

	return !excluded && node.DeletionTimestamp == nil && !hasAutoscalerTaint(node)
}

func hasAutoscalerTaint(node *corev1.Node) bool {
	return slices.ContainsFunc(node.Spec.Taints, func(taint corev1.Taint) bool { return taint.Key == autoscalerTaint })
}

// NodeChanged reports whether an update of a node can change what any
// balancer targets: its labels, its addresses, whether it has a deletion
// timestamp, or whether it has the ToBeDeletedByClusterAutoscaler taint.
// Readiness, cordoning and heartbeats change nothing.
func NodeChanged(previous, current *corev1.Node) bool {
	return !maps.Equal(previous.Labels, current.Labels) ||
		!slices.Equal(previous.Status.Addresses, current.Status.Addresses) ||
		(previous.DeletionTimestamp == nil) != (current.DeletionTimestamp == nil) ||
		hasAutoscalerTaint(previous) != hasAutoscalerTaint(current)
}

// SliceNodes returns the names of the nodes that host endpoints of slice
// that are ready, or serving and terminating; an unset ready or serving
// condition counts as true, an unset terminating one as false.
func SliceNodes(slice *discoveryv1.EndpointSlice) sets.Set[string] {
	nodes := sets.New[string]()

	for i := range slice.Endpoints {
		endpoint := &slice.Endpoints[i]
		if endpoint.NodeName == nil || *endpoint.NodeName == "" {
			continue
		}

		conditions := endpoint.Conditions
		ready := conditions.Ready == nil || *conditions.Ready
		serving := conditions.Serving == nil || *conditions.Serving
		terminating := conditions.Terminating != nil && *conditions.Terminating

		if ready || (serving && terminating) {
			nodes.Insert(*endpoint.NodeName)
		}
	}

	return nodes
}

// SliceChanged reports whether an update of an EndpointSlice changes the
// nodes SliceNodes returns for it.
func SliceChanged(previous, current *discoveryv1.EndpointSlice) bool {
	return !SliceNodes(previous).Equal(SliceNodes(current))
}

// Select returns the admitted nodes mode takes that selector matches; under
// ModeLocal those are the nodes in endpointNodes. A nil selector matches
// every node.
func Select(nodes []corev1.Node, mode Mode, endpointNodes sets.Set[string], selector labels.Selector) []corev1.Node {
	var selected []corev1.Node

	for i := range nodes {
		node := &nodes[i]

		switch {
		case !Admitted(node):
		case mode == ModeLocal && !endpointNodes.Has(node.Name):
		case selector != nil && !selector.Matches(labels.Set(node.Labels)):
		default:
			selected = append(selected, *node)
		}
	}

	return selected
}

// Addresses returns the target IPs of nodes in canonical form: only their
// IPv4 InternalIP addresses when the balancer is in a private network, their
// ExternalIP addresses of both families otherwise. Values that are not IPs
// and addresses with a zone are skipped.
func Addresses(nodes []corev1.Node, private bool) []string {
	kind := corev1.NodeExternalIP
	if private {
		kind = corev1.NodeInternalIP
	}

	var ips []string

	for i := range nodes {
		for _, address := range nodes[i].Status.Addresses {
			if address.Type != kind {
				continue
			}

			ip, err := netip.ParseAddr(address.Address)
			if err != nil || ip.Zone() != "" || (private && !ip.Is4()) {
				continue
			}

			ips = append(ips, ip.String())
		}
	}

	return ips
}

// Plan returns ips sorted as strings, without duplicates, and at most limit
// of them; ordering before the cut keeps the chosen set stable. The second
// result is how many unique addresses the cut removed.
func Plan(ips []string, limit int) ([]string, int) {
	planned := slices.Compact(slices.Sorted(slices.Values(ips)))
	if len(planned) <= limit {
		return planned, 0
	}

	return planned[:limit], len(planned) - limit
}
