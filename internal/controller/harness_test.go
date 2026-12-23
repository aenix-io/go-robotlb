package controller_test

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/aenix-io/go-robotlb/internal/config"
	"github.com/aenix-io/go-robotlb/internal/controller"
	"github.com/aenix-io/go-robotlb/internal/hetzner"
	"github.com/aenix-io/go-robotlb/internal/memo"
)

const (
	namespace = "shop"
	token     = "hcloud0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUV"
	ownClass  = "robotlb.aenix.io/hetzner"
	otherFin  = "example.com/keep"
)

// testConfig is the configuration of a process started with args and the
// test token, read the way the command reads it.
func testConfig(t *testing.T, args ...string) *config.Config {
	t.Helper()

	flags := pflag.NewFlagSet("robotlb", pflag.ContinueOnError)
	settings, err := config.Bind(flags)
	require.NoError(t, err)
	require.NoError(t, flags.Parse(append([]string{"--hcloud-token=" + token}, args...)))

	cfg, err := config.Load(settings)
	require.NoError(t, err)

	return cfg
}

// fakeBalancers records every call and answers with what the test set.
type fakeBalancers struct {
	mu         sync.Mutex
	calls      []string
	specs      []hetzner.Spec
	releases   []string
	result     hetzner.Result
	err        error
	releaseErr error
	// addresses are what Release hands beforeDelete; releaseResult is what it
	// answers.
	addresses     []string
	releaseResult hetzner.ReleaseResult
	// beforeCall runs at the start of every mutating call.
	beforeCall func()
	// deadlines are how long each Reconcile and Release had left to run.
	deadlines []time.Duration
	// hang makes Reconcile wait for its deadline, then fail with the
	// balancer it reached.
	hang bool
}

func (f *fakeBalancers) deadline(ctx context.Context) {
	deadline, ok := ctx.Deadline()
	if !ok {
		f.deadlines = append(f.deadlines, -1)

		return
	}

	f.deadlines = append(f.deadlines, time.Until(deadline))
}

var _ hetzner.Balancers = (*fakeBalancers)(nil)

func (f *fakeBalancers) Reconcile(ctx context.Context, spec *hetzner.Spec) (hetzner.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.beforeCall != nil {
		f.beforeCall()
	}

	f.deadline(ctx)
	f.calls = append(f.calls, "reconcile")
	f.specs = append(f.specs, *spec)

	if f.hang {
		<-ctx.Done()

		return f.result, errors.Wrap(ctx.Err(), "failed to add a target")
	}

	return f.result, f.err
}

// Release hands beforeDelete the addresses of the service's balancers, as
// the client does, and records the delete once beforeDelete succeeds.
func (f *fakeBalancers) Release(ctx context.Context, serviceUID string, beforeDelete func(addresses []string) error) (hetzner.ReleaseResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.beforeCall != nil {
		f.beforeCall()
	}

	f.deadline(ctx)
	f.calls = append(f.calls, "release")

	if beforeDelete != nil {
		err := beforeDelete(f.addresses)
		if err != nil {
			return hetzner.ReleaseResult{}, err
		}
	}

	f.releases = append(f.releases, serviceUID)

	return f.releaseResult, f.releaseErr
}

func (f *fakeBalancers) MaxTargets(context.Context, string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, "max-targets")

	return 25, nil
}

func (f *fakeBalancers) Calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Clone(f.calls)
}

func (f *fakeBalancers) LastSpec(t *testing.T) hetzner.Spec {
	t.Helper()

	f.mu.Lock()
	defer f.mu.Unlock()

	require.NotEmpty(t, f.specs, "the balancer was never reconciled")

	return f.specs[len(f.specs)-1]
}

type recorded struct {
	Regarding string
	Type      string
	Reason    string
	Note      string
}

// fakeRecorder records every event.
type fakeRecorder struct {
	mu     sync.Mutex
	events []recorded
}

func (f *fakeRecorder) Event(regarding runtime.Object, eventtype, reason, message string) {
	f.mu.Lock()
	defer f.mu.Unlock()

	name := ""
	if object, ok := regarding.(client.Object); ok {
		name = object.GetNamespace() + "/" + object.GetName()
	}

	f.events = append(f.events, recorded{Regarding: name, Type: eventtype, Reason: reason, Note: message})
}

func (f *fakeRecorder) Eventf(regarding runtime.Object, eventtype, reason, messageFmt string, args ...any) {
	f.Event(regarding, eventtype, reason, fmt.Sprintf(messageFmt, args...))
}

func (f *fakeRecorder) AnnotatedEventf(regarding runtime.Object, _ map[string]string, eventtype, reason, messageFmt string, args ...any) {
	f.Eventf(regarding, eventtype, reason, messageFmt, args...)
}

func (f *fakeRecorder) Events() []recorded {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Clone(f.events)
}

// harness is a reconciler over a fake API server.
type harness struct {
	client    client.Client
	balancers *fakeBalancers
	recorder  *fakeRecorder
	memo      *memo.Memo
	now       time.Time
	writes    []string
	reconcile *controller.ServiceReconciler
}

type harnessOption func(*harnessOptions)

type harnessOptions struct {
	args  []string
	funcs interceptor.Funcs
}

func withArgs(args ...string) harnessOption {
	return func(o *harnessOptions) { o.args = append(o.args, args...) }
}

func withInterceptor(funcs interceptor.Funcs) harnessOption {
	return func(o *harnessOptions) { o.funcs = funcs }
}

func newHarness(t *testing.T, objects []client.Object, opts ...harnessOption) *harness {
	t.Helper()

	var options harnessOptions
	for _, opt := range opts {
		opt(&options)
	}

	h := &harness{
		balancers: &fakeBalancers{},
		recorder:  &fakeRecorder{},
		memo:      &memo.Memo{},
		now:       time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC),
	}

	funcs := options.funcs
	patch, subResourcePatch := funcs.Patch, funcs.SubResourcePatch
	funcs.Patch = func(ctx context.Context, c client.WithWatch, obj client.Object, p client.Patch, opts ...client.PatchOption) error {
		h.writes = append(h.writes, "patch")
		if patch != nil {
			return patch(ctx, c, obj, p, opts...)
		}

		return c.Patch(ctx, obj, p, opts...)
	}
	funcs.SubResourcePatch = func(ctx context.Context, c client.Client, sub string, obj client.Object, p client.Patch, opts ...client.SubResourcePatchOption) error {
		h.writes = append(h.writes, "status")
		if subResourcePatch != nil {
			return subResourcePatch(ctx, c, sub, obj, p, opts...)
		}

		return c.SubResource(sub).Patch(ctx, obj, p, opts...)
	}

	h.client = fake.NewClientBuilder().
		WithObjects(objects...).
		WithStatusSubresource(&corev1.Service{}).
		WithInterceptorFuncs(funcs).
		Build()

	h.reconcile = &controller.ServiceReconciler{
		Client:    h.client,
		Balancers: h.balancers,
		Recorder:  h.recorder,
		Config:    testConfig(t, options.args...),
		Memo:      h.memo,
		Now:       func() time.Time { return h.now },
	}

	return h
}

func (h *harness) run(t *testing.T, name string) (ctrl.Result, error) {
	t.Helper()

	return h.reconcile.Reconcile(t.Context(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: namespace, Name: name}}) //nolint:wrapcheck // the tests assert on the error Reconcile returns
}

// restart replaces the reconciler by one that starts with nothing in
// memory over the same API server, Hetzner Cloud and events, as after a
// restart or a change of leader.
func (h *harness) restart(metrics *controller.ServiceMetrics) {
	previous := h.reconcile
	h.memo = &memo.Memo{}
	h.reconcile = &controller.ServiceReconciler{
		Client:         previous.Client,
		Balancers:      previous.Balancers,
		Recorder:       previous.Recorder,
		Config:         previous.Config,
		Memo:           h.memo,
		Metrics:        metrics,
		Now:            previous.Now,
		HetznerTimeout: previous.HetznerTimeout,
	}
}

func (h *harness) service(t *testing.T, name string) *corev1.Service {
	t.Helper()

	var svc corev1.Service

	require.NoError(t, h.client.Get(t.Context(), types.NamespacedName{Namespace: namespace, Name: name}, &svc))

	return &svc
}

// lbService is a LoadBalancer Service of the configured class with one TCP
// port, changed by mutate.
func lbService(name string, mutate ...func(*corev1.Service)) *corev1.Service {
	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: namespace, UID: types.UID("uid-" + name), ResourceVersion: "1",
		},
		Spec: corev1.ServiceSpec{
			Type:              corev1.ServiceTypeLoadBalancer,
			LoadBalancerClass: new(ownClass),
			Ports:             []corev1.ServicePort{{Name: "http", Port: 80, NodePort: 30080, Protocol: corev1.ProtocolTCP}},
		},
	}

	for _, change := range mutate {
		change(svc)
	}

	return svc
}

func withClass(class string) func(*corev1.Service) {
	return func(svc *corev1.Service) { svc.Spec.LoadBalancerClass = new(class) }
}

func withoutClass(svc *corev1.Service) { svc.Spec.LoadBalancerClass = nil }

func withProxyLabel(value string) func(*corev1.Service) {
	return func(svc *corev1.Service) { svc.Labels = map[string]string{controller.LabelServiceProxyName: value} }
}

func withFinalizers(finalizers ...string) func(*corev1.Service) {
	return func(svc *corev1.Service) { svc.Finalizers = finalizers }
}

func deleting(svc *corev1.Service) {
	svc.DeletionTimestamp = &metav1.Time{Time: time.Date(2026, 12, 1, 11, 0, 0, 0, time.UTC)}
}

func withAnnotations(pairs ...string) func(*corev1.Service) {
	return func(svc *corev1.Service) {
		if svc.Annotations == nil {
			svc.Annotations = map[string]string{}
		}

		for i := 0; i+1 < len(pairs); i += 2 {
			svc.Annotations[pairs[i]] = pairs[i+1]
		}
	}
}

func withIngress(ips ...string) func(*corev1.Service) {
	return func(svc *corev1.Service) {
		for _, ip := range ips {
			svc.Status.LoadBalancer.Ingress = append(svc.Status.LoadBalancer.Ingress, corev1.LoadBalancerIngress{IP: ip})
		}
	}
}

func local(svc *corev1.Service) {
	svc.Spec.ExternalTrafficPolicy = corev1.ServiceExternalTrafficPolicyLocal
	svc.Spec.HealthCheckNodePort = 32000
}

// node is a node with an ExternalIP and an InternalIP, changed by mutate.
func node(name, external, internal string, mutate ...func(*corev1.Node)) *corev1.Node {
	n := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{"kubernetes.io/hostname": name}},
		Status: corev1.NodeStatus{
			Addresses: []corev1.NodeAddress{
				{Type: corev1.NodeExternalIP, Address: external},
				{Type: corev1.NodeInternalIP, Address: internal},
			},
			Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
		},
	}

	for _, change := range mutate {
		change(n)
	}

	return n
}

// slice is an EndpointSlice of service with one endpoint on each of nodes,
// ready as given.
func slice(service, name string, ready bool, nodes ...string) *discoveryv1.EndpointSlice {
	s := &discoveryv1.EndpointSlice{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: namespace, Labels: map[string]string{discoveryv1.LabelServiceName: service},
		},
		AddressType: discoveryv1.AddressTypeIPv4,
	}

	for i, nodeName := range nodes {
		s.Endpoints = append(s.Endpoints, discoveryv1.Endpoint{
			Addresses:  []string{fmt.Sprintf("10.244.0.%d", i+1)},
			NodeName:   new(nodeName),
			Conditions: discoveryv1.EndpointConditions{Ready: new(ready), Serving: new(ready), Terminating: new(false)},
		})
	}

	return s
}

// objects joins test objects into one list.
func objects(groups ...[]client.Object) []client.Object {
	var all []client.Object
	for _, group := range groups {
		all = append(all, group...)
	}

	return all
}

func objs(list ...client.Object) []client.Object { return list }

// threeNodes are three plain nodes; their public addresses sort as given.
func threeNodes() []client.Object {
	return objs(
		node("node-a", "203.0.113.10", "10.0.0.10"),
		node("node-b", "203.0.113.11", "10.0.0.11"),
		node("node-c", "203.0.113.12", "10.0.0.12"),
	)
}

func requireEvents(t *testing.T, h *harness, reason string, count int) []recorded {
	t.Helper()

	var matched []recorded

	for _, e := range h.recorder.Events() {
		if e.Reason == reason {
			matched = append(matched, e)
		}
	}

	require.Len(t, matched, count, "events: %+v", h.recorder.Events())

	return matched
}
