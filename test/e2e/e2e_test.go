//go:build e2e

package e2e_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/hetznercloud/hcloud-go/v2/hcloud/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"

	"github.com/aenix-io/go-robotlb/test/fakehcloud"
)

func TestServiceGetsABalancerOnTheNodesAndLosesItWhenDeleted(t *testing.T) {
	controller(t)

	ns := namespace(t)
	svc := service(t, ns, "web", defaultClass, nil)
	nodes := workerIPs(t)

	balancer := converged(t, svc, func(c *assert.CollectT, b schema.LoadBalancer) {
		assert.Equal(c, nodes, targetIPs(b))
		assert.True(c, forwards(b, get(t.Context(), c, svc)), "%+v", b.Services)
	})
	assert.Equal(t, "web."+ns, balancer.Name)

	got := published(t, svc)
	assert.Contains(t, got.Finalizers, finalizer)
	assert.Equal(t, balancer.PublicNet.IPv4.IP, got.Status.LoadBalancer.Ingress[0].IP)

	require.NoError(t, kube.CoreV1().Services(ns).Delete(t.Context(), svc.Name, metav1.DeleteOptions{}))
	require.Eventually(t, func() bool {
		_, err := kube.CoreV1().Services(ns).Get(t.Context(), svc.Name, metav1.GetOptions{})

		return apierrors.IsNotFound(err)
	}, waitFor, tick, "the finalizer was not removed")

	assert.Empty(t, fake.owned(t.Context(), t, string(svc.UID)), "the balancer is deleted before the finalizer goes")
	assert.True(t, slices.ContainsFunc(deletes(fake.journal(t)), func(r fakehcloud.Request) bool {
		return r.Path == "/load_balancers/"+itoa(balancer.ID)
	}))
}

// An installation of robotlb left its balancer under the bare service
// name, without the owner label, with the nodes as IP targets.
func TestBalancerAnOldInstallationLeftIsAdoptedNotRecreated(t *testing.T) {
	uninstall(t)

	ns := namespace(t)
	svc := service(t, ns, ns, "robotlb", nil)
	id := fake.seedBalancer(t, &schema.LoadBalancer{
		Name:       svc.Name,
		Targets:    ipTargets(workerIPs(t)),
		Services:   tcpService(svc.Spec.Ports[0].NodePort),
		PrivateNet: []schema.LoadBalancerPrivateNet{{Network: fake.networkID(t), IP: "10.0.0.2"}},
	})
	before := fake.balancer(t, id)

	fake.clearJournal(t)
	install(t)

	after := converged(t, svc, func(*assert.CollectT, schema.LoadBalancer) {})
	assert.Equal(t, id, after.ID)
	assert.Equal(t, before.Name, after.Name)
	assert.Equal(t, before.PublicNet, after.PublicNet)
	assert.Equal(t, before.PrivateNet, after.PrivateNet)
	assert.Equal(t, before.PublicNet.IPv4.IP, published(t, svc).Status.LoadBalancer.Ingress[0].IP)

	journal := fake.journal(t)
	assert.Empty(t, creates(journal))
	assert.Empty(t, deletes(journal))
}

// The balancer is under a name the controller would never give or look up,
// so only the owner label can lead to it.
func TestBalancerLabelledForTheServiceIsUsedWhateverItsName(t *testing.T) {
	uninstall(t)

	ns := namespace(t)
	svc := service(t, ns, "web", defaultClass, nil)
	id := fake.seedBalancer(t, &schema.LoadBalancer{
		Name:       "kept-" + ns,
		Labels:     map[string]string{uidLabel: string(svc.UID)},
		Targets:    ipTargets(workerIPs(t)),
		Services:   tcpService(svc.Spec.Ports[0].NodePort),
		PrivateNet: []schema.LoadBalancerPrivateNet{{Network: fake.networkID(t), IP: "10.0.0.3"}},
	})
	before := fake.balancer(t, id)

	fake.clearJournal(t)
	install(t)

	assert.Equal(t, before.PublicNet.IPv4.IP, published(t, svc).Status.LoadBalancer.Ingress[0].IP)

	after := converged(t, svc, func(*assert.CollectT, schema.LoadBalancer) {})
	assert.Equal(t, id, after.ID)
	assert.Equal(t, "kept-"+ns, after.Name)

	journal := fake.journal(t)
	assert.Empty(t, creates(journal))
	assert.Empty(t, deletes(journal))
}

// A service of the controller's class created after the other one is the
// proof that the controller has seen both, and its requests in the journal
// are the proof that the journal is the controller's.
func TestServiceOfAnotherClassIsUntouched(t *testing.T) {
	controller(t)

	ns := namespace(t)

	fake.clearJournal(t)

	other := service(t, ns, "other", "example.com/other", nil)
	web := published(t, service(t, ns, "web", defaultClass, nil))

	journal := fake.journal(t)
	require.True(t, slices.ContainsFunc(journal, func(r fakehcloud.Request) bool {
		return strings.Contains(r.Query.Encode()+" "+r.Body, string(web.UID))
	}), "the journal holds the requests for the service of the controller's class")

	for _, request := range journal {
		assert.NotContains(t, request.Path+"?"+request.Query.Encode()+" "+request.Body, string(other.UID))
		assert.NotContains(t, []string{"other", "other." + ns}, request.Query.Get("name"))
	}

	got := get(t.Context(), t, other)
	assert.Empty(t, got.Finalizers)
	assert.Empty(t, got.Status.LoadBalancer.Ingress)

	events, err := kube.CoreV1().Events(ns).List(t.Context(), metav1.ListOptions{
		FieldSelector: fields.OneTermEqualSelector("involvedObject.uid", string(other.UID)).String(),
	})
	require.NoError(t, err)
	assert.Empty(t, events.Items)
}

func TestPrivateOnlyServicePublishesThePrivateAddress(t *testing.T) {
	controller(t)

	ns := namespace(t)
	svc := service(t, ns, "internal", defaultClass, map[string]string{"robotlb/lb-public-interface": "false"})

	balancer := converged(t, svc, func(c *assert.CollectT, b schema.LoadBalancer) {
		assert.False(c, b.PublicNet.Enabled)
		assert.Len(c, b.PrivateNet, 1)
	})
	assert.Equal(t, balancer.PrivateNet[0].IP, published(t, svc).Status.LoadBalancer.Ingress[0].IP)
}

func TestLeaderHandsOverWithoutASecondBalancer(t *testing.T) {
	controller(t, "leaderElection.enabled=true", "replicas=2")

	ns := namespace(t)
	svc := service(t, ns, "web", defaultClass, nil)
	forwarding := func(c *assert.CollectT, b schema.LoadBalancer) {
		assert.True(c, forwards(b, get(t.Context(), c, svc)), "%+v", b.Services)
	}
	first := converged(t, svc, forwarding)

	leader := holder(t.Context(), t)
	require.NotEmpty(t, leader, "a replica holds the lease")
	require.NoError(t, kube.CoreV1().Pods(releaseNamespace).Delete(t.Context(), leader, metav1.DeleteOptions{}))
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		next := holder(t.Context(), c)
		assert.NotEmpty(c, next)
		assert.NotEqual(c, leader, next)
	}, waitFor, tick, "no replica took the lease over from %s", leader)

	changed := get(t.Context(), t, svc)
	changed.Spec.Ports = append(changed.Spec.Ports, corev1.ServicePort{Name: "https", Protocol: corev1.ProtocolTCP, Port: 443})
	_, err := kube.CoreV1().Services(ns).Update(t.Context(), changed, metav1.UpdateOptions{})
	require.NoError(t, err)

	after := converged(t, svc, forwarding)
	assert.Equal(t, first.ID, after.ID)
	assert.Len(t, slices.DeleteFunc(creates(fake.journal(t)), func(r fakehcloud.Request) bool {
		return !strings.Contains(r.Body, string(svc.UID))
	}), 1, "one balancer was created for the service")
}

// holder returns the pod that holds the leader lease, or "" while nobody
// holds it.
func holder(ctx context.Context, t tester) string {
	t.Helper()

	lease, err := kube.CoordinationV1().Leases(releaseNamespace).Get(ctx, release, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return ""
	}

	require.NoError(t, err)

	if lease.Spec.HolderIdentity == nil {
		return ""
	}

	pod, _, _ := strings.Cut(*lease.Spec.HolderIdentity, "_")

	return pod
}
