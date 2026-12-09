package targets_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/sets"

	"github.com/aenix-io/go-robotlb/internal/targets"
)

// The stub tests below pin the stubs until the targets logic lands; the
// pull request that implements a function replaces its stub test with
// tests of the behaviour the test name states.

func TestAdmittedKeepsOutExcludedDeletingAndAutoscalerDeletedNodesOnly_NotImplemented(t *testing.T) {
	t.Parallel()

	assert.PanicsWithValue(t, targets.ErrNotImplemented, func() { targets.Admitted(&corev1.Node{}) })
}

func TestNodeChangedReportsLabelAddressDeletionAndAutoscalerTaintChanges_NotImplemented(t *testing.T) {
	t.Parallel()

	assert.PanicsWithValue(t, targets.ErrNotImplemented, func() { targets.NodeChanged(&corev1.Node{}, &corev1.Node{}) })
}

func TestNodeChangedIgnoresReadinessCordoningAndHeartbeats_NotImplemented(t *testing.T) {
	t.Parallel()

	assert.PanicsWithValue(t, targets.ErrNotImplemented, func() { targets.NodeChanged(&corev1.Node{}, &corev1.Node{}) })
}

func TestSliceNodesReturnsNodesOfReadyOrServingTerminatingEndpoints_NotImplemented(t *testing.T) {
	t.Parallel()

	assert.PanicsWithValue(t, targets.ErrNotImplemented, func() { targets.SliceNodes(&discoveryv1.EndpointSlice{}) })
}

func TestSelectUnderClusterTakesEveryAdmittedNodeTheSelectorMatches_NotImplemented(t *testing.T) {
	t.Parallel()

	assert.PanicsWithValue(t, targets.ErrNotImplemented, func() {
		targets.Select(nil, targets.ModeCluster, nil, labels.Everything())
	})
}

func TestSelectUnderLocalTakesAdmittedEndpointNodesTheSelectorMatches_NotImplemented(t *testing.T) {
	t.Parallel()

	assert.PanicsWithValue(t, targets.ErrNotImplemented, func() {
		targets.Select(nil, targets.ModeLocal, sets.New[string](), labels.Everything())
	})
}

func TestSelectUnderSelectorOnlyTakesEveryAdmittedNodeWithoutASelector_NotImplemented(t *testing.T) {
	t.Parallel()

	assert.PanicsWithValue(t, targets.ErrNotImplemented, func() {
		targets.Select(nil, targets.ModeSelectorOnly, nil, nil)
	})
}

func TestAddressesTakesOnlyIPv4InternalIPsInAPrivateNetwork_NotImplemented(t *testing.T) {
	t.Parallel()

	assert.PanicsWithValue(t, targets.ErrNotImplemented, func() { targets.Addresses(nil, true) })
}

func TestAddressesTakesExternalIPsOfBothFamiliesWithoutANetwork_NotImplemented(t *testing.T) {
	t.Parallel()

	assert.PanicsWithValue(t, targets.ErrNotImplemented, func() { targets.Addresses(nil, false) })
}

func TestPlanSortsAsStringsDeduplicatesAndCutsToTheLimit_NotImplemented(t *testing.T) {
	t.Parallel()

	assert.PanicsWithValue(t, targets.ErrNotImplemented, func() { targets.Plan([]string{"192.0.2.2", "192.0.2.1"}, 25) })
}
