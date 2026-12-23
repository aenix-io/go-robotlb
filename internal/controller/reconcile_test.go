package controller_test

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/cockroachdb/errors"
	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/aenix-io/go-robotlb/internal/annotations"
	"github.com/aenix-io/go-robotlb/internal/controller"
	"github.com/aenix-io/go-robotlb/internal/hetzner"
	"github.com/aenix-io/go-robotlb/internal/ratelimit"
)

var balancer = hetzner.Balancer{ID: 7, Name: "web.shop", IPv4: "198.51.100.7", IPv6: "2001:db8::7", PrivateIP: "10.0.0.2"}

func reconciledHarness(t *testing.T, objects []client.Object, opts ...harnessOption) *harness {
	t.Helper()

	h := newHarness(t, objects, opts...)
	h.balancers.result = hetzner.Result{Balancer: balancer}

	return h
}

func requireSpec(t *testing.T, h *harness, name string) hetzner.Spec {
	t.Helper()

	_, err := h.run(t, name)
	require.NoError(t, err)

	return h.balancers.LastSpec(t)
}

func TestClusterPolicyTargetsEveryAdmittedNode(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))))
	assert.Equal(t, []string{"203.0.113.10", "203.0.113.11", "203.0.113.12"}, requireSpec(t, h, "web").Targets)
}

func TestCordonedAndNotReadyNodesStayTargets(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objs(
		node("node-a", "203.0.113.10", "10.0.0.10"),
		node("node-b", "203.0.113.11", "10.0.0.11", func(n *corev1.Node) { n.Spec.Unschedulable = true }),
		node("node-c", "203.0.113.12", "10.0.0.12", func(n *corev1.Node) {
			n.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionFalse}}
		}),
		lbService("web"),
	))
	assert.Equal(t, []string{"203.0.113.10", "203.0.113.11", "203.0.113.12"}, requireSpec(t, h, "web").Targets)
}

func TestExcludedDeletingAndAutoscalerTaintedNodesAreNotTargets(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objs(
		node("node-a", "203.0.113.10", "10.0.0.10"),
		node("node-b", "203.0.113.11", "10.0.0.11", func(n *corev1.Node) {
			n.Labels["node.kubernetes.io/exclude-from-external-load-balancers"] = ""
		}),
		node("node-c", "203.0.113.12", "10.0.0.12", func(n *corev1.Node) {
			n.Spec.Taints = []corev1.Taint{{Key: "ToBeDeletedByClusterAutoscaler", Effect: corev1.TaintEffectNoSchedule}}
		}),
		node("node-d", "203.0.113.13", "10.0.0.13", func(n *corev1.Node) {
			n.DeletionTimestamp = &metav1.Time{Time: time.Date(2026, 12, 1, 11, 0, 0, 0, time.UTC)}
			n.Finalizers = []string{otherFin}
		}),
		lbService("web"),
	))
	assert.Equal(t, []string{"203.0.113.10"}, requireSpec(t, h, "web").Targets)
}

func TestLocalPolicyTargetsOnlyTheNodesOfTheServicesReadyEndpoints(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(
		lbService("web", local),
		slice("web", "web-ready", true, "node-a"),
		slice("web", "web-not-ready", false, "node-b"),
		slice("api", "api-ready", true, "node-c"),
	)))
	assert.Equal(t, []string{"203.0.113.10"}, requireSpec(t, h, "web").Targets)
}

func TestNodeSelectorFiltersTargets(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objs(
		node("node-a", "203.0.113.10", "10.0.0.10"),
		node("node-b", "203.0.113.11", "10.0.0.11", func(n *corev1.Node) { n.Labels["role"] = "edge" }),
		lbService("web", withAnnotations(annotations.NodeSelector, "role=edge")),
	))
	assert.Equal(t, []string{"203.0.113.11"}, requireSpec(t, h, "web").Targets)
}

func TestPrivateNetworkTargetsInternalIPv4AddressesOnly(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objs(
		node("node-a", "203.0.113.10", "10.0.0.10", func(n *corev1.Node) {
			n.Status.Addresses = append(n.Status.Addresses, corev1.NodeAddress{Type: corev1.NodeInternalIP, Address: "fd00::10"})
		}),
		lbService("web", withAnnotations(annotations.Network, "vswitch")),
	))
	spec := requireSpec(t, h, "web")
	assert.Equal(t, "vswitch", spec.Network)
	assert.Equal(t, []string{"10.0.0.10"}, spec.Targets)
}

func TestPublicBalancerTargetsExternalAddressesOfBothFamilies(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objs(
		node("node-a", "203.0.113.10", "10.0.0.10", func(n *corev1.Node) {
			n.Status.Addresses = append(n.Status.Addresses, corev1.NodeAddress{Type: corev1.NodeExternalIP, Address: "2001:db8::10"})
		}),
		lbService("web"),
	))
	assert.Equal(t, []string{"203.0.113.10", "2001:db8::10"}, requireSpec(t, h, "web").Targets)
}

// The Hetzner layer plans the targets: it knows the limit of the type and
// the places the balancer's other targets take. Planning here as well would
// cut the same list twice.
func TestTargetsReachTheBalancerUnplannedPastTheLimitOfTheType(t *testing.T) {
	t.Parallel()

	nodes := make([]client.Object, 0, 31)
	want := make([]string, 0, 31)

	for i := range 30 {
		ip := fmt.Sprintf("203.0.113.%d", 100-i)
		nodes = append(nodes, node(fmt.Sprintf("node-%02d", i), ip, fmt.Sprintf("10.0.0.%d", i)))
		want = append(want, ip)
	}

	nodes = append(nodes, node("node-30", "203.0.113.100", "10.0.0.30"))
	want = append(want, "203.0.113.100")

	h := reconciledHarness(t, append(nodes, lbService("web")))
	assert.Equal(t, want, requireSpec(t, h, "web").Targets, "the controller cut, sorted or deduplicated the targets")
}

func TestBalancerIsNamedServiceDotNamespaceAfterTheClusterName(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))), withArgs("--cluster-name=prod"))
	spec := requireSpec(t, h, "web")
	assert.Equal(t, "uid-web", spec.ServiceUID)
	assert.Equal(t, "prod.web.shop", spec.Name)
	assert.Equal(t, "web", spec.LegacyName)
}

func TestBalancerNameFromTheAnnotationIsUsedAsIsWithoutALegacyName(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web", withAnnotations(annotations.Balancer, "edge-lb")))),
		withArgs("--cluster-name=prod"))
	spec := requireSpec(t, h, "web")
	assert.Equal(t, "edge-lb", spec.Name)
	assert.Empty(t, spec.LegacyName)
}

func TestListenersReachTheBalancerAsParsed(t *testing.T) {
	t.Parallel()

	svc := lbService("web", func(svc *corev1.Service) {
		svc.Spec.Ports = append(svc.Spec.Ports, corev1.ServicePort{Name: "https", Port: 443, NodePort: 30443, Protocol: corev1.ProtocolTCP})
	}, withAnnotations(annotations.ProxyMode, "true", annotations.Retries, "2"))
	h := reconciledHarness(t, objects(threeNodes(), objs(svc)))

	settings, err := annotations.Parse(svc, h.reconcile.Config)
	require.NoError(t, err)
	assert.Equal(t, settings.Listeners, requireSpec(t, h, "web").Services)
}

func TestAlgorithmTypeLocationNetworkAndPrivateIPReachTheBalancer(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web", withAnnotations(
		annotations.Algorithm, "round-robin",
		annotations.BalancerType, "lb21",
		annotations.Location, "fsn1",
		annotations.Network, "vswitch",
		annotations.PrivateIP, "10.0.0.200",
	)))))
	spec := requireSpec(t, h, "web")
	assert.Equal(t, hetzner.AlgorithmRoundRobin, spec.Algorithm)
	assert.Equal(t, "lb21", spec.Type)
	assert.Equal(t, "fsn1", spec.Location)
	assert.Equal(t, "vswitch", spec.Network)
	assert.Equal(t, "10.0.0.200", spec.PrivateIP)
}

func TestEmptyNetworkAnnotationTurnsTheDefaultNetworkOff(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web", withAnnotations(annotations.Network, "")))),
		withArgs("--default-network=vswitch"))
	spec := requireSpec(t, h, "web")
	assert.Empty(t, spec.Network)
	assert.Equal(t, []string{"203.0.113.10", "203.0.113.11", "203.0.113.12"}, spec.Targets)
}

// requireFailed asserts the reconcile failed and raised one
// SyncLoadBalancerFailed event naming what.
func requireFailed(t *testing.T, h *harness, name string, what ...string) recorded {
	t.Helper()

	_, err := h.run(t, name)
	require.Error(t, err)

	e := requireEvents(t, h, controller.ReasonSyncFailed, 1)[0]
	assert.Equal(t, corev1.EventTypeWarning, e.Type)

	for _, text := range what {
		assert.Contains(t, e.Note, text)
	}

	return e
}

func TestInvalidAnnotationsRaiseAnEventNamingTheKeysAndCallNoHetzner(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web",
		withAnnotations(annotations.Retries, "many", annotations.Algorithm, "random")))))
	requireFailed(t, h, "web", annotations.Retries, annotations.Algorithm)
	assert.Empty(t, h.balancers.Calls())
}

func TestPrivateOnlyBalancerWithoutANetworkIsRejectedWithAnEvent(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web",
		withAnnotations(annotations.PublicInterface, "false")))))
	requireFailed(t, h, "web", annotations.PublicInterface)
	assert.Empty(t, h.balancers.Calls())
}

func TestPortsThatCannotBeExposedGetAnErrorInTheStatusAndOneEvent(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web", func(svc *corev1.Service) {
		svc.Spec.Ports = append(svc.Spec.Ports,
			corev1.ServicePort{Name: "dns", Port: 53, NodePort: 30053, Protocol: corev1.ProtocolUDP},
			corev1.ServicePort{Name: "admin", Port: 81, Protocol: corev1.ProtocolTCP},
		)
	}))))

	spec := requireSpec(t, h, "web")
	require.Len(t, spec.Services, 1)
	assert.Equal(t, 80, spec.Services[0].ListenPort)

	ingress := h.service(t, "web").Status.LoadBalancer.Ingress
	require.Len(t, ingress, 1)
	assert.Equal(t, []corev1.PortStatus{
		{Port: 80, Protocol: corev1.ProtocolTCP},
		{Port: 53, Protocol: corev1.ProtocolUDP, Error: new(annotations.PortErrorProtocolNotSupported)},
		{Port: 81, Protocol: corev1.ProtocolTCP, Error: new(annotations.PortErrorNodePortNotAllocated)},
	}, ingress[0].Ports)

	e := requireEvents(t, h, controller.ReasonPortsNotExposed, 1)[0]
	assert.Contains(t, e.Note, "53")
	assert.Contains(t, e.Note, "81")

	h.now = h.now.Add(300 * time.Second)
	_, err := h.run(t, "web")
	require.NoError(t, err)
	require.Equal(t, []string{"reconcile", "reconcile"}, h.balancers.Calls(), "the memo skipped the second reconcile")
	requireEvents(t, h, controller.ReasonPortsNotExposed, 1)
}

// manyPorts gives a service count TCP ports from 8001 on, after a UDP one.
func manyPorts(count int) func(*corev1.Service) {
	return func(svc *corev1.Service) {
		svc.Spec.Ports = []corev1.ServicePort{{Name: "dns", Port: 53, NodePort: 30053, Protocol: corev1.ProtocolUDP}}
		for i := range int32(count) {
			svc.Spec.Ports = append(svc.Spec.Ports,
				corev1.ServicePort{Name: fmt.Sprintf("p%d", i), Port: 8001 + i, NodePort: 31001 + i, Protocol: corev1.ProtocolTCP})
		}
	}
}

func TestPortsPastTheLimitOfTheTypeGetAnErrorInTheStatusAndOneEvent(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web", manyPorts(40), func(svc *corev1.Service) {
		svc.Spec.Ports[6].Protocol = ""
		svc.Spec.Ports = append(svc.Spec.Ports, corev1.ServicePort{Name: "udp", Port: 8006, NodePort: 32006, Protocol: corev1.ProtocolUDP})
	}))))
	h.balancers.result.MaxServices = 5

	for port := 8006; port <= 8040; port++ {
		h.balancers.result.ServicesDropped = append(h.balancers.result.ServicesDropped, port)
	}

	_, err := h.run(t, "web")
	require.NoError(t, err)

	ingress := h.service(t, "web").Status.LoadBalancer.Ingress
	require.Len(t, ingress, 1)
	require.Len(t, ingress[0].Ports, 42)
	assert.Equal(t, corev1.PortStatus{Port: 53, Protocol: corev1.ProtocolUDP, Error: new(annotations.PortErrorProtocolNotSupported)}, ingress[0].Ports[0])

	for _, port := range ingress[0].Ports[1:6] {
		assert.Nil(t, port.Error, "port %d has a place", port.Port)
	}

	for _, port := range ingress[0].Ports[6:41] {
		assert.Equal(t, new(annotations.PortErrorTypeLimit), port.Error, "port %d", port.Port)
	}

	assert.Equal(t, new(annotations.PortErrorProtocolNotSupported), ingress[0].Ports[41].Error, "the UDP port with the number of a port left out")

	e := requireEvents(t, h, controller.ReasonPortsNotExposed, 1)[0]
	assert.Equal(t, corev1.EventTypeWarning, e.Type)

	for _, text := range []string{"40 ports", "type lb11 holds 5", "fewer ports", "robotlb/balancer-type", "--default-lb-type", "port 8006/TCP"} {
		assert.Contains(t, e.Note, text)
	}

	h.now = h.now.Add(300 * time.Second)
	_, err = h.run(t, "web")
	require.NoError(t, err)
	require.Equal(t, []string{"reconcile", "reconcile"}, h.balancers.Calls(), "the memo skipped the second reconcile")
	requireEvents(t, h, controller.ReasonPortsNotExposed, 1)
	requireEvents(t, h, controller.ReasonSyncFailed, 0)
}

func TestFailedReconcileStillNamesThePortsPastTheLimitInTheStatus(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web", manyPorts(6), func(svc *corev1.Service) {
		svc.Spec.Ports = append(svc.Spec.Ports, corev1.ServicePort{Name: "udp", Port: 8006, NodePort: 32006, Protocol: corev1.ProtocolUDP})
	}))))
	h.balancers.result.MaxServices, h.balancers.result.ServicesDropped = 5, []int{8006}
	h.balancers.err = errors.New("failed to add a target")

	_, err := h.run(t, "web")
	require.Error(t, err)

	ingress := h.service(t, "web").Status.LoadBalancer.Ingress
	require.Len(t, ingress, 1)
	assert.Equal(t, new(annotations.PortErrorTypeLimit), ingress[0].Ports[6].Error)

	e := requireEvents(t, h, controller.ReasonPortsNotExposed, 1)[0]
	assert.Equal(t, 1, strings.Count(e.Note, "port 8006/TCP"), "%s", e.Note)
}

// A reconcile that fails before it knows the limit of the type leaves no
// port out, although the balancer still does not serve them all.
func TestFailedReconcileKeepsTheLimitErrorOfAPortUntilOneSucceeds(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web", manyPorts(6)))))
	h.balancers.result.MaxServices, h.balancers.result.ServicesDropped = 5, []int{8006}

	portError := func() *string {
		ingress := h.service(t, "web").Status.LoadBalancer.Ingress
		require.Len(t, ingress, 1)

		for _, port := range ingress[0].Ports[1:6] {
			assert.Nil(t, port.Error, "port %d has a place", port.Port)
		}

		return ingress[0].Ports[6].Error
	}

	_, err := h.run(t, "web")
	require.NoError(t, err)
	require.Equal(t, new(annotations.PortErrorTypeLimit), portError())

	h.now = h.now.Add(300 * time.Second)
	h.balancers.result.MaxServices, h.balancers.result.ServicesDropped = 0, nil
	h.balancers.err = errors.New("failed to look up the type")

	_, err = h.run(t, "web")
	require.Error(t, err)
	assert.Equal(t, new(annotations.PortErrorTypeLimit), portError())

	h.balancers.err = nil

	_, err = h.run(t, "web")
	require.NoError(t, err)
	assert.Nil(t, portError(), "the port has a place now")
}

// Only a port the type had no place for keeps its error; another error is
// read from the spec anew.
func TestFailedReconcileGivesNoLimitErrorToAPortThatHadAnother(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		before   string
		nodePort int32
		want     *string
	}{
		"a port that got its node port": {before: annotations.PortErrorNodePortNotAllocated, nodePort: 30081},
		"a port that lost its node port": {
			before: annotations.PortErrorTypeLimit, want: new(annotations.PortErrorNodePortNotAllocated),
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web", func(svc *corev1.Service) {
				svc.Spec.Ports = append(svc.Spec.Ports, corev1.ServicePort{Name: "admin", Port: 81, NodePort: tt.nodePort, Protocol: corev1.ProtocolTCP})
				svc.Status.LoadBalancer.Ingress = []corev1.LoadBalancerIngress{{IP: balancer.IPv4, Ports: []corev1.PortStatus{
					{Port: 80, Protocol: corev1.ProtocolTCP}, {Port: 81, Protocol: corev1.ProtocolTCP, Error: new(tt.before)},
				}}}
			}))))
			h.balancers.err = errors.New("failed to add a target")

			_, err := h.run(t, "web")
			require.Error(t, err)

			ingress := h.service(t, "web").Status.LoadBalancer.Ingress
			require.Len(t, ingress, 1)
			assert.Equal(t, tt.want, ingress[0].Ports[1].Error)
		})
	}
}

func TestServiceWithoutExposablePortsGetsNoBalancerAndKeepsItsStatus(t *testing.T) {
	t.Parallel()

	svc := lbService("web", withIngress("198.51.100.7"), func(svc *corev1.Service) {
		svc.Spec.Ports = []corev1.ServicePort{{Name: "dns", Port: 53, NodePort: 30053, Protocol: corev1.ProtocolUDP}}
	})
	h := reconciledHarness(t, objects(threeNodes(), objs(svc)))
	requireFailed(t, h, "web", "53")
	assert.Empty(t, h.balancers.Calls())
	assert.Equal(t, svc.Status, h.service(t, "web").Status)
	assert.NotContains(t, h.writes, "status")
}

func TestStatusCarriesTheBalancerIPv4WithItsIPModeAndPorts(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))))
	_, err := h.run(t, "web")
	require.NoError(t, err)
	assert.Equal(t, []corev1.LoadBalancerIngress{{
		IP: "198.51.100.7", IPMode: new(corev1.LoadBalancerIPModeVIP),
		Ports: []corev1.PortStatus{{Port: 80, Protocol: corev1.ProtocolTCP}},
	}}, h.service(t, "web").Status.LoadBalancer.Ingress)
}

func TestStatusCarriesTheIPv6AddressToo(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))), withArgs("--ipv6-ingress"))
	_, err := h.run(t, "web")
	require.NoError(t, err)

	ingress := h.service(t, "web").Status.LoadBalancer.Ingress
	require.Len(t, ingress, 2)
	assert.Equal(t, "198.51.100.7", ingress[0].IP)
	assert.Equal(t, "2001:db8::7", ingress[1].IP)
	assert.Equal(t, new(corev1.LoadBalancerIPModeVIP), ingress[1].IPMode)
}

func TestStatusIPModeIsProxyWithProxyProtocol(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web", withAnnotations(annotations.ProxyMode, "true")))))
	_, err := h.run(t, "web")
	require.NoError(t, err)
	ingress := h.service(t, "web").Status.LoadBalancer.Ingress
	require.NotEmpty(t, ingress)
	assert.Equal(t, new(corev1.LoadBalancerIPModeProxy), ingress[0].IPMode)
}

func TestStatusIPModeAnnotationOverridesProxyProtocol(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web",
		withAnnotations(annotations.ProxyMode, "true", annotations.IPMode, "VIP")))))
	_, err := h.run(t, "web")
	require.NoError(t, err)
	ingress := h.service(t, "web").Status.LoadBalancer.Ingress
	require.NotEmpty(t, ingress)
	assert.Equal(t, new(corev1.LoadBalancerIPModeVIP), ingress[0].IPMode)
}

func TestUnchangedStatusIsNotWrittenAgain(t *testing.T) {
	t.Parallel()

	svc := lbService("web", withFinalizers(controller.Finalizer), func(svc *corev1.Service) {
		svc.Status.LoadBalancer.Ingress = []corev1.LoadBalancerIngress{{
			IP: "198.51.100.7", IPMode: new(corev1.LoadBalancerIPModeVIP),
			Ports: []corev1.PortStatus{{Port: 80, Protocol: corev1.ProtocolTCP}},
		}}
	})
	h := reconciledHarness(t, objects(threeNodes(), objs(svc)))
	_, err := h.run(t, "web")
	require.NoError(t, err)
	assert.Equal(t, []string{"reconcile"}, h.balancers.Calls())
	assert.Empty(t, h.writes)
}

func TestStatusOfABalancerWithAPublicInterfaceHoldsNoUnknownFieldAndNoTargetOrPrivateAddress(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web", withAnnotations(annotations.Network, "vswitch")))),
		withArgs("--ipv6-ingress"))
	_, err := h.run(t, "web")
	require.NoError(t, err)

	encoded, err := json.Marshal(h.service(t, "web").Status)
	require.NoError(t, err)
	assert.JSONEq(t, `{"loadBalancer":{"ingress":[
		{"ip":"198.51.100.7","ipMode":"VIP","ports":[{"port":80,"protocol":"TCP"}]},
		{"ip":"2001:db8::7","ipMode":"VIP","ports":[{"port":80,"protocol":"TCP"}]}]}}`, string(encoded))
}

func TestBalancerHasAPublicInterfaceUnlessTheServiceTurnsItOff(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(
		lbService("web"),
		lbService("internal", withAnnotations(annotations.PublicInterface, "false", annotations.Network, "vswitch")),
	)))
	assert.True(t, requireSpec(t, h, "web").PublicInterface)
	assert.False(t, requireSpec(t, h, "internal").PublicInterface)
}

func TestStatusOfABalancerWithoutAPublicInterfaceCarriesItsPrivateAddressOnly(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web",
		withAnnotations(annotations.PublicInterface, "false", annotations.Network, "vswitch")))), withArgs("--ipv6-ingress"))
	h.balancers.result.Balancer = hetzner.Balancer{ID: 7, Name: "web.shop", PrivateIP: "10.0.0.2"}

	_, err := h.run(t, "web")
	require.NoError(t, err)
	assert.Equal(t, []corev1.LoadBalancerIngress{{
		IP: "10.0.0.2", IPMode: new(corev1.LoadBalancerIPModeVIP),
		Ports: []corev1.PortStatus{{Port: 80, Protocol: corev1.ProtocolTCP}},
	}}, h.service(t, "web").Status.LoadBalancer.Ingress)
}

// The balancer has no public interface yet, as while one is being turned
// on, and the address already in the status makes the controller write it.
func TestServiceThatAsksForAPublicInterfaceGetsNoPrivateAddressPublished(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web",
		withIngress("198.51.100.7"), withAnnotations(annotations.Network, "vswitch")))))
	h.balancers.result.Balancer = hetzner.Balancer{ID: 7, Name: "web.shop", PrivateIP: "10.0.0.2"}

	_, err := h.run(t, "web")
	require.NoError(t, err)
	require.Contains(t, h.writes, "status", "the reconcile wrote no status")

	for _, entry := range h.service(t, "web").Status.LoadBalancer.Ingress {
		assert.NotEqual(t, "10.0.0.2", entry.IP)
	}
}

func TestTargetsTheLimitLeftOutRaiseOneEventNamingTheirCountAndTheType(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web", withAnnotations(annotations.BalancerType, "lb21")))))
	h.balancers.result.TargetsDropped = 4

	_, err := h.run(t, "web")
	require.NoError(t, err)

	e := requireEvents(t, h, controller.ReasonTargetsDropped, 1)[0]
	assert.Equal(t, corev1.EventTypeWarning, e.Type)
	assert.Contains(t, e.Note, ": 4,")
	assert.Contains(t, e.Note, "lb21")
}

func TestNoTargetLeftOutRaisesNoEvent(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))))
	_, err := h.run(t, "web")
	require.NoError(t, err)
	requireEvents(t, h, controller.ReasonTargetsDropped, 0)
}

func TestUnchangedServiceWithinTheResyncMakesNoRequestAndNoWrite(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))))
	_, err := h.run(t, "web")
	require.NoError(t, err)

	h.writes = nil
	h.now = h.now.Add(100 * time.Second)

	result, err := h.run(t, "web")
	require.NoError(t, err)
	assert.Equal(t, []string{"reconcile"}, h.balancers.Calls(), "the second reconcile called Hetzner")
	assert.Empty(t, h.writes)
	assert.Equal(t, ctrl.Result{RequeueAfter: 200 * time.Second}, result)
}

func TestServiceIsReconciledAgainOnceTheResyncPassed(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))))
	_, err := h.run(t, "web")
	require.NoError(t, err)

	h.now = h.now.Add(300 * time.Second)

	_, err = h.run(t, "web")
	require.NoError(t, err)
	assert.Equal(t, []string{"reconcile", "reconcile"}, h.balancers.Calls())
}

func TestChangedServiceIsReconciledWithinTheResync(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))))
	_, err := h.run(t, "web")
	require.NoError(t, err)

	svc := h.service(t, "web")
	svc.Annotations = map[string]string{annotations.Algorithm: "round-robin"}
	require.NoError(t, h.client.Update(t.Context(), svc))

	_, err = h.run(t, "web")
	require.NoError(t, err)
	assert.Equal(t, []string{"reconcile", "reconcile"}, h.balancers.Calls())
}

func TestSuccessRequeuesAfterTheResync(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))))
	result, err := h.run(t, "web")
	require.NoError(t, err)
	assert.Equal(t, ctrl.Result{RequeueAfter: 300 * time.Second}, result)
}

// requeues runs reconciles of web, each when the previous one asked for,
// and returns the requeue each of them asked for.
func requeues(t *testing.T, h *harness, count int) []time.Duration {
	t.Helper()

	got := make([]time.Duration, 0, count)

	for range count {
		result, err := h.run(t, "web")
		require.NoError(t, err)
		got = append(got, result.RequeueAfter)
		h.now = h.now.Add(result.RequeueAfter)
	}

	return got
}

func TestMissingTargetsThatStayMissingBackOffToTheResync(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))))
	h.balancers.result.TargetsRefused = 1
	assert.Equal(t, []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 5 * time.Minute, 5 * time.Minute},
		requeues(t, h, 6))
	require.Len(t, h.balancers.Calls(), 6, "a reconcile was skipped")

	h.balancers.result.TargetsRefused = 0
	assert.Equal(t, []time.Duration{5 * time.Minute}, requeues(t, h, 1))

	h.balancers.result.TargetsRefused = 1
	assert.Equal(t, []time.Duration{30 * time.Second, time.Minute}, requeues(t, h, 2), "a reconcile without missing targets did not start the backoff over")
}

func TestReconcileThatReadsThePauseRaisesNoWarningAndResetsNoWait(t *testing.T) {
	t.Parallel()

	conditions := lastingConditions()

	// The two conditions that hold a wait of their own: M-C4 and M-L9.
	for _, name := range []string{"refused targets", "failed certificate"} {
		c := conditions[name]
		h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))))
		c.hold(t, h, true)
		require.Equal(t, []time.Duration{30 * time.Second, time.Minute}, requeues(t, h, 2), name)

		annotate := func(values map[string]string) {
			svc := h.service(t, "web")
			svc.Annotations = values
			require.NoError(t, h.client.Update(t.Context(), svc))
		}

		annotate(map[string]string{annotations.Paused: "true"})

		h.now = h.now.Add(time.Hour)
		_, err := h.run(t, "web")
		require.NoError(t, err, name)
		require.Len(t, h.balancers.Calls(), 2, "%s: the paused service was reconciled", name)
		assert.Equal(t, 1, countEvents(h, c.reason), "%s: the reconcile that read the pause raised a Warning", name)

		annotate(nil)
		assert.Equal(t, []time.Duration{2 * time.Minute}, requeues(t, h, 1), "%s: the reconcile that read the pause started the wait over", name)
	}
}

// The Warning is due when each step fails, and the wait has grown to two
// minutes: a step that raised it or started the wait over would show.
func TestReconcileThatIsNotSuccessfulRaisesNoWarningAndResetsNoWait(t *testing.T) {
	t.Parallel()

	conditions := lastingConditions()

	for _, name := range []string{"refused targets", "failed certificate"} {
		for _, step := range []string{"before its Hetzner calls", "at its Hetzner calls", "at its status write"} {
			c := conditions[name]

			var failList, failStatus bool

			h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))), withInterceptor(interceptor.Funcs{
				List: func(ctx context.Context, cl client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
					if failList {
						return errors.New("list refused")
					}

					return cl.List(ctx, list, opts...)
				},
				SubResourcePatch: func(ctx context.Context, cl client.Client, sub string, obj client.Object, p client.Patch, opts ...client.SubResourcePatchOption) error {
					if failStatus {
						return errors.New("status write refused")
					}

					return cl.SubResource(sub).Patch(ctx, obj, p, opts...)
				},
			}))
			c.hold(t, h, true)
			require.Equal(t, []time.Duration{30 * time.Second, time.Minute}, requeues(t, h, 2), "%s %s", name, step)

			want, disarm := map[string]func() (string, func()){
				"before its Hetzner calls": func() (string, func()) {
					failList = true

					return "list refused", func() { failList = false }
				},
				"at its Hetzner calls": func() (string, func()) {
					h.balancers.err = errors.New("failed to add a service: boom")

					return "boom", func() { h.balancers.err = nil }
				},
				"at its status write": func() (string, func()) {
					failStatus = true
					h.balancers.result.Balancer.IPv4 = "198.51.100.8"

					return "status write refused", func() { failStatus = false }
				},
			}[step]()

			h.now = h.now.Add(time.Hour)
			_, err := h.run(t, "web")
			require.ErrorContains(t, err, want, "%s %s", name, step)
			assert.Equal(t, 1, countEvents(h, c.reason), "%s: a reconcile that failed %s raised the Warning", name, step)

			disarm()
			assert.Equal(t, []time.Duration{2 * time.Minute}, requeues(t, h, 1), "%s: a reconcile that failed %s started the wait over", name, step)
		}
	}
}

func TestReconcileTheMemoSkipsStartsNoWaitOver(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))))
	h.balancers.result.TargetsRefused = 1
	require.Equal(t, []time.Duration{30 * time.Second}, requeues(t, h, 1))

	result, err := h.run(t, "web")
	require.NoError(t, err)
	require.Equal(t, time.Minute, result.RequeueAfter)

	// The record of that reconcile lasts its minute.
	_, err = h.run(t, "web")
	require.NoError(t, err)
	require.Len(t, h.balancers.Calls(), 2, "the memo did not skip the reconcile")

	h.now = h.now.Add(time.Minute)
	assert.Equal(t, []time.Duration{2 * time.Minute}, requeues(t, h, 1), "the reconcile the memo skipped started the wait over")
}

// The first reconcile spends two minutes in its Hetzner calls; the
// interval still counts from its start.
func TestWarningIntervalCountsFromTheStartOfTheReconcileThatRaisedIt(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))))
	h.balancers.result.TargetsRefused = 1
	start := h.now
	h.balancers.beforeCall = func() { h.now = h.now.Add(2 * time.Minute) }

	_, err := h.run(t, "web")
	require.NoError(t, err)
	require.Equal(t, 1, countEvents(h, controller.ReasonTargetsMissing))

	h.balancers.beforeCall = nil
	h.now = start.Add(5 * time.Minute)
	touch(t, h)

	_, err = h.run(t, "web")
	require.NoError(t, err)
	assert.Equal(t, 2, countEvents(h, controller.ReasonTargetsMissing), "the interval counted from the end of the Hetzner calls")
}

func TestReleasedServiceStartsTheMissingTargetsBackOffOver(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))))
	h.balancers.result.TargetsRefused = 1
	require.Equal(t, []time.Duration{30 * time.Second, time.Minute}, requeues(t, h, 2))

	svc := h.service(t, "web")
	svc.Spec.LoadBalancerClass = new("example.com/other")
	require.NoError(t, h.client.Update(t.Context(), svc))

	_, err := h.run(t, "web")
	require.NoError(t, err)
	require.Contains(t, h.balancers.Calls(), "release")

	svc = h.service(t, "web")
	svc.Spec.LoadBalancerClass = new(ownClass)
	require.NoError(t, h.client.Update(t.Context(), svc))
	assert.Equal(t, []time.Duration{30 * time.Second}, requeues(t, h, 1), "the released service kept its backoff")
}

func TestReleasedServiceStartsTheCertificateWaitOver(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web", managedDomains("a.example.com")))))
	h.balancers.result.CertificatePending = true
	require.Equal(t, []time.Duration{30 * time.Second, time.Minute}, requeues(t, h, 2))

	svc := h.service(t, "web")
	svc.Spec.LoadBalancerClass = new("example.com/other")
	require.NoError(t, h.client.Update(t.Context(), svc))

	_, err := h.run(t, "web")
	require.NoError(t, err)
	require.Contains(t, h.balancers.Calls(), "release")

	svc = h.service(t, "web")
	svc.Spec.LoadBalancerClass = new(ownClass)
	require.NoError(t, h.client.Update(t.Context(), svc))
	assert.Equal(t, []time.Duration{30 * time.Second}, requeues(t, h, 1), "the released service kept its certificate wait")
}

func TestReleaseThatFailsAtHetznerStartsNoWaitOver(t *testing.T) {
	t.Parallel()

	conditions := lastingConditions()

	for _, name := range []string{"refused targets", "failed certificate"} {
		h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))))
		conditions[name].hold(t, h, true)
		require.Equal(t, []time.Duration{30 * time.Second, time.Minute}, requeues(t, h, 2), name)

		svc := h.service(t, "web")
		svc.Spec.LoadBalancerClass = new("example.com/other")
		require.NoError(t, h.client.Update(t.Context(), svc))

		h.balancers.releaseErr = errors.New("failed to delete the load balancer: boom")
		_, err := h.run(t, "web")
		require.ErrorContains(t, err, "boom", name)
		require.Contains(t, h.balancers.Calls(), "release", name)

		h.balancers.releaseErr = nil
		svc = h.service(t, "web")
		svc.Spec.LoadBalancerClass = new(ownClass)
		require.NoError(t, h.client.Update(t.Context(), svc))
		assert.Equal(t, []time.Duration{2 * time.Minute}, requeues(t, h, 1), "%s: the release that failed started the wait over", name)
	}
}

// refuse makes every following reconcile of h report n refused targets.
func refuse(h *harness, n int) {
	h.balancers.result.TargetsRefused = n
}

func TestRefusedTargetsRaiseAWarningWhenTheyAppearAndWhenTheirCountChanges(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))))

	refuse(h, 2)
	requeues(t, h, 3)
	require.Len(t, h.balancers.Calls(), 3, "a retry was skipped")

	e := requireEvents(t, h, controller.ReasonTargetsMissing, 1)[0]
	assert.Equal(t, corev1.EventTypeWarning, e.Type)
	assert.Contains(t, e.Note, ": 2;")
	assert.Contains(t, e.Note, "refused")

	refuse(h, 3)
	requeues(t, h, 2)
	assert.Contains(t, requireEvents(t, h, controller.ReasonTargetsMissing, 2)[1].Note, ": 3;")

	refuse(h, 0)
	requeues(t, h, 1)
	requireEvents(t, h, controller.ReasonTargetsMissing, 2)

	refuse(h, 3)
	requeues(t, h, 1)
	requireEvents(t, h, controller.ReasonTargetsMissing, 3)
	require.Len(t, h.balancers.Calls(), 7, "a retry was skipped")
}

func TestMissingTargetsRequeueWithinThirtySeconds(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		args []string
		want time.Duration
	}{
		{nil, 30 * time.Second},
		{[]string{"--resync-interval=10"}, 10 * time.Second},
	} {
		h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))), withArgs(tt.args...))
		refuse(h, 1)

		result, err := h.run(t, "web")
		require.NoError(t, err)
		assert.Equal(t, ctrl.Result{RequeueAfter: tt.want}, result, tt.args)

		h.now = h.now.Add(tt.want)
		_, err = h.run(t, "web")
		require.NoError(t, err)
		assert.Equal(t, []string{"reconcile", "reconcile"}, h.balancers.Calls(), "the memo outlived the requeue: %v", tt.args)
	}
}

func TestRateLimitedReconcileRequeuesAfterTheSpreadPauseWithoutAnError(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))))
	h.balancers.err = errors.Wrap(hetzner.NewRateLimitedError(time.Minute), "failed to list load balancers")

	result, err := h.run(t, "web")
	require.NoError(t, err)
	assert.Equal(t, ctrl.Result{RequeueAfter: ratelimit.Spread(time.Minute, "shop/web")}, result)
	requireEvents(t, h, controller.ReasonSyncFailed, 1)
}

func TestRateLimitedReconcileDropsTheMemoSoThatARevertIsApplied(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))))
	_, err := h.run(t, "web")
	require.NoError(t, err)

	svc := h.service(t, "web")
	svc.Annotations = map[string]string{annotations.Algorithm: "least-connections"}
	require.NoError(t, h.client.Update(t.Context(), svc))

	// The balancer may have taken part of the change before the 429.
	h.balancers.err = hetzner.NewRateLimitedError(time.Minute)
	_, err = h.run(t, "web")
	require.NoError(t, err)

	svc = h.service(t, "web")
	svc.Annotations = nil
	require.NoError(t, h.client.Update(t.Context(), svc))

	h.balancers.err = nil
	_, err = h.run(t, "web")
	require.NoError(t, err)
	assert.Equal(t, []string{"reconcile", "reconcile", "reconcile"}, h.balancers.Calls(), "the revert was skipped")
}

func TestFailedReconcileDropsTheMemoSoThatARevertIsApplied(t *testing.T) {
	t.Parallel()

	for _, step := range failedSteps {
		h, fail := failingHarness(t, objects(threeNodes(), objs(lbService("web"))))
		_, err := h.run(t, "web")
		require.NoError(t, err, step)

		svc := h.service(t, "web")
		svc.Annotations = map[string]string{annotations.Algorithm: "least-connections"}
		require.NoError(t, h.client.Update(t.Context(), svc))

		disarm := fail(step)
		_, err = h.run(t, "web")
		require.Error(t, err, step)
		disarm()

		svc = h.service(t, "web")
		svc.Annotations = nil
		require.NoError(t, h.client.Update(t.Context(), svc))

		_, err = h.run(t, "web")
		require.NoError(t, err, step)
		assert.Equal(t, []string{"reconcile", "reconcile", "reconcile"}, h.balancers.Calls(), "%s: the revert was skipped", step)
	}
}

func withStatusConflicts(conflict *bool) harnessOption {
	return withInterceptor(interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, cl client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			if *conflict {
				return apierrors.NewConflict(schema.GroupResource{Resource: "services"}, obj.GetName(), nil)
			}

			return cl.SubResource(sub).Patch(ctx, obj, patch, opts...)
		},
	})
}

func TestReconcileWhoseStatusWriteGetsAConflictDropsTheMemoSoThatARevertIsApplied(t *testing.T) {
	t.Parallel()

	var conflict bool

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))), withStatusConflicts(&conflict))
	_, err := h.run(t, "web")
	require.NoError(t, err)

	svc := h.service(t, "web")
	svc.Annotations = map[string]string{annotations.Algorithm: "least-connections"}
	require.NoError(t, h.client.Update(t.Context(), svc))

	// The balancer took the change, and the status write of the address
	// that changed with it gets a conflict.
	h.balancers.result.Balancer.IPv4 = "198.51.100.8"
	conflict = true

	result, err := h.run(t, "web")
	require.NoError(t, err)
	require.Equal(t, ctrl.Result{RequeueAfter: time.Second}, result, "the conflict was not retried")
	require.Equal(t, balancer.IPv4, h.service(t, "web").Status.LoadBalancer.Ingress[0].IP, "the status write got no conflict")

	conflict = false
	svc = h.service(t, "web")
	svc.Annotations = nil
	require.NoError(t, h.client.Update(t.Context(), svc))

	_, err = h.run(t, "web")
	require.NoError(t, err)
	assert.Equal(t, []string{"reconcile", "reconcile", "reconcile"}, h.balancers.Calls(), "the revert was skipped")
}

func TestRateLimitPauseWinsOverAStatusWriteConflict(t *testing.T) {
	t.Parallel()

	conflict := true
	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))), withStatusConflicts(&conflict))
	h.balancers.err = hetzner.NewRateLimitedError(time.Minute)

	result, err := h.run(t, "web")
	require.NoError(t, err)
	assert.Equal(t, ctrl.Result{RequeueAfter: ratelimit.Spread(time.Minute, "shop/web")}, result)
	event := requireEvents(t, h, controller.ReasonSyncFailed, 1)[0]
	assert.Contains(t, event.Note, "failed to write the service status")

	h.balancers.err = nil
	result, err = h.run(t, "web")
	require.NoError(t, err)
	assert.Equal(t, ctrl.Result{RequeueAfter: time.Second}, result, "the rate-limited conflict grew the backoff")
}

func TestSingleStatusWriteConflictRaisesNoSyncFailureEvent(t *testing.T) {
	t.Parallel()

	conflict := true
	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))), withStatusConflicts(&conflict))

	result, err := h.run(t, "web")
	require.NoError(t, err)
	assert.Equal(t, ctrl.Result{RequeueAfter: time.Second}, result)
	assert.Empty(t, h.recorder.Events())
}

func TestPersistentStatusWriteConflictsBackOffAndBoundHetznerCalls(t *testing.T) {
	t.Parallel()

	conflict := true
	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))), withStatusConflicts(&conflict), withArgs("--resync-interval=3600"))
	deadline := h.now.Add(10 * time.Minute)

	var waits []time.Duration
	for h.now.Before(deadline) {
		result, err := h.run(t, "web")
		require.NoError(t, err)
		require.Positive(t, result.RequeueAfter)
		waits = append(waits, result.RequeueAfter)
		h.now = h.now.Add(result.RequeueAfter)
	}

	require.Len(t, waits, 10)
	assert.Equal(t, []time.Duration{
		time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second,
		32 * time.Second, 64 * time.Second, 128 * time.Second, 256 * time.Second, 300 * time.Second,
	}, waits)
	assert.Len(t, h.balancers.Calls(), 10, "the persistent conflicts did not bound the Hetzner calls")
	requireEvents(t, h, controller.ReasonSyncFailed, 0)
}

func TestHetznerFailureWithStatusConflictRaisesEventAndReturnsError(t *testing.T) {
	t.Parallel()

	conflict := true
	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))), withStatusConflicts(&conflict))
	h.balancers.err = errors.New("hetzner cloud is down")

	for attempt := 1; attempt <= 3; attempt++ {
		result, err := h.run(t, "web")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "hetzner cloud is down")
		assert.Contains(t, err.Error(), "failed to write the service status")
		assert.Equal(t, ctrl.Result{}, result)
		events := requireEvents(t, h, controller.ReasonSyncFailed, attempt)
		assert.Contains(t, events[attempt-1].Note, "hetzner cloud is down")
	}
}

func TestJoinedFailureDoesNotGrowStatusConflictBackoff(t *testing.T) {
	t.Parallel()

	conflict := true
	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))), withStatusConflicts(&conflict))
	h.balancers.err = errors.New("hetzner cloud is down")

	for range 2 {
		_, err := h.run(t, "web")
		require.Error(t, err)
		require.ErrorContains(t, err, "failed to write the service status")
	}

	h.balancers.err = nil
	result, err := h.run(t, "web")
	require.NoError(t, err)
	assert.Equal(t, ctrl.Result{RequeueAfter: time.Second}, result)
}

func TestSuccessfulReconcileResetsStatusConflictBackoff(t *testing.T) {
	t.Parallel()

	conflict := true
	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))), withStatusConflicts(&conflict))

	for _, want := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second} {
		result, err := h.run(t, "web")
		require.NoError(t, err)
		require.Equal(t, ctrl.Result{RequeueAfter: want}, result)
	}

	conflict = false
	_, err := h.run(t, "web")
	require.NoError(t, err)

	svc := h.service(t, "web")
	svc.Annotations = map[string]string{annotations.Algorithm: "least-connections"}
	require.NoError(t, h.client.Update(t.Context(), svc))
	h.balancers.result.Balancer.IPv4 = "198.51.100.8"
	conflict = true

	result, err := h.run(t, "web")
	require.NoError(t, err)
	assert.Equal(t, ctrl.Result{RequeueAfter: time.Second}, result)
}

func TestRestartStartsStatusConflictBackoffOver(t *testing.T) {
	t.Parallel()

	conflict := true
	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))), withStatusConflicts(&conflict))

	for _, want := range []time.Duration{time.Second, 2 * time.Second} {
		result, err := h.run(t, "web")
		require.NoError(t, err)
		require.Equal(t, ctrl.Result{RequeueAfter: want}, result)
	}

	h.restart(nil)
	result, err := h.run(t, "web")
	require.NoError(t, err)
	assert.Equal(t, ctrl.Result{RequeueAfter: time.Second}, result)
}

func TestStatusConflictBackoffSurvivesOtherFailures(t *testing.T) {
	t.Parallel()

	conflict := true
	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))), withStatusConflicts(&conflict))

	for _, want := range []time.Duration{time.Second, 2 * time.Second} {
		result, err := h.run(t, "web")
		require.NoError(t, err)
		require.Equal(t, ctrl.Result{RequeueAfter: want}, result)
	}

	conflict = false
	h.balancers.err = errors.New("hetzner cloud is down")
	_, err := h.run(t, "web")
	require.Error(t, err)

	h.balancers.err = nil
	svc := h.service(t, "web")
	svc.Annotations = map[string]string{annotations.Algorithm: "least-connections"}
	require.NoError(t, h.client.Update(t.Context(), svc))
	h.balancers.result.Balancer.IPv4 = "198.51.100.8"
	conflict = true

	result, err := h.run(t, "web")
	require.NoError(t, err)
	assert.Equal(t, ctrl.Result{RequeueAfter: 4 * time.Second}, result)
}

func TestPortsEventNoteIsCutToAtMost1024BytesOfValidUTF8(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web", func(svc *corev1.Service) {
		for i := range int32(30) {
			svc.Spec.Ports = append(svc.Spec.Ports, corev1.ServicePort{
				Name: fmt.Sprintf("dns-%d", i), Port: 5300 + i, NodePort: 31000 + i, Protocol: corev1.ProtocolUDP,
			})
		}
	}))))
	_, err := h.run(t, "web")
	require.NoError(t, err)

	e := requireEvents(t, h, controller.ReasonPortsNotExposed, 1)[0]
	assert.LessOrEqual(t, len(e.Note), controller.MaxEventNote)
	assert.True(t, utf8.ValidString(e.Note))
}

func TestFailureRaisesSyncLoadBalancerFailedWithANoteOfAtMost1024Bytes(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))))
	h.balancers.err = errors.New("failed: " + strings.Repeat("ünïcödé ", 300))

	e := requireFailed(t, h, "web", "failed: ünïcödé")
	assert.LessOrEqual(t, len(e.Note), controller.MaxEventNote)
	assert.Greater(t, len(e.Note), controller.MaxEventNote-4, "the note is cut at the limit, not before")
	assert.True(t, utf8.ValidString(e.Note), "the note is cut inside a character")
}

func TestEveryFailedAttemptRaisesExactlyOneEvent(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))))
	h.balancers.err = errors.New("hetzner cloud is down")

	for range 3 {
		_, err := h.run(t, "web")
		require.Error(t, err)
	}

	requireEvents(t, h, controller.ReasonSyncFailed, 3)
}

func TestForeignBalancerEventNamesTheOwner(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))))
	h.balancers.err = errors.Wrap(hetzner.NewForeignBalancerError("web.shop", "uid-other"), "failed to find the load balancer")
	requireFailed(t, h, "web", "web.shop", "uid-other", annotations.Balancer)
}

func TestUnrecognisedBalancerEventSaysHowToHandItOver(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))))
	h.balancers.err = errors.Mark(errors.New(`load balancer "web.shop" is not recognised`), hetzner.ErrUnrecognisedBalancer)
	requireFailed(t, h, "web", hetzner.OwnerLabel+"=uid-web", annotations.Balancer)
}

func TestBalancerUnrecognisableWithoutNodesEventSaysToWaitForNodes(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))))
	h.balancers.err = errors.Mark(errors.New(`load balancer "web.shop" has no label`), hetzner.ErrBalancerUnrecognisableWithoutNodes)
	requireFailed(t, h, "web", "target node")
}

func TestTokenNeverAppearsInEventsLogsOrReturnedErrors(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))))
	h.balancers.err = errors.Newf("request with token %s refused", token)

	var logs bytes.Buffer

	ctx := log.IntoContext(t.Context(), logr.FromSlogHandler(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug - 8})))
	_, err := h.reconcile.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKey{Namespace: namespace, Name: "web"}})
	require.Error(t, err)

	assert.NotContains(t, err.Error(), token)
	assert.NotContains(t, logs.String(), token)

	for _, e := range h.recorder.Events() {
		assert.NotContains(t, e.Note, token)
	}

	assert.Contains(t, requireEvents(t, h, controller.ReasonSyncFailed, 1)[0].Note, "request with token")
}
