package memo_test

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/aenix-io/go-robotlb/internal/hetzner"
	"github.com/aenix-io/go-robotlb/internal/memo"
)

var start = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

func TestUnknownServiceIsNotSkipped(t *testing.T) {
	t.Parallel()

	var m memo.Memo

	_, unchanged := m.Unchanged("uid-1", "fingerprint", start)
	assert.False(t, unchanged)

	m.Record("uid-1", "fingerprint", start, 5*time.Minute)
	_, unchanged = m.Unchanged("uid-1", "fingerprint", start)
	require.True(t, unchanged, "a recorded service is not skipped")
}

func TestUnchangedServiceIsSkippedUntilItsRecordExpires(t *testing.T) {
	t.Parallel()

	var m memo.Memo

	m.Record("uid-1", "fingerprint", start, 5*time.Minute)

	remaining, unchanged := m.Unchanged("uid-1", "fingerprint", start)
	assert.True(t, unchanged)
	assert.Equal(t, 5*time.Minute, remaining)

	remaining, unchanged = m.Unchanged("uid-1", "fingerprint", start.Add(time.Minute))
	assert.True(t, unchanged)
	assert.Equal(t, 4*time.Minute, remaining)

	remaining, unchanged = m.Unchanged("uid-1", "fingerprint", start.Add(5*time.Minute-time.Nanosecond))
	assert.True(t, unchanged)
	assert.Equal(t, time.Nanosecond, remaining)

	_, unchanged = m.Unchanged("uid-1", "fingerprint", start.Add(5*time.Minute))
	assert.False(t, unchanged, "the record is valid at its deadline")

	_, unchanged = m.Unchanged("uid-1", "fingerprint", start.Add(time.Hour))
	assert.False(t, unchanged, "the record is valid after its deadline")
}

func TestChangedFingerprintIsNotSkipped(t *testing.T) {
	t.Parallel()

	var m memo.Memo

	m.Record("uid-1", "fingerprint", start, 5*time.Minute)

	_, unchanged := m.Unchanged("uid-1", "fingerprint", start.Add(time.Minute))
	require.True(t, unchanged, "the recorded fingerprint is not skipped")

	_, unchanged = m.Unchanged("uid-1", "other", start.Add(time.Minute))
	assert.False(t, unchanged)
}

func TestForgottenServiceIsNotSkipped(t *testing.T) {
	t.Parallel()

	var m memo.Memo

	m.Record("uid-1", "fingerprint", start, 5*time.Minute)

	_, unchanged := m.Unchanged("uid-1", "fingerprint", start.Add(time.Minute))
	require.True(t, unchanged, "the service is not skipped before it is forgotten")

	m.Forget("uid-1")

	_, unchanged = m.Unchanged("uid-1", "fingerprint", start.Add(time.Minute))
	assert.False(t, unchanged)

	m.Forget("never-recorded")
}

func TestRecordReplacesTheEarlierRecordOfTheService(t *testing.T) {
	t.Parallel()

	var m memo.Memo

	m.Record("uid-1", "old", start, 5*time.Minute)
	m.Record("uid-1", "new", start.Add(time.Minute), 10*time.Minute)

	_, unchanged := m.Unchanged("uid-1", "old", start.Add(2*time.Minute))
	assert.False(t, unchanged, "the replaced fingerprint still skips")

	remaining, unchanged := m.Unchanged("uid-1", "new", start.Add(2*time.Minute))
	assert.True(t, unchanged)
	assert.Equal(t, 9*time.Minute, remaining)
}

func TestRecordsOfServicesAreSeparate(t *testing.T) {
	t.Parallel()

	var m memo.Memo

	m.Record("uid-1", "fingerprint", start, 5*time.Minute)

	_, unchanged := m.Unchanged("uid-2", "fingerprint", start)
	assert.False(t, unchanged, "another service is skipped on the first one's record")

	m.Record("uid-2", "fingerprint", start, 5*time.Minute)
	m.Forget("uid-2")

	_, unchanged = m.Unchanged("uid-1", "fingerprint", start)
	assert.True(t, unchanged, "forgetting another service forgot this one")
}

func TestMemoIsSafeForConcurrentUse(t *testing.T) {
	t.Parallel()

	var (
		m  memo.Memo
		wg sync.WaitGroup
	)

	for worker := range 8 {
		wg.Go(func() {
			uid := types.UID(fmt.Sprintf("uid-%d", worker%2))
			for i := range 100 {
				m.Record(uid, "fingerprint", start, time.Minute)
				m.Unchanged(uid, "fingerprint", start.Add(time.Duration(i)*time.Second))
				m.Forget(uid)
			}
		})
	}

	wg.Wait()

	m.Record("uid-0", "fingerprint", start, time.Minute)

	_, unchanged := m.Unchanged("uid-0", "fingerprint", start)
	assert.True(t, unchanged)
}

func service() *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "web",
			Namespace: "shop",
			UID:       "uid-1",
			Annotations: map[string]string{
				"robotlb/lb-algorithm": "round-robin",
				"robotlb/balancer":     "shop-web",
				"robotlb/lb-location":  "fsn1",
			},
		},
		Spec: corev1.ServiceSpec{
			Type:                  corev1.ServiceTypeLoadBalancer,
			ExternalTrafficPolicy: corev1.ServiceExternalTrafficPolicyCluster,
			Ports:                 []corev1.ServicePort{{Name: "http", Port: 80, NodePort: 30080, Protocol: corev1.ProtocolTCP}},
		},
	}
}

func targetIPs() []string {
	return []string{"192.0.2.1", "192.0.2.2", "2001:db8::1"}
}

func listeners() []hetzner.Service {
	return []hetzner.Service{{
		ListenPort:      80,
		DestinationPort: 30080,
		HealthCheck:     hetzner.HealthCheck{Protocol: hetzner.HealthCheckTCP, Port: 30080, Interval: 15 * time.Second, Timeout: 10 * time.Second, Retries: 3},
	}}
}

func baseline() string {
	return memo.Fingerprint(service(), targetIPs(), listeners())
}

// requireStable fails the test when equal inputs do not give equal
// fingerprints, which would make every inequality it asserts vacuous.
func requireStable(t *testing.T) {
	t.Helper()

	require.Equal(t, baseline(), baseline(), "equal inputs give different fingerprints")
}

// requireSensitive fails the test when the fingerprint does not follow a
// change of a robotlb annotation, which would make every equality it
// asserts vacuous.
func requireSensitive(t *testing.T) {
	t.Helper()

	changed := service()
	changed.Annotations["robotlb/lb-algorithm"] = "least-connections"
	require.NotEqual(t, baseline(), memo.Fingerprint(changed, targetIPs(), listeners()), "the fingerprint ignores a robotlb annotation")
}

func TestFingerprintOfTheSameInputsIsTheSame(t *testing.T) {
	t.Parallel()

	requireSensitive(t)

	assert.NotEmpty(t, baseline())
	assert.Equal(t, baseline(), baseline())
}

func TestFingerprintPanicsInsteadOfGivingAServiceItCannotEncodeASharedDigest(t *testing.T) {
	t.Parallel()

	require.NotPanics(t, func() { memo.Fingerprint(service(), targetIPs(), listeners()) })

	svc := service()
	svc.Spec.Ports[0].TargetPort = intstr.IntOrString{Type: 7}

	assert.Panics(t, func() { memo.Fingerprint(svc, targetIPs(), listeners()) })
}

func TestFingerprintIgnoresTheOrderOfTargets(t *testing.T) {
	t.Parallel()

	require.NotEqual(t, baseline(), memo.Fingerprint(service(), []string{"192.0.2.1"}, listeners()), "the fingerprint ignores the targets")

	assert.Equal(t, baseline(), memo.Fingerprint(service(), []string{"2001:db8::1", "192.0.2.2", "192.0.2.1"}, listeners()))
}

func TestFingerprintLeavesTheTargetsAsTheyAre(t *testing.T) {
	t.Parallel()

	requireSensitive(t)

	ips := []string{"192.0.2.2", "192.0.2.1"}
	memo.Fingerprint(service(), ips, listeners())
	assert.Equal(t, []string{"192.0.2.2", "192.0.2.1"}, ips)
}

func TestFingerprintChangesWithTheSpec(t *testing.T) {
	t.Parallel()

	requireStable(t)

	for name, change := range map[string]func(*corev1.Service){
		"port":              func(s *corev1.Service) { s.Spec.Ports[0].Port = 8080 },
		"node port":         func(s *corev1.Service) { s.Spec.Ports[0].NodePort = 30081 },
		"protocol":          func(s *corev1.Service) { s.Spec.Ports[0].Protocol = corev1.ProtocolUDP },
		"traffic policy":    func(s *corev1.Service) { s.Spec.ExternalTrafficPolicy = corev1.ServiceExternalTrafficPolicyLocal },
		"health check port": func(s *corev1.Service) { s.Spec.HealthCheckNodePort = 32000 },
		"class":             func(s *corev1.Service) { s.Spec.LoadBalancerClass = new("robotlb") },
		"type":              func(s *corev1.Service) { s.Spec.Type = corev1.ServiceTypeNodePort },
	} {
		svc := service()
		change(svc)
		assert.NotEqual(t, baseline(), memo.Fingerprint(svc, targetIPs(), listeners()), name)
	}
}

func TestFingerprintChangesWithTheRobotlbAnnotationsThatAffectAnExistingBalancer(t *testing.T) {
	t.Parallel()

	requireStable(t)

	for name, change := range map[string]func(map[string]string){
		"annotation changed":   func(a map[string]string) { a["robotlb/lb-algorithm"] = "least-connections" },
		"annotation removed":   func(a map[string]string) { delete(a, "robotlb/lb-algorithm") },
		"annotation added":     func(a map[string]string) { a["robotlb/balancer-type"] = "lb21" },
		"empty network added":  func(a map[string]string) { a["robotlb/lb-network"] = "" },
		"node selector added":  func(a map[string]string) { a["robotlb/node-selector"] = "role=edge" },
		"ip mode added":        func(a map[string]string) { a["robotlb/ip-mode"] = "Proxy" },
		"public interface off": func(a map[string]string) { a["robotlb/lb-public-interface"] = "false" },
		"Primary IP added":     func(a map[string]string) { a["robotlb/lb-primary-ipv4"] = "edge-v4" },
	} {
		svc := service()
		change(svc.Annotations)
		assert.NotEqual(t, baseline(), memo.Fingerprint(svc, targetIPs(), listeners()), name)
	}
}

func TestFingerprintIgnoresTheBalancerNameAndLocationAnnotations(t *testing.T) {
	t.Parallel()

	requireSensitive(t)

	for name, change := range map[string]func(map[string]string){
		"name changed":     func(a map[string]string) { a["robotlb/balancer"] = "renamed" },
		"name removed":     func(a map[string]string) { delete(a, "robotlb/balancer") },
		"location changed": func(a map[string]string) { a["robotlb/lb-location"] = "nbg1" },
		"location removed": func(a map[string]string) { delete(a, "robotlb/lb-location") },
	} {
		svc := service()
		change(svc.Annotations)
		assert.Equal(t, baseline(), memo.Fingerprint(svc, targetIPs(), listeners()), name)
	}
}

func TestFingerprintIgnoresStatusAndOtherMetadata(t *testing.T) {
	t.Parallel()

	requireSensitive(t)

	for name, change := range map[string]func(*corev1.Service){
		"status": func(s *corev1.Service) {
			s.Status.LoadBalancer.Ingress = []corev1.LoadBalancerIngress{{IP: "192.0.2.100"}}
		},
		"other annotation":   func(s *corev1.Service) { s.Annotations["example.com/owner"] = "team" },
		"robotlb-like key":   func(s *corev1.Service) { s.Annotations["robotlb.example.com/note"] = "x" },
		"labels":             func(s *corev1.Service) { s.Labels = map[string]string{"app": "web"} },
		"resource version":   func(s *corev1.Service) { s.ResourceVersion = "42" },
		"generation":         func(s *corev1.Service) { s.Generation = 7 },
		"finalizers":         func(s *corev1.Service) { s.Finalizers = []string{"robotlb/finalizer"} },
		"managed fields":     func(s *corev1.Service) { s.ManagedFields = []metav1.ManagedFieldsEntry{{Manager: "kubectl"}} },
		"owner references":   func(s *corev1.Service) { s.OwnerReferences = []metav1.OwnerReference{{Name: "web", UID: "uid-9"}} },
		"creation timestamp": func(s *corev1.Service) { s.CreationTimestamp = metav1.NewTime(start) },
	} {
		svc := service()
		change(svc)
		assert.Equal(t, baseline(), memo.Fingerprint(svc, targetIPs(), listeners()), name)
	}
}

func TestFingerprintChangesWithTheTargets(t *testing.T) {
	t.Parallel()

	requireStable(t)

	for name, ips := range map[string][]string{
		"target added":    append(targetIPs(), "192.0.2.3"),
		"target removed":  targetIPs()[:2],
		"target replaced": {"192.0.2.1", "192.0.2.3", "2001:db8::1"},
		"no targets":      nil,
	} {
		assert.NotEqual(t, baseline(), memo.Fingerprint(service(), ips, listeners()), name)
	}
}

func TestFingerprintChangesWithTheListeners(t *testing.T) {
	t.Parallel()

	requireStable(t)

	for name, change := range map[string]func([]hetzner.Service) []hetzner.Service{
		"health check port": func(l []hetzner.Service) []hetzner.Service { l[0].HealthCheck.Port = 32000; return l },
		"health check kind": func(l []hetzner.Service) []hetzner.Service {
			l[0].HealthCheck.Protocol = hetzner.HealthCheckHTTP
			return l
		},
		"health check timing": func(l []hetzner.Service) []hetzner.Service {
			l[0].HealthCheck.Interval = 30 * time.Second
			return l
		},
		"health check timeout": func(l []hetzner.Service) []hetzner.Service {
			l[0].HealthCheck.Timeout = 5 * time.Second
			return l
		},
		"proxy protocol":   func(l []hetzner.Service) []hetzner.Service { l[0].ProxyProtocol = true; return l },
		"listener added":   func(l []hetzner.Service) []hetzner.Service { return append(l, hetzner.Service{ListenPort: 443}) },
		"listener removed": func([]hetzner.Service) []hetzner.Service { return nil },
	} {
		assert.NotEqual(t, baseline(), memo.Fingerprint(service(), targetIPs(), change(listeners())), name)
	}
}

// manyKeys returns n keys under prefix mapped to distinct values, so that
// an encoding that walks maps in their random order shows it.
func manyKeys(prefix string, n int) map[string]string {
	keys := make(map[string]string, n)
	for i := range n {
		keys[fmt.Sprintf("%s%02d", prefix, i)] = fmt.Sprintf("value-%02d", i)
	}

	return keys
}

func TestFingerprintIsTheSameOnEveryCallWhateverTheOrderOfMaps(t *testing.T) {
	t.Parallel()

	requireSensitive(t)

	svc := service()
	for key, value := range manyKeys("robotlb/x-", 32) {
		svc.Annotations[key] = value
	}

	svc.Spec.Selector = manyKeys("app.example.com/k", 32)

	first := memo.Fingerprint(svc, targetIPs(), listeners())
	for range 50 {
		require.Equal(t, first, memo.Fingerprint(svc.DeepCopy(), targetIPs(), listeners()))
	}
}

func TestFingerprintTreatsNilAndEmptyListsAlike(t *testing.T) {
	t.Parallel()

	requireSensitive(t)

	for name, pair := range map[string][2]func(*corev1.Service){
		"ports":        {func(s *corev1.Service) { s.Spec.Ports = nil }, func(s *corev1.Service) { s.Spec.Ports = []corev1.ServicePort{} }},
		"external IPs": {func(s *corev1.Service) { s.Spec.ExternalIPs = nil }, func(s *corev1.Service) { s.Spec.ExternalIPs = []string{} }},
		"cluster IPs":  {func(s *corev1.Service) { s.Spec.ClusterIPs = nil }, func(s *corev1.Service) { s.Spec.ClusterIPs = []string{} }},
		"source ranges": {
			func(s *corev1.Service) { s.Spec.LoadBalancerSourceRanges = nil },
			func(s *corev1.Service) { s.Spec.LoadBalancerSourceRanges = []string{} },
		},
	} {
		withNil, withEmpty := service(), service()
		pair[0](withNil)
		pair[1](withEmpty)
		assert.Equal(t, memo.Fingerprint(withNil, targetIPs(), listeners()), memo.Fingerprint(withEmpty, targetIPs(), listeners()), name)
	}

	assert.Equal(t, memo.Fingerprint(service(), nil, listeners()), memo.Fingerprint(service(), []string{}, listeners()), "targets")
	assert.Equal(t, memo.Fingerprint(service(), targetIPs(), nil), memo.Fingerprint(service(), targetIPs(), []hetzner.Service{}), "listeners")
}

func TestFingerprintTellsATargetPortNumberFromANameAndFromItsText(t *testing.T) {
	t.Parallel()

	digests := map[string]string{}

	for name, port := range map[string]intstr.IntOrString{
		"number":         intstr.FromInt32(8080),
		"number as text": intstr.FromString("8080"),
		"name":           intstr.FromString("http"),
	} {
		svc := service()
		svc.Spec.Ports[0].TargetPort = port
		digest := memo.Fingerprint(svc, targetIPs(), listeners())
		require.Equal(t, digest, memo.Fingerprint(svc.DeepCopy(), targetIPs(), listeners()), name)
		assert.NotContains(t, digests, digest, name)
		digests[digest] = name
	}
}

// The API server stores annotation values that are not valid UTF-8 when
// they come over protobuf.
func TestFingerprintOfAnAnnotationThatIsNotValidUTF8DoesNotPanic(t *testing.T) {
	t.Parallel()

	svc := service()
	svc.Annotations["robotlb/lb-network"] = "bad\xffbyte"

	require.NotPanics(t, func() { memo.Fingerprint(svc, targetIPs(), listeners()) })
	assert.Equal(t, memo.Fingerprint(svc, targetIPs(), listeners()), memo.Fingerprint(svc.DeepCopy(), targetIPs(), listeners()))
	assert.NotEqual(t, baseline(), memo.Fingerprint(svc, targetIPs(), listeners()))
}
