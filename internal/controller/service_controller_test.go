package controller_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/aenix-io/go-robotlb/internal/controller"
)

// The reconciler is a stub until the controller lands; the pull request
// that implements it replaces this test with the reconcile contract.
func TestServiceReconcilerStubLeavesTheServiceAsItIs(t *testing.T) {
	t.Parallel()

	key := types.NamespacedName{Namespace: "shop", Name: "web"}
	fakeClient := fake.NewClientBuilder().WithObjects(&corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace, UID: "uid-1"},
		Spec: corev1.ServiceSpec{
			Type:  corev1.ServiceTypeLoadBalancer,
			Ports: []corev1.ServicePort{{Port: 80, NodePort: 30080, Protocol: corev1.ProtocolTCP}},
		},
	}).Build()

	var before corev1.Service

	require.NoError(t, fakeClient.Get(t.Context(), key, &before))

	reconciler := &controller.ServiceReconciler{Client: fakeClient}
	result, err := reconciler.Reconcile(t.Context(), ctrl.Request{NamespacedName: key})

	require.NoError(t, err)
	assert.Equal(t, ctrl.Result{}, result)

	var after corev1.Service

	require.NoError(t, fakeClient.Get(t.Context(), key, &after))
	assert.Equal(t, before.ResourceVersion, after.ResourceVersion, "the stub wrote the service")
}
