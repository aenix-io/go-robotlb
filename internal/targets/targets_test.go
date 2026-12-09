package targets_test

import (
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/sets"

	"github.com/aenix-io/go-robotlb/internal/targets"
)

const (
	excludeLabel    = "node.kubernetes.io/exclude-from-external-load-balancers"
	autoscalerTaint = "ToBeDeletedByClusterAutoscaler"
)

func newNode(name string, mutate ...func(*corev1.Node)) corev1.Node {
	node := corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{}}}
	for _, m := range mutate {
		m(&node)
	}

	return node
}

func labelled(key, value string) func(*corev1.Node) {
	return func(n *corev1.Node) { n.Labels[key] = value }
}

func deleting(n *corev1.Node) {
	n.DeletionTimestamp = new(metav1.NewTime(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)))
}

func tainted(key string, effect corev1.TaintEffect) func(*corev1.Node) {
	return func(n *corev1.Node) { n.Spec.Taints = append(n.Spec.Taints, corev1.Taint{Key: key, Effect: effect}) }
}

func cordoned(n *corev1.Node) {
	n.Spec.Unschedulable = true
	tainted(corev1.TaintNodeUnschedulable, corev1.TaintEffectNoSchedule)(n)
}

func notReady(n *corev1.Node) {
	n.Status.Conditions = append(n.Status.Conditions, corev1.NodeCondition{Type: corev1.NodeReady, Status: corev1.ConditionFalse})
	tainted(corev1.TaintNodeNotReady, corev1.TaintEffectNoExecute)(n)
}

func addressed(kind corev1.NodeAddressType, address string) func(*corev1.Node) {
	return func(n *corev1.Node) {
		n.Status.Addresses = append(n.Status.Addresses, corev1.NodeAddress{Type: kind, Address: address})
	}
}

func names(nodes []corev1.Node) []string {
	result := make([]string, 0, len(nodes))
	for i := range nodes {
		result = append(result, nodes[i].Name)
	}

	return result
}

func TestNodeWithoutExclusionsIsAdmitted(t *testing.T) {
	t.Parallel()

	node := newNode("worker", labelled("role", "edge"), tainted("dedicated", corev1.TaintEffectNoSchedule))
	assert.True(t, targets.Admitted(&node))
}

func TestNodeExcludedFromExternalLoadBalancersIsNotAdmittedWhateverTheLabelValue(t *testing.T) {
	t.Parallel()

	plain := newNode("worker")
	require.True(t, targets.Admitted(&plain), "the same node without it is not admitted")

	for _, value := range []string{"true", "", "false"} {
		node := newNode("worker", labelled(excludeLabel, value))
		assert.False(t, targets.Admitted(&node), "label value %q", value)
	}
}

func TestNodeWithADeletionTimestampIsNotAdmitted(t *testing.T) {
	t.Parallel()

	plain := newNode("worker")
	require.True(t, targets.Admitted(&plain), "the same node without it is not admitted")

	node := newNode("worker", deleting)
	assert.False(t, targets.Admitted(&node))
}

func TestNodeTaintedForDeletionByTheClusterAutoscalerIsNotAdmittedWhateverTheEffect(t *testing.T) {
	t.Parallel()

	plain := newNode("worker")
	require.True(t, targets.Admitted(&plain), "the same node without it is not admitted")

	for _, effect := range []corev1.TaintEffect{corev1.TaintEffectNoSchedule, corev1.TaintEffectPreferNoSchedule, corev1.TaintEffectNoExecute} {
		node := newNode("worker", tainted(autoscalerTaint, effect))
		assert.False(t, targets.Admitted(&node), "effect %s", effect)
	}
}

func TestCordonedNodeIsAdmitted(t *testing.T) {
	t.Parallel()

	excluded := newNode("worker", cordoned, deleting)
	require.False(t, targets.Admitted(&excluded), "the same node with a deletion timestamp is admitted")

	node := newNode("worker", cordoned)
	assert.True(t, targets.Admitted(&node))
}

func TestNotReadyNodeIsAdmitted(t *testing.T) {
	t.Parallel()

	excluded := newNode("worker", notReady, tainted(corev1.TaintNodeUnreachable, corev1.TaintEffectNoExecute), deleting)
	require.False(t, targets.Admitted(&excluded), "the same node with a deletion timestamp is admitted")

	node := newNode("worker", notReady, tainted(corev1.TaintNodeUnreachable, corev1.TaintEffectNoExecute))
	assert.True(t, targets.Admitted(&node))
}

func TestNodeMarkedAsAutoscalerDeletionCandidateIsAdmitted(t *testing.T) {
	t.Parallel()

	excluded := newNode("worker", tainted("DeletionCandidateOfClusterAutoscaler", corev1.TaintEffectPreferNoSchedule), tainted(autoscalerTaint, corev1.TaintEffectNoSchedule))
	require.False(t, targets.Admitted(&excluded), "the same node about to be deleted is admitted")

	node := newNode("worker", tainted("DeletionCandidateOfClusterAutoscaler", corev1.TaintEffectPreferNoSchedule))
	assert.True(t, targets.Admitted(&node))
}

type conditions struct {
	ready, serving, terminating *bool
}

func endpoint(nodeName string, c conditions) discoveryv1.Endpoint {
	return discoveryv1.Endpoint{
		Addresses:  []string{"10.244.0.1"},
		NodeName:   &nodeName,
		Conditions: discoveryv1.EndpointConditions{Ready: c.ready, Serving: c.serving, Terminating: c.terminating},
	}
}

func slice(endpoints ...discoveryv1.Endpoint) *discoveryv1.EndpointSlice {
	return &discoveryv1.EndpointSlice{AddressType: discoveryv1.AddressTypeIPv4, Endpoints: endpoints}
}

func TestSliceNodesTakesEndpointsThatAreReadyOrServingAndTerminating(t *testing.T) {
	t.Parallel()

	yes, no := new(true), new(false)

	// Unset ready and serving count as true, unset terminating as false.
	cases := []struct {
		conditions conditions
		taken      bool
	}{
		{conditions{nil, nil, nil}, true},
		{conditions{nil, nil, yes}, true},
		{conditions{nil, nil, no}, true},
		{conditions{nil, yes, nil}, true},
		{conditions{nil, yes, yes}, true},
		{conditions{nil, yes, no}, true},
		{conditions{nil, no, nil}, true},
		{conditions{nil, no, yes}, true},
		{conditions{nil, no, no}, true},
		{conditions{yes, nil, nil}, true},
		{conditions{yes, nil, yes}, true},
		{conditions{yes, nil, no}, true},
		{conditions{yes, yes, nil}, true},
		{conditions{yes, yes, yes}, true},
		{conditions{yes, yes, no}, true},
		{conditions{yes, no, nil}, true},
		{conditions{yes, no, yes}, true},
		{conditions{yes, no, no}, true},
		{conditions{no, nil, nil}, false},
		{conditions{no, nil, yes}, true},
		{conditions{no, nil, no}, false},
		{conditions{no, yes, nil}, false},
		{conditions{no, yes, yes}, true},
		{conditions{no, yes, no}, false},
		{conditions{no, no, nil}, false},
		{conditions{no, no, yes}, false},
		{conditions{no, no, no}, false},
	}

	show := func(value *bool) string {
		if value == nil {
			return "unset"
		}

		if *value {
			return "true"
		}

		return "false"
	}

	for _, c := range cases {
		got := targets.SliceNodes(slice(endpoint("worker", c.conditions)))
		assert.Equal(t, c.taken, got.Has("worker"), "ready=%s serving=%s terminating=%s",
			show(c.conditions.ready), show(c.conditions.serving), show(c.conditions.terminating))
	}
}

func TestSliceNodesDropsEndpointsWithoutANodeName(t *testing.T) {
	t.Parallel()

	withoutName := discoveryv1.Endpoint{Addresses: []string{"10.244.0.2"}}
	withEmptyName := endpoint("", conditions{})

	got := targets.SliceNodes(slice(withoutName, withEmptyName, endpoint("worker", conditions{})))
	assert.Equal(t, []string{"worker"}, sets.List(got))
}

func TestSliceNodesTakesANodeWithOneEligibleEndpointAmongOthers(t *testing.T) {
	t.Parallel()

	got := targets.SliceNodes(slice(
		endpoint("worker-a", conditions{ready: new(false), serving: new(false)}),
		endpoint("worker-a", conditions{ready: new(true)}),
		endpoint("worker-b", conditions{ready: new(false), serving: new(true), terminating: new(false)}),
	))
	assert.Equal(t, []string{"worker-a"}, sets.List(got))
}

func TestSliceRebuiltOnTheSameNodesIsNotAChange(t *testing.T) {
	t.Parallel()

	previous := slice(endpoint("worker-a", conditions{}), endpoint("worker-b", conditions{}))
	require.True(t, targets.SliceChanged(previous, slice(endpoint("worker-a", conditions{}))), "losing a node is not a change")

	moved := slice(endpoint("worker-a", conditions{}), endpoint("worker-b", conditions{}))
	moved.Endpoints[0].Addresses = []string{"10.244.9.9"}

	scaled := slice(endpoint("worker-a", conditions{}), endpoint("worker-a", conditions{}), endpoint("worker-b", conditions{}))

	draining := slice(
		endpoint("worker-a", conditions{ready: new(false), serving: new(true), terminating: new(true)}),
		endpoint("worker-b", conditions{}),
	)

	withPending := slice(endpoint("worker-a", conditions{}), endpoint("worker-b", conditions{}), discoveryv1.Endpoint{Addresses: []string{"10.244.0.3"}})

	relabelled := slice(endpoint("worker-a", conditions{}), endpoint("worker-b", conditions{}))
	relabelled.Labels = map[string]string{"endpointslice.kubernetes.io/managed-by": "other"}
	relabelled.ResourceVersion = "42"

	for name, current := range map[string]*discoveryv1.EndpointSlice{
		"addresses changed":                     moved,
		"second endpoint on a node":             scaled,
		"endpoint serving and terminating":      draining,
		"endpoint without a node":               withPending,
		"metadata changed":                      relabelled,
		"endpoints reordered on the same nodes": slice(endpoint("worker-b", conditions{}), endpoint("worker-a", conditions{})),
	} {
		assert.False(t, targets.SliceChanged(previous, current), name)
	}
}

func TestSliceGainingOrLosingANodeIsAChange(t *testing.T) {
	t.Parallel()

	previous := slice(endpoint("worker-a", conditions{}), endpoint("worker-b", conditions{}))
	require.False(t, targets.SliceChanged(previous, slice(endpoint("worker-a", conditions{}), endpoint("worker-b", conditions{}))), "the same nodes are a change")

	for name, current := range map[string]*discoveryv1.EndpointSlice{
		"node added":    slice(endpoint("worker-a", conditions{}), endpoint("worker-b", conditions{}), endpoint("worker-c", conditions{})),
		"node removed":  slice(endpoint("worker-a", conditions{})),
		"node replaced": slice(endpoint("worker-a", conditions{}), endpoint("worker-c", conditions{})),
		"only endpoint of a node not ready": slice(
			endpoint("worker-a", conditions{}),
			endpoint("worker-b", conditions{ready: new(false), serving: new(false)}),
		),
		"no endpoints left": slice(),
	} {
		assert.True(t, targets.SliceChanged(previous, current), name)
	}
}

// fleet is a cluster whose node names say what each node is.
func fleet() []corev1.Node {
	return []corev1.Node{
		newNode("edge-1", labelled("role", "edge")),
		newNode("edge-cordoned", labelled("role", "edge"), cordoned),
		newNode("edge-not-ready", labelled("role", "edge"), notReady),
		newNode("edge-excluded", labelled("role", "edge"), labelled(excludeLabel, "true")),
		newNode("edge-deleting", labelled("role", "edge"), deleting),
		newNode("edge-autoscaled-away", labelled("role", "edge"), tainted(autoscalerTaint, corev1.TaintEffectNoSchedule)),
		newNode("core-1", labelled("role", "core")),
	}
}

var everyMode = map[string]targets.Mode{
	"cluster":       targets.ModeCluster,
	"local":         targets.ModeLocal,
	"selector-only": targets.ModeSelectorOnly,
}

// everyNodeName hosts an endpoint on every node of fleet.
func everyNodeName() sets.Set[string] {
	return sets.New(names(fleet())...)
}

func TestClusterModeTakesEveryAdmittedNode(t *testing.T) {
	t.Parallel()

	got := targets.Select(fleet(), targets.ModeCluster, sets.New("core-1"), nil)
	assert.ElementsMatch(t, []string{"edge-1", "edge-cordoned", "edge-not-ready", "core-1"}, names(got))
}

func TestLocalModeTakesTheAdmittedNodesThatHostEndpoints(t *testing.T) {
	t.Parallel()

	endpointNodes := sets.New("edge-1", "edge-not-ready", "edge-excluded", "edge-deleting", "gone")

	got := targets.Select(fleet(), targets.ModeLocal, endpointNodes, nil)
	assert.ElementsMatch(t, []string{"edge-1", "edge-not-ready"}, names(got))
}

func TestLocalModeWithoutEndpointsTakesNoNode(t *testing.T) {
	t.Parallel()

	require.Equal(t, []string{"edge-1"}, names(targets.Select(fleet(), targets.ModeLocal, sets.New("edge-1"), nil)), "an endpoint node is not taken")

	assert.Empty(t, targets.Select(fleet(), targets.ModeLocal, nil, nil))
	assert.Empty(t, targets.Select(fleet(), targets.ModeLocal, sets.New[string](), nil))
}

func TestSelectorOnlyModeTakesEveryAdmittedNodeWhateverTheEndpoints(t *testing.T) {
	t.Parallel()

	got := targets.Select(fleet(), targets.ModeSelectorOnly, sets.New("core-1"), nil)
	assert.ElementsMatch(t, []string{"edge-1", "edge-cordoned", "edge-not-ready", "core-1"}, names(got))
}

func TestNodeSelectorFiltersTheNodesOfEveryMode(t *testing.T) {
	t.Parallel()

	selector, err := labels.Parse("role=edge")
	require.NoError(t, err)

	for name, mode := range everyMode {
		got := targets.Select(fleet(), mode, sets.New("edge-1", "core-1"), selector)

		want := []string{"edge-1", "edge-cordoned", "edge-not-ready"}
		if mode == targets.ModeLocal {
			want = []string{"edge-1"}
		}

		assert.ElementsMatch(t, want, names(got), name)
	}
}

func TestEmptyNodeSelectorFiltersNothing(t *testing.T) {
	t.Parallel()

	got := targets.Select(fleet(), targets.ModeCluster, nil, labels.Everything())
	assert.ElementsMatch(t, []string{"edge-1", "edge-cordoned", "edge-not-ready", "core-1"}, names(got))
}

func TestNoModeTakesANodeThatIsNotAdmitted(t *testing.T) {
	t.Parallel()

	for name, mode := range everyMode {
		got := names(targets.Select(fleet(), mode, everyNodeName(), nil))
		require.Contains(t, got, "edge-1", name)
		assert.NotContains(t, got, "edge-excluded", name)
		assert.NotContains(t, got, "edge-deleting", name)
		assert.NotContains(t, got, "edge-autoscaled-away", name)
	}
}

func TestEveryModeKeepsCordonedAndNotReadyNodes(t *testing.T) {
	t.Parallel()

	for name, mode := range everyMode {
		got := names(targets.Select(fleet(), mode, everyNodeName(), nil))
		require.NotContains(t, got, "edge-excluded", name)
		assert.Contains(t, got, "edge-cordoned", name)
		assert.Contains(t, got, "edge-not-ready", name)
	}
}

func dualStackNode(name, octet string) corev1.Node {
	return newNode(name,
		addressed(corev1.NodeHostName, name),
		addressed(corev1.NodeInternalIP, "10.0.0."+octet),
		addressed(corev1.NodeInternalIP, "fd00::"+octet),
		addressed(corev1.NodeExternalIP, "192.0.2."+octet),
		addressed(corev1.NodeExternalIP, "2001:db8::"+octet),
		addressed(corev1.NodeInternalDNS, name+".example.com"),
		addressed(corev1.NodeExternalDNS, name+".example.org"),
	)
}

func TestPrivateAddressesAreTheIPv4InternalIPsOnly(t *testing.T) {
	t.Parallel()

	got := targets.Addresses([]corev1.Node{dualStackNode("worker-a", "1"), dualStackNode("worker-b", "2")}, true)
	assert.ElementsMatch(t, []string{"10.0.0.1", "10.0.0.2"}, got)
}

func TestPublicAddressesAreTheExternalIPsOfBothFamilies(t *testing.T) {
	t.Parallel()

	got := targets.Addresses([]corev1.Node{dualStackNode("worker-a", "1"), dualStackNode("worker-b", "2")}, false)
	assert.ElementsMatch(t, []string{"192.0.2.1", "2001:db8::1", "192.0.2.2", "2001:db8::2"}, got)
}

func TestANodeContributesEachOfItsAddresses(t *testing.T) {
	t.Parallel()

	node := newNode("worker",
		addressed(corev1.NodeInternalIP, "10.0.0.1"),
		addressed(corev1.NodeInternalIP, "10.0.1.1"),
		addressed(corev1.NodeExternalIP, "192.0.2.1"),
		addressed(corev1.NodeExternalIP, "198.51.100.1"),
	)

	assert.ElementsMatch(t, []string{"10.0.0.1", "10.0.1.1"}, targets.Addresses([]corev1.Node{node}, true))
	assert.ElementsMatch(t, []string{"192.0.2.1", "198.51.100.1"}, targets.Addresses([]corev1.Node{node}, false))
}

func TestAddressesSkipValuesThatAreNotIPs(t *testing.T) {
	t.Parallel()

	node := newNode("worker",
		addressed(corev1.NodeInternalIP, "10.0.0.1"),
		addressed(corev1.NodeInternalIP, "10.0.0.256"),
		addressed(corev1.NodeInternalIP, ""),
		addressed(corev1.NodeExternalIP, "192.0.2.1"),
		addressed(corev1.NodeExternalIP, "worker.example.com"),
		addressed(corev1.NodeExternalIP, ""),
		addressed(corev1.NodeExternalIP, "fe80::1%eth0"),
	)

	assert.Equal(t, []string{"10.0.0.1"}, targets.Addresses([]corev1.Node{node}, true))
	assert.Equal(t, []string{"192.0.2.1"}, targets.Addresses([]corev1.Node{node}, false))
}

func TestAddressesAreInCanonicalFormSoThatPlanDeduplicatesThem(t *testing.T) {
	t.Parallel()

	nodes := []corev1.Node{
		newNode("worker-a", addressed(corev1.NodeExternalIP, "2001:DB8:0::1")),
		newNode("worker-b", addressed(corev1.NodeExternalIP, "2001:db8::1")),
	}

	addresses := targets.Addresses(nodes, false)
	assert.Equal(t, []string{"2001:db8::1", "2001:db8::1"}, addresses)

	planned, _ := targets.Plan(addresses, 25)
	assert.Equal(t, []string{"2001:db8::1"}, planned)
}

func TestPlanSortsAddressesAsStrings(t *testing.T) {
	t.Parallel()

	got, dropped := targets.Plan([]string{"10.0.0.9", "192.0.2.1", "10.0.0.10", "2001:db8::1"}, 25)
	assert.Equal(t, []string{"10.0.0.10", "10.0.0.9", "192.0.2.1", "2001:db8::1"}, got)
	assert.Zero(t, dropped)
}

func TestPlanDropsDuplicates(t *testing.T) {
	t.Parallel()

	got, dropped := targets.Plan([]string{"10.0.0.2", "10.0.0.1", "10.0.0.2", "10.0.0.1"}, 25)
	assert.Equal(t, []string{"10.0.0.1", "10.0.0.2"}, got)
	assert.Zero(t, dropped)
}

func TestPlanCutsToTheLimitAndCountsTheUniqueAddressesItDropped(t *testing.T) {
	t.Parallel()

	got, dropped := targets.Plan([]string{"10.0.0.4", "10.0.0.3", "10.0.0.3", "10.0.0.2", "10.0.0.1", "10.0.0.4"}, 2)
	assert.Equal(t, []string{"10.0.0.1", "10.0.0.2"}, got)
	assert.Equal(t, 2, dropped)
}

func TestPlanAtTheLimitDropsNothing(t *testing.T) {
	t.Parallel()

	got, dropped := targets.Plan([]string{"10.0.0.2", "10.0.0.1", "10.0.0.1"}, 2)
	assert.Equal(t, []string{"10.0.0.1", "10.0.0.2"}, got)
	assert.Zero(t, dropped)
}

func TestPlanOfNoAddressesIsEmpty(t *testing.T) {
	t.Parallel()

	got, dropped := targets.Plan(nil, 25)
	assert.Empty(t, got)
	assert.Zero(t, dropped)
}

func TestPlanPastTheLimitKeepsTheSameTargetsFromOneCallToTheNext(t *testing.T) {
	t.Parallel()

	ips := []string{"10.0.0.7", "10.0.0.10", "10.0.0.3", "10.0.0.9", "10.0.0.1", "10.0.0.5", "10.0.0.3"}
	want := []string{"10.0.0.1", "10.0.0.10", "10.0.0.3"}

	for range 3 {
		got, dropped := targets.Plan(ips, 3)
		assert.Equal(t, want, got)
		assert.Equal(t, 3, dropped)
	}

	reversed := slices.Clone(ips)
	slices.Reverse(reversed)

	got, _ := targets.Plan(reversed, 3)
	assert.Equal(t, want, got, "the order of the input changed the targets")

	got, _ = targets.Plan(append(slices.Clone(ips), "10.0.0.8"), 3)
	assert.Equal(t, want, got, "an address sorting after the cut changed the targets")
}

func TestPlanNeverExceedsTheLimit(t *testing.T) {
	t.Parallel()

	ips := []string{"10.0.0.1", "10.0.0.2", "10.0.0.3", "10.0.0.4", "10.0.0.5"}

	for limit := range len(ips) + 2 {
		got, dropped := targets.Plan(ips, limit)
		assert.Len(t, got, min(limit, len(ips)), "limit %d", limit)
		assert.Equal(t, len(ips)-len(got), dropped, "limit %d", limit)
	}
}

func TestPlanLeavesItsInputAsItIs(t *testing.T) {
	t.Parallel()

	ips := []string{"10.0.0.9", "10.0.0.10", "10.0.0.9"}
	got, _ := targets.Plan(ips, 1)
	require.Equal(t, []string{"10.0.0.10"}, got)
	assert.Equal(t, []string{"10.0.0.9", "10.0.0.10", "10.0.0.9"}, ips)
}

// baseline is a node every NodeChanged case starts from.
func baseline() *corev1.Node {
	node := newNode("worker",
		labelled("role", "edge"),
		addressed(corev1.NodeInternalIP, "10.0.0.1"),
		addressed(corev1.NodeExternalIP, "192.0.2.1"),
		tainted("dedicated", corev1.TaintEffectNoSchedule),
	)
	node.ResourceVersion = "1"
	node.Status.Conditions = []corev1.NodeCondition{{
		Type:              corev1.NodeReady,
		Status:            corev1.ConditionTrue,
		LastHeartbeatTime: metav1.NewTime(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)),
	}}

	return &node
}

func TestNodeChangeOfLabelsAddressesDeletionOrAutoscalerTaintIsReported(t *testing.T) {
	t.Parallel()

	require.False(t, targets.NodeChanged(baseline(), baseline()), "an identical node is a change")

	for name, change := range map[string]func(*corev1.Node){
		"label added":            labelled("zone", "fsn1"),
		"label value changed":    labelled("role", "core"),
		"label removed":          func(n *corev1.Node) { delete(n.Labels, "role") },
		"excluded by label":      labelled(excludeLabel, ""),
		"address added":          addressed(corev1.NodeExternalIP, "2001:db8::1"),
		"address changed":        func(n *corev1.Node) { n.Status.Addresses[1].Address = "192.0.2.2" },
		"address removed":        func(n *corev1.Node) { n.Status.Addresses = n.Status.Addresses[:1] },
		"address type changed":   func(n *corev1.Node) { n.Status.Addresses[0].Type = corev1.NodeExternalIP },
		"deletion timestamp set": deleting,
		"autoscaler taint added": tainted(autoscalerTaint, corev1.TaintEffectNoSchedule),
	} {
		current := baseline()
		change(current)
		assert.True(t, targets.NodeChanged(baseline(), current), name)
	}

	withTaint := baseline()
	tainted(autoscalerTaint, corev1.TaintEffectNoSchedule)(withTaint)
	assert.True(t, targets.NodeChanged(withTaint, baseline()), "autoscaler taint removed")
}

func TestNodeReadinessCordoningAndHeartbeatsAreNotAChange(t *testing.T) {
	t.Parallel()

	relabelled := baseline()
	labelled("zone", "fsn1")(relabelled)
	require.True(t, targets.NodeChanged(baseline(), relabelled), "a label added is not a change")

	for name, change := range map[string]func(*corev1.Node){
		"nothing":     func(*corev1.Node) {},
		"not ready":   func(n *corev1.Node) { n.Status.Conditions[0].Status = corev1.ConditionFalse },
		"cordoned":    cordoned,
		"heartbeat":   func(n *corev1.Node) { n.Status.Conditions[0].LastHeartbeatTime = metav1.Now() },
		"new version": func(n *corev1.Node) { n.ResourceVersion = "2" },
		"annotated":   func(n *corev1.Node) { n.Annotations = map[string]string{"example.com/note": "x"} },
		"other taint": tainted(corev1.TaintNodeNotReady, corev1.TaintEffectNoExecute),
		"other taint removed": func(n *corev1.Node) {
			n.Spec.Taints = nil
		},
		"capacity changed": func(n *corev1.Node) {
			n.Status.Capacity = corev1.ResourceList{corev1.ResourcePods: resource.MustParse("110")}
		},
	} {
		current := baseline()
		change(current)
		assert.False(t, targets.NodeChanged(baseline(), current), name)
	}

	before, after := baseline(), baseline()
	cordoned(before)
	assert.False(t, targets.NodeChanged(before, after), "uncordoned")

	before, after = baseline(), baseline()
	tainted(autoscalerTaint, corev1.TaintEffectNoSchedule)(before)
	after.Spec.Taints = append(after.Spec.Taints, corev1.Taint{Key: autoscalerTaint, Value: "1767225600", Effect: corev1.TaintEffectNoExecute})
	assert.False(t, targets.NodeChanged(before, after), "autoscaler taint value and effect changed")

	before, after = baseline(), baseline()
	deleting(before)
	after.DeletionTimestamp = new(metav1.NewTime(time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)))
	assert.False(t, targets.NodeChanged(before, after), "deletion timestamp moved")
}
