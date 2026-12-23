//go:build envtest

package controller_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hetznercloud/hcloud-go/v2/hcloud/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	"github.com/aenix-io/go-robotlb/internal/annotations"
	"github.com/aenix-io/go-robotlb/internal/controller"
	"github.com/aenix-io/go-robotlb/internal/hetzner"
	"github.com/aenix-io/go-robotlb/test/fakehcloud"
)

const runTestHelperEnv = "ROBOTLB_TEST_RUN_HELPER"

// apiServer is the control plane every end-to-end test of the package
// shares; the tests run one at a time, each in its own namespace and with
// its own nodes, which it deletes.
var apiServer *rest.Config

func TestMain(m *testing.M) {
	if os.Getenv(runTestHelperEnv) == "1" {
		os.Exit(m.Run())
	}

	env := &envtest.Environment{}

	restConfig, err := env.Start()
	if err != nil {
		fmt.Fprintln(os.Stderr, "failed to start the control plane:", err)
		os.Exit(1)
	}

	apiServer = restConfig
	code := m.Run()

	_ = env.Stop()

	os.Exit(code)
}

const (
	settle  = 3 * time.Second
	timeout = 30 * time.Second
	tick    = 100 * time.Millisecond
)

// cluster is a running controller over the shared control plane and a
// fake Hetzner Cloud of its own.
type cluster struct {
	client    client.Client
	fake      *fakehcloud.Server
	namespace string
}

// startController starts a controller configured by args against a new
// fake Hetzner Cloud, watching only namespace.
func startController(t *testing.T, namespace string, args ...string) *fakehcloud.Server {
	t.Helper()

	fake := fakehcloud.New()
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)

	// The endpoints are off unless args turn them on: the last flag wins.
	cfg := testConfig(t, append([]string{"--metrics-bind-address=0", "--health-probe-bind-address=0", "--hcloud-endpoint=" + server.URL}, args...)...)
	options := controller.ManagerOptions(cfg)
	options.Controller.SkipNameValidation = new(true)
	options.Cache = cache.Options{DefaultNamespaces: map[string]cache.Config{namespace: {}}}

	mgr, err := ctrl.NewManager(apiServer, options)
	require.NoError(t, err)

	balancers := controller.NewBalancers(cfg, hetzner.WithClock(fakehcloud.NewClock(time.Now())))
	recorder, stopEvents, err := controller.NewEventRecorder(apiServer, mgr.GetScheme())
	require.NoError(t, err)
	require.NoError(t, controller.Setup(mgr, cfg, balancers, recorder))

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)

	go func() { done <- mgr.Start(ctx) }()

	t.Cleanup(func() {
		cancel()
		assert.NoError(t, <-done)
		stopEvents()
	})

	return fake
}

func newCluster(t *testing.T, args ...string) *cluster {
	t.Helper()

	c, err := client.New(apiServer, client.Options{})
	require.NoError(t, err)

	namespace := strings.ToLower(strings.ReplaceAll(t.Name(), "_", "-"))
	// Leave room for "-" and the API server's five-character suffix.
	if len(namespace) > 57 {
		namespace = namespace[:57]
	}

	namespace = strings.Trim(namespace, "-")
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: namespace + "-"}}
	require.NoError(t, c.Create(t.Context(), ns))
	namespace = ns.Name

	return &cluster{client: c, fake: startController(t, namespace, args...), namespace: namespace}
}

// addNode creates a ready node with the public address external.
func (c *cluster) addNode(t *testing.T, name, external string) {
	t.Helper()

	n := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{"kubernetes.io/hostname": name}}}
	require.NoError(t, c.client.Create(t.Context(), n))
	t.Cleanup(func() { _ = c.client.Delete(context.Background(), n) })

	n.Status.Addresses = []corev1.NodeAddress{{Type: corev1.NodeExternalIP, Address: external}}
	n.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue, LastHeartbeatTime: metav1.Now()}}
	require.NoError(t, c.client.Status().Update(t.Context(), n))
}

func (c *cluster) updateNode(t *testing.T, name string, change func(*corev1.Node), status bool) {
	t.Helper()

	var n corev1.Node

	require.NoError(t, c.client.Get(t.Context(), client.ObjectKey{Name: name}, &n))
	change(&n)

	if status {
		require.NoError(t, c.client.Status().Update(t.Context(), &n))
	} else {
		require.NoError(t, c.client.Update(t.Context(), &n))
	}
}

// addService creates a LoadBalancer Service in the cluster's namespace.
func (c *cluster) addService(t *testing.T, name string, mutate ...func(*corev1.Service)) *corev1.Service {
	t.Helper()

	svc := lbService(name, mutate...)
	svc.Namespace = c.namespace
	svc.UID = ""
	svc.ResourceVersion = ""
	svc.Spec.Ports[0].NodePort = 0
	svc.Spec.HealthCheckNodePort = 0
	require.NoError(t, c.client.Create(t.Context(), svc))

	return svc
}

func (c *cluster) service(t *testing.T, name string) *corev1.Service {
	t.Helper()

	var svc corev1.Service

	require.NoError(t, c.client.Get(t.Context(), client.ObjectKey{Namespace: c.namespace, Name: name}, &svc))

	return &svc
}

func (c *cluster) updateService(t *testing.T, name string, change func(*corev1.Service)) {
	t.Helper()

	require.Eventually(t, func() bool {
		svc := c.service(t, name)
		change(svc)

		return c.client.Update(t.Context(), svc) == nil
	}, timeout, tick)
}

// balancerOf returns the balancer labelled with the service's UID.
func (c *cluster) balancerOf(t *testing.T, name string) (schema.LoadBalancer, bool) {
	t.Helper()

	uid := string(c.service(t, name).UID)

	for _, lb := range c.fake.Balancers() {
		if lb.Labels[hetzner.OwnerLabel] == uid {
			return lb, true
		}
	}

	return schema.LoadBalancer{}, false
}

func targetIPs(lb schema.LoadBalancer) []string {
	var ips []string

	for _, target := range lb.Targets {
		if target.IP != nil {
			ips = append(ips, target.IP.IP)
		}
	}

	slices.Sort(ips)

	return ips
}

// converged waits until the service has the finalizer, a status, and a
// balancer targeting want.
func (c *cluster) converged(t *testing.T, name string, want ...string) schema.LoadBalancer {
	t.Helper()

	slices.Sort(want)

	var lb schema.LoadBalancer

	require.Eventually(t, func() bool {
		var found bool

		lb, found = c.balancerOf(t, name)
		svc := c.service(t, name)

		return found && slices.Equal(targetIPs(lb), want) &&
			slices.Contains(svc.Finalizers, controller.Finalizer) &&
			len(svc.Status.LoadBalancer.Ingress) > 0 && svc.Status.LoadBalancer.Ingress[0].IP == lb.PublicNet.IPv4.IP
	}, timeout, tick, "%s did not converge on %v", name, want)

	return lb
}

// quiet asserts the fake gets no request while change takes effect.
func (c *cluster) quiet(t *testing.T, change func()) {
	t.Helper()

	c.fake.ResetJournal()
	change()
	time.Sleep(settle)
	assert.Empty(t, c.fake.Journal(), "requests reached Hetzner")
}

func TestE2EServiceGetsABalancerTheFinalizerAndAStatus(t *testing.T) {
	c := newCluster(t)
	c.addNode(t, "e2e-basic-a", "203.0.113.1")
	c.addNode(t, "e2e-basic-b", "203.0.113.2")
	c.addService(t, "web")
	lb := c.converged(t, "web", "203.0.113.1", "203.0.113.2")
	assert.True(t, lb.PublicNet.Enabled, "a service without annotations got a balancer without a public interface")
}

// tcpPorts gives a service a TCP port for each of ports, and a UDP one
// before the last.
func tcpPorts(ports ...int32) func(*corev1.Service) {
	return func(svc *corev1.Service) {
		svc.Spec.Ports = nil
		for _, port := range ports {
			svc.Spec.Ports = append(svc.Spec.Ports, corev1.ServicePort{Name: fmt.Sprintf("p%d", port), Port: port, Protocol: corev1.ProtocolTCP})
		}

		svc.Spec.Ports = slices.Insert(svc.Spec.Ports, len(ports)-1, corev1.ServicePort{Name: "dns", Port: 53, Protocol: corev1.ProtocolUDP})
	}
}

func listenPorts(lb schema.LoadBalancer) []int {
	ports := make([]int, 0, len(lb.Services))
	for i := range lb.Services {
		ports = append(ports, lb.Services[i].ListenPort)
	}

	slices.Sort(ports)

	return ports
}

func TestE2EServiceWithMorePortsThanItsTypeHoldsGetsABalancerWithTheFirstOnes(t *testing.T) {
	c := newCluster(t)
	c.addNode(t, "e2e-limit-a", "203.0.113.1")
	c.addService(t, "web", tcpPorts(8001, 8002, 8003, 8004, 8005, 8006))

	lb := c.converged(t, "web", "203.0.113.1")
	assert.Equal(t, []int{8001, 8002, 8003, 8004, 8005}, listenPorts(lb))

	ports := c.service(t, "web").Status.LoadBalancer.Ingress[0].Ports
	require.Len(t, ports, 7)

	for _, port := range ports[:5] {
		assert.Nil(t, port.Error, "port %d has a place", port.Port)
	}

	assert.Equal(t, corev1.PortStatus{Port: 8006, Protocol: corev1.ProtocolTCP, Error: new(annotations.PortErrorTypeLimit)}, ports[6])
	c.warned(t, "web", controller.ReasonPortsNotExposed, "type lb11 holds 5")

	var events corev1.EventList
	require.NoError(t, c.client.List(t.Context(), &events, client.InNamespace(c.namespace)))

	warnings := slices.DeleteFunc(events.Items, func(e corev1.Event) bool { return e.Type != corev1.EventTypeWarning })
	require.Len(t, warnings, 1)
	assert.EqualValues(t, 1, warnings[0].Count)
}

func TestE2ERefusedTypeChangeKeepsTheLimitErrorOfAPort(t *testing.T) {
	c := newCluster(t)
	c.addNode(t, "e2e-refused-a", "203.0.113.1")
	c.addService(t, "web", tcpPorts(8001, 8002, 8003, 8004, 8005, 8006))
	c.converged(t, "web", "203.0.113.1")

	c.fake.Fail(fakehcloud.Fault{
		Match: fakehcloud.Call(http.MethodPost, "/actions/change_type"), Status: http.StatusForbidden, Code: "forbidden",
	})
	c.updateService(t, "web", func(svc *corev1.Service) { svc.Annotations = map[string]string{annotations.BalancerType: "lb21"} })
	c.warned(t, "web", controller.ReasonSyncFailed, "change the type")

	lb, found := c.balancerOf(t, "web")
	require.True(t, found)
	assert.NotContains(t, listenPorts(lb), 8006)
	assert.Equal(t, new(annotations.PortErrorTypeLimit), c.service(t, "web").Status.LoadBalancer.Ingress[0].Ports[6].Error)
}

func TestE2EPortsThatCannotBeExposedTakeNoPlaceInTheServiceLimit(t *testing.T) {
	c := newCluster(t)
	c.addNode(t, "e2e-unexposed-a", "203.0.113.1")
	c.addService(t, "web", tcpPorts(8001, 8002, 8003, 8004, 8005))

	lb := c.converged(t, "web", "203.0.113.1")
	assert.Equal(t, []int{8001, 8002, 8003, 8004, 8005}, listenPorts(lb))

	for _, port := range c.service(t, "web").Status.LoadBalancer.Ingress[0].Ports {
		assert.Equal(t, port.Protocol == corev1.ProtocolUDP, port.Error != nil, "port %d/%s", port.Port, port.Protocol)
	}
}

func TestE2EServiceOfAnotherClassMakesNoRequest(t *testing.T) {
	c := newCluster(t)
	c.addNode(t, "e2e-foreign-a", "203.0.113.1")
	c.quiet(t, func() { c.addService(t, "web", withClass("example.com/other")) })
	assert.Empty(t, c.service(t, "web").Finalizers)

	// The same controller serves a service of its own class, so the quiet
	// above was not a controller that never ran.
	c.addService(t, "live")
	c.converged(t, "live", "203.0.113.1")
}

func TestE2EServiceWithAProxyLabelMakesNoRequest(t *testing.T) {
	c := newCluster(t)
	c.addNode(t, "e2e-proxy-a", "203.0.113.1")
	c.quiet(t, func() { c.addService(t, "web", withProxyLabel("edge-proxy")) })
	assert.Empty(t, c.service(t, "web").Finalizers)

	c.addService(t, "live")
	c.converged(t, "live", "203.0.113.1")
}

func TestE2ELabelChangeAloneReleasesTheServiceAndServesItAgain(t *testing.T) {
	c := newCluster(t)
	c.addNode(t, "e2e-relabel-a", "203.0.113.1")
	c.addService(t, "web")
	c.converged(t, "web", "203.0.113.1")
	generation := c.service(t, "web").Generation

	c.updateService(t, "web", withProxyLabel("edge-proxy"))
	require.Eventually(t, func() bool {
		return len(c.fake.Balancers()) == 0 && !slices.Contains(c.service(t, "web").Finalizers, controller.Finalizer)
	}, timeout, tick)

	released := c.service(t, "web")
	assert.Empty(t, released.Status.LoadBalancer.Ingress)
	assert.Equal(t, generation, released.Generation, "more than the label changed")

	c.updateService(t, "web", func(svc *corev1.Service) { svc.Labels = nil })
	c.converged(t, "web", "203.0.113.1")
}

func TestE2EManagedDomainsOnAnHTTPServiceAreRefusedWithoutACertificateRequest(t *testing.T) {
	c := newCluster(t)
	c.addNode(t, "e2e-managed-http-a", "203.0.113.1")
	c.addService(t, "web", withAnnotations(
		annotations.ListenerProtocol, "http",
		annotations.HTTPManagedCertificateDomains, "shop.example.com",
	))

	require.Eventually(t, func() bool {
		var list corev1.EventList
		require.NoError(t, c.client.List(t.Context(), &list, client.InNamespace(c.namespace)))

		for _, e := range list.Items {
			if e.Reason == controller.ReasonSyncFailed && e.InvolvedObject.Name == "web" {
				return strings.Contains(e.Message, annotations.HTTPManagedCertificateDomains)
			}
		}

		return false
	}, timeout, tick)

	for _, request := range c.fake.Journal() {
		assert.False(t, strings.HasPrefix(request.Path, "/certificates"), "%s %s", request.Method, request.Path)
	}

	assert.Empty(t, c.fake.Mutations())
}

func TestE2EReconcileWithNothingChangedMakesNoRequest(t *testing.T) {
	c := newCluster(t)
	c.addNode(t, "e2e-memo-a", "203.0.113.1")
	c.addService(t, "web")
	c.converged(t, "web", "203.0.113.1")

	c.quiet(t, func() {
		c.updateService(t, "web", func(svc *corev1.Service) {
			svc.Annotations = map[string]string{"example.com/touched": "yes"}
		})
	})
}

func TestE2ENodeHeartbeatReadinessAndCordoningMakeNoRequest(t *testing.T) {
	c := newCluster(t)
	c.addNode(t, "e2e-heartbeat-a", "203.0.113.1")
	c.addService(t, "web")
	c.converged(t, "web", "203.0.113.1")

	c.quiet(t, func() {
		c.updateNode(t, "e2e-heartbeat-a", func(n *corev1.Node) {
			n.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionFalse, LastHeartbeatTime: metav1.Now()}}
		}, true)
		c.updateNode(t, "e2e-heartbeat-a", func(n *corev1.Node) { n.Spec.Unschedulable = true }, false)
	})
}

func TestE2EEndpointSliceChurnOnTheSameNodesMakesNoRequest(t *testing.T) {
	c := newCluster(t)
	c.addNode(t, "e2e-churn-a", "203.0.113.1")
	c.addNode(t, "e2e-churn-b", "203.0.113.2")
	c.addService(t, "web", local)

	endpoints := slice("web", "web-1", true, "e2e-churn-a")
	endpoints.Namespace = c.namespace
	require.NoError(t, c.client.Create(t.Context(), endpoints))
	c.converged(t, "web", "203.0.113.1")

	c.quiet(t, func() {
		endpoints.Endpoints = append(endpoints.Endpoints, discoveryv1.Endpoint{
			Addresses: []string{"10.244.0.9"}, NodeName: new("e2e-churn-a"),
			Conditions: discoveryv1.EndpointConditions{Ready: new(true)},
		})
		require.NoError(t, c.client.Update(t.Context(), endpoints))
	})
}

func TestE2EClosedRateLimitGateLetsNoRequestThrough(t *testing.T) {
	c := newCluster(t)
	c.addNode(t, "e2e-gate-a", "203.0.113.1")
	c.addService(t, "web")
	c.converged(t, "web", "203.0.113.1")

	c.fake.ResetJournal()
	c.fake.Fail(fakehcloud.Fault{Status: http.StatusTooManyRequests, Code: "rate_limit_exceeded"})
	c.updateService(t, "web", func(svc *corev1.Service) {
		svc.Annotations = map[string]string{"robotlb/lb-algorithm": "round-robin"}
	})
	require.Eventually(t, func() bool { return len(c.fake.Journal()) > 0 }, timeout, tick)

	closedAt := len(c.fake.Journal())

	c.updateService(t, "web", func(svc *corev1.Service) {
		svc.Annotations = map[string]string{"robotlb/lb-algorithm": "least-connections"}
	})
	time.Sleep(settle)
	assert.Len(t, c.fake.Journal(), closedAt, "requests went out while the gate was closed")
}

func TestE2EForeignAndUnrecognisedBalancersStayUntouched(t *testing.T) {
	c := newCluster(t)
	c.addNode(t, "e2e-untouched-a", "203.0.113.1")

	c.fake.AddBalancer(&schema.LoadBalancer{
		Name: "web." + c.namespace, Labels: map[string]string{hetzner.OwnerLabel: "uid-of-another-service"},
		Targets: []schema.LoadBalancerTarget{fakehcloud.IPTarget("203.0.113.1")},
	})
	c.fake.AddBalancer(&schema.LoadBalancer{
		Name:    "api." + c.namespace,
		Targets: []schema.LoadBalancerTarget{fakehcloud.IPTarget("198.51.100.99")},
	})
	before := c.fake.Balancers()

	c.addService(t, "web")
	c.addService(t, "api")

	require.Eventually(t, func() bool {
		var list corev1.EventList
		require.NoError(t, c.client.List(t.Context(), &list, client.InNamespace(c.namespace)))

		failed := map[string]bool{}
		for _, e := range list.Items {
			if e.Reason == controller.ReasonSyncFailed {
				failed[e.InvolvedObject.Name] = true
			}
		}

		return failed["web"] && failed["api"]
	}, timeout, tick)

	assert.Equal(t, before, c.fake.Balancers())
	assert.Empty(t, c.fake.Mutations())
}

func TestE2EOtherFinalizerSurvivesAddingAndRemovingOurs(t *testing.T) {
	c := newCluster(t)
	c.addNode(t, "e2e-finalizers-a", "203.0.113.1")
	c.addService(t, "web", withFinalizers(otherFin))
	c.converged(t, "web", "203.0.113.1")
	assert.Equal(t, []string{otherFin, controller.Finalizer}, c.service(t, "web").Finalizers)

	require.NoError(t, c.client.Delete(t.Context(), c.service(t, "web")))
	require.Eventually(t, func() bool {
		return slices.Equal(c.service(t, "web").Finalizers, []string{otherFin})
	}, timeout, tick)

	c.updateService(t, "web", func(svc *corev1.Service) { svc.Finalizers = nil })
}

func TestE2ECordonedNodeStaysATargetWhileAutoscalerTaintedNodeLeaves(t *testing.T) {
	c := newCluster(t)
	c.addNode(t, "e2e-taint-a", "203.0.113.1")
	c.addNode(t, "e2e-taint-b", "203.0.113.2")
	c.addService(t, "web")
	c.converged(t, "web", "203.0.113.1", "203.0.113.2")

	c.updateNode(t, "e2e-taint-a", func(n *corev1.Node) { n.Spec.Unschedulable = true }, false)
	c.updateNode(t, "e2e-taint-b", func(n *corev1.Node) {
		n.Spec.Taints = []corev1.Taint{{Key: "ToBeDeletedByClusterAutoscaler", Effect: corev1.TaintEffectNoSchedule}}
	}, false)
	c.converged(t, "web", "203.0.113.1")
}

func TestE2EServiceThatStopsBeingALoadBalancerIsReleased(t *testing.T) {
	c := newCluster(t)
	c.addNode(t, "e2e-release-a", "203.0.113.1")
	c.addService(t, "web")
	c.converged(t, "web", "203.0.113.1")

	c.updateService(t, "web", func(svc *corev1.Service) {
		svc.Spec.Type = corev1.ServiceTypeClusterIP
		svc.Spec.LoadBalancerClass = nil
		svc.Spec.ExternalTrafficPolicy = ""
		for i := range svc.Spec.Ports {
			svc.Spec.Ports[i].NodePort = 0
		}
	})

	require.Eventually(t, func() bool {
		return len(c.fake.Balancers()) == 0 && !slices.Contains(c.service(t, "web").Finalizers, controller.Finalizer)
	}, timeout, tick)

	// The API server emptied the status with the type change and refuses
	// ingress entries on a ClusterIP service, so the release left none.
	assert.Empty(t, c.service(t, "web").Status.LoadBalancer.Ingress)
}

func TestE2EDeletingTheServiceRemovesTheBalancerThenTheFinalizer(t *testing.T) {
	c := newCluster(t)
	c.addNode(t, "e2e-delete-a", "203.0.113.1")
	c.addService(t, "web")
	c.converged(t, "web", "203.0.113.1")

	require.NoError(t, c.client.Delete(t.Context(), c.service(t, "web")))
	require.Eventually(t, func() bool {
		err := c.client.Get(t.Context(), client.ObjectKey{Namespace: c.namespace, Name: "web"}, &corev1.Service{})

		return apierrors.IsNotFound(err)
	}, timeout, tick)
	assert.Empty(t, c.fake.Balancers(), "the finalizer went before the balancer")
}

func TestE2EUnlabelledBalancerOnTheServiceNodesIsAdoptedWithItsID(t *testing.T) {
	c := newCluster(t)
	c.addNode(t, "e2e-adopt-a", "203.0.113.1")

	id := c.fake.AddBalancer(&schema.LoadBalancer{
		Name:    "web." + c.namespace,
		Targets: []schema.LoadBalancerTarget{fakehcloud.IPTarget("203.0.113.1")},
	})

	c.addService(t, "web")
	assert.Equal(t, id, c.converged(t, "web", "203.0.113.1").ID)
	assert.Len(t, c.fake.Balancers(), 1)
}

func TestE2EOnlyTheLeaderReconciles(t *testing.T) {
	args := []string{"--leader-elect", "--leader-election-namespace=default", "--leader-election-id=e2e-leader"}
	c := newCluster(t, args...)
	replicas := []*fakehcloud.Server{c.fake, startController(t, c.namespace, args...)}

	c.addNode(t, "e2e-leader-a", "203.0.113.1")
	c.addService(t, "web")

	// Either replica may win the lease: the leader is the one whose Hetzner
	// Cloud gets a request.
	leader := -1

	require.Eventually(t, func() bool {
		leader = slices.IndexFunc(replicas, func(fake *fakehcloud.Server) bool { return len(fake.Journal()) > 0 })

		return leader >= 0
	}, timeout, tick, "no replica reconciled")

	c.fake = replicas[leader]
	c.converged(t, "web", "203.0.113.1")
	time.Sleep(settle)
	assert.Empty(t, replicas[1-leader].Journal(), "the replica that is not the leader called Hetzner")
}

// warned waits until the API holds an event about the service name with
// reason and a message that contains note.
func (c *cluster) warned(t *testing.T, name, reason, note string) {
	t.Helper()

	require.EventuallyWithT(t, func(collect *assert.CollectT) {
		var events corev1.EventList

		require.NoError(collect, c.client.List(t.Context(), &events, client.InNamespace(c.namespace)))
		assert.True(collect, slices.ContainsFunc(events.Items, func(e corev1.Event) bool {
			return e.InvolvedObject.Name == name && e.Reason == reason && strings.Contains(e.Message, note)
		}), "no %s event with %q among %d events", reason, note, len(events.Items))
	}, timeout, tick)
}

func TestE2EPendingCertificateIsAnnouncedOnceInTheAPI(t *testing.T) {
	// A resync interval of a second retries the pending certificate every
	// second, so the window below spans several reconciles.
	c := newCluster(t, "--resync-interval=1")
	c.addNode(t, "e2e-pending-a", "203.0.113.1")
	c.addService(t, "web", withAnnotations(annotations.ListenerProtocol, "https", annotations.HTTPManagedCertificateDomains, "shop.example.com"))

	// The conditions run in goroutines of their own, possibly after the
	// test has ended, so a failed list only skips the tick.
	of := func(reason string) ([]corev1.Event, bool) {
		var events corev1.EventList

		err := c.client.List(t.Context(), &events, client.InNamespace(c.namespace))
		if err != nil {
			return nil, false
		}

		return slices.DeleteFunc(events.Items, func(e corev1.Event) bool {
			return e.InvolvedObject.Name != "web" || e.Reason != reason
		}), true
	}
	announced := func() ([]corev1.Event, bool) { return of(controller.ReasonCertificatePending) }

	// Read from the test goroutine: a failed read fails the test instead of
	// skipping a tick.
	once := func() {
		t.Helper()

		events, listed := announced()
		require.True(t, listed, "the events could not be listed")
		require.Len(t, events, 1)
		assert.Equal(t, int32(1), events[0].Count)
	}

	// Every reconcile lists the managed certificates once.
	reconciles := func() int {
		listed := 0

		for _, request := range c.fake.Journal() {
			if request.Method == http.MethodGet && request.Path == "/certificates" {
				listed++
			}
		}

		return listed
	}

	require.Eventually(t, func() bool {
		events, listed := announced()

		return listed && len(events) == 1
	}, timeout, tick)
	once()

	before := reconciles()

	assert.Never(t, func() bool {
		events, listed := announced()

		return listed && (len(events) != 1 || events[0].Count != 1)
	}, 5*time.Second, tick, "the pending certificate was announced again")
	once()
	assert.GreaterOrEqual(t, reconciles()-before, 2, "the window spanned fewer than two reconciles")

	// A reconcile that failed after listing the certificates never decided
	// on the announcement.
	failed, listed := of(controller.ReasonSyncFailed)
	require.True(t, listed, "the events could not be listed")
	assert.Empty(t, failed, "a reconcile failed, so the window may hold fewer reconciles that decided")
}

func TestE2EChangedNoteOfALastingWarningReachesTheAPI(t *testing.T) {
	c := newCluster(t)

	for _, refused := range []string{"203.0.113.2", "203.0.113.3"} {
		c.fake.Fail(fakehcloud.Fault{
			Match: func(r fakehcloud.Request) bool {
				return strings.HasSuffix(r.Path, "/actions/add_target") && strings.Contains(r.Body, `"`+refused+`"`)
			},
			Status: http.StatusForbidden,
			Code:   "ip_not_owned",
		})
	}

	c.addNode(t, "e2e-note-a", "203.0.113.1")
	c.addNode(t, "e2e-note-b", "203.0.113.2")
	c.addService(t, "web")
	c.warned(t, "web", controller.ReasonTargetsMissing, "refused: 1;")

	// A node joins: the service itself is untouched, and the count changes.
	c.addNode(t, "e2e-note-c", "203.0.113.3")
	c.warned(t, "web", controller.ReasonTargetsMissing, "refused: 2;")
}

func TestE2EServiceWithoutAPublicInterfaceGetsTheBalancersPrivateAddressInItsStatus(t *testing.T) {
	c := newCluster(t)
	c.fake.AddNetwork("vswitch")
	c.addNode(t, "e2e-private-a", "203.0.113.1")
	c.updateNode(t, "e2e-private-a", func(n *corev1.Node) {
		n.Status.Addresses = append(n.Status.Addresses, corev1.NodeAddress{Type: corev1.NodeInternalIP, Address: "10.0.0.21"})
	}, true)
	c.addService(t, "web", withAnnotations(annotations.PublicInterface, "false", annotations.Network, "vswitch"))

	var lb schema.LoadBalancer

	require.Eventually(t, func() bool {
		var found bool

		lb, found = c.balancerOf(t, "web")
		ingress := c.service(t, "web").Status.LoadBalancer.Ingress

		return found && len(lb.PrivateNet) == 1 && len(ingress) == 1 && ingress[0].IP == lb.PrivateNet[0].IP &&
			slices.Equal(targetIPs(lb), []string{"10.0.0.21"})
	}, timeout, tick, "the balancer never targeted the node's internal address with the private address in the status")

	assert.False(t, lb.PublicNet.Enabled)
}

func TestE2EMetricsEndpointServesHetznerRequestAndReconcileMetrics(t *testing.T) {
	address := freeAddress(t)
	c := newCluster(t, "--metrics-bind-address="+address)
	c.addNode(t, "e2e-metrics-a", "203.0.113.1")
	c.addService(t, "web")
	c.converged(t, "web", "203.0.113.1")

	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+address+"/metrics", http.NoBody)
	require.NoError(t, err)

	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)

	defer response.Body.Close()

	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	assert.Contains(t, string(body), "hcloud_api_requests_total")
	assert.Contains(t, string(body), `controller_runtime_reconcile_total{controller="service"`)
}

// scrape returns the value of the gauge name at the metrics endpoint of
// address, and whether the endpoint served it.
func scrape(ctx context.Context, address, name string) (float64, bool) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+address+"/metrics", http.NoBody)
	if err != nil {
		return 0, false
	}

	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return 0, false
	}

	defer response.Body.Close()

	body, err := io.ReadAll(response.Body)
	if err != nil {
		return 0, false
	}

	for line := range strings.Lines(string(body)) {
		if value, found := strings.CutPrefix(strings.TrimSpace(line), name+" "); found {
			parsed, err := strconv.ParseFloat(value, 64)

			return parsed, err == nil
		}
	}

	return 0, false
}

// gaugeAt waits until address serves the gauge name and returns its value;
// the endpoint starts with the manager, a moment after newCluster returns.
func gaugeAt(t *testing.T, address, name string) float64 {
	t.Helper()

	var value float64

	require.Eventually(t, func() bool {
		var served bool

		value, served = scrape(t.Context(), address, name)

		return served
	}, timeout, tick, "%s is not served", name)

	return value
}

func TestE2EMetricsEndpointServesTheServiceGauges(t *testing.T) {
	address := freeAddress(t)
	c := newCluster(t, "--metrics-bind-address="+address)
	require.NoError(t, c.fake.AddType("lb-one", 1))
	c.addNode(t, "e2e-gauges-a", "203.0.113.1")
	c.addNode(t, "e2e-gauges-b", "203.0.113.2")

	// The registry is the process's, shared with every cluster of the
	// suite, so the gauges are read as changes.
	managed, dropped := gaugeAt(t, address, "robotlb_balancers_managed"), gaugeAt(t, address, "robotlb_targets_dropped")
	counted := func(wantManaged, wantDropped float64) bool {
		gotManaged, servedManaged := scrape(t.Context(), address, "robotlb_balancers_managed")
		gotDropped, servedDropped := scrape(t.Context(), address, "robotlb_targets_dropped")

		return servedManaged && servedDropped && gotManaged == wantManaged && gotDropped == wantDropped
	}

	c.addService(t, "web", withAnnotations(annotations.BalancerType, "lb-one"))
	require.Eventually(t, func() bool { return counted(managed+1, dropped+1) }, timeout, tick)

	for _, name := range []string{"robotlb_services_targets_missing", "robotlb_certificates_pending", "robotlb_certificates_failed"} {
		gaugeAt(t, address, name)
	}

	require.NoError(t, c.client.Delete(t.Context(), c.service(t, "web")))
	require.Eventually(t, func() bool { return counted(managed, dropped) }, timeout, tick)
}
