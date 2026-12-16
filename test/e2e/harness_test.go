//go:build e2e

// Package e2e_test runs the controller, installed from its chart, on a kind
// cluster against the fake Hetzner Cloud API deployed in the same cluster.
// make test-e2e builds both images and sets the cluster up.
package e2e_test

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hetznercloud/hcloud-go/v2/hcloud/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/aenix-io/go-robotlb/test/fakehcloud"
)

const (
	release          = "robotlb"
	releaseNamespace = "robotlb-system"
	chart            = "../../charts/robotlb"
	tokenSecret      = "hcloud-token"
	// endpoint is where the controller reaches the fake in the cluster.
	endpoint     = "http://fakehcloud.fakehcloud.svc:8080"
	network      = "e2e"
	defaultClass = "robotlb.aenix.io/hetzner"
	uidLabel     = "robotlb/service-uid"
	finalizer    = "robotlb/finalizer"
	excludeLabel = "node.kubernetes.io/exclude-from-external-load-balancers"
	waitFor      = 3 * time.Minute
	tick         = time.Second
)

var (
	kubeconfig  string
	kubeContext string
	imageTag    string
	kube        *kubernetes.Clientset
	fake        control
	// web is the HTTP client of every request to the fake; a hung
	// connection fails the request instead of the whole run.
	web = &http.Client{Timeout: 30 * time.Second}
)

func TestMain(m *testing.M) {
	kubeconfig = os.Getenv("E2E_KUBECONFIG")
	kubeContext = os.Getenv("E2E_CONTEXT")
	fake = control{url: os.Getenv("E2E_FAKE_URL")}
	imageTag = os.Getenv("E2E_IMAGE_TAG")

	if kubeconfig == "" || kubeContext == "" || fake.url == "" || imageTag == "" {
		slog.Error("E2E_KUBECONFIG, E2E_CONTEXT, E2E_FAKE_URL and E2E_IMAGE_TAG name the kind cluster, the fake and the controller image; make test-e2e sets them")
		os.Exit(1)
	}

	// Only the cluster's own file: the default rules would read
	// $KUBECONFIG or ~/.kube/config.
	config, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
		&clientcmd.ClientConfigLoadingRules{ExplicitPath: kubeconfig},
		&clientcmd.ConfigOverrides{CurrentContext: kubeContext},
	).ClientConfig()
	if err == nil {
		kube, err = kubernetes.NewForConfig(config)
	}

	if err != nil {
		slog.Error("cannot reach the kind cluster", "context", kubeContext, "error", err)
		os.Exit(1)
	}

	if !fakeAnswers() {
		slog.Error("the fake does not answer", "url", fake.url)
		os.Exit(1)
	}

	os.Exit(m.Run())
}

// fakeAnswers waits up to a minute for the fake's health endpoint: the
// NodePort can drop connections for a moment after the pod is ready.
func fakeAnswers() bool {
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(tick) {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, fake.url+"/_fake/health", nil)
		if err != nil {
			return false
		}

		resp, err := web.Do(req)
		if err != nil {
			continue
		}

		_ = resp.Body.Close()

		if resp.StatusCode == http.StatusOK {
			return true
		}
	}

	return false
}

// control drives the fake through its control endpoints.
type control struct {
	url string
}

// tester is a *testing.T, or the *assert.CollectT of an EventuallyWithT
// condition, where a failure ends only the attempt.
type tester interface {
	require.TestingT
	Helper()
}

func (c control) do(ctx context.Context, t tester, method, path string, body, out any) int {
	t.Helper()

	var payload io.Reader

	if body != nil {
		data, err := json.Marshal(body)
		require.NoError(t, err)

		payload = bytes.NewReader(data)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.url+path, payload)
	require.NoError(t, err)

	resp, err := web.Do(req)
	require.NoError(t, err)

	defer func() { require.NoError(t, resp.Body.Close()) }()

	if out != nil {
		require.NoError(t, json.UnmarshalRead(resp.Body, out))
	}

	return resp.StatusCode
}

func (c control) seedBalancer(t *testing.T, seed *schema.LoadBalancer) int64 {
	t.Helper()

	return c.seed(t, "/_fake/balancers", seed)
}

// seed posts item to the control endpoint path and returns its ID.
func (c control) seed(t *testing.T, path string, item any) int64 {
	t.Helper()

	var seeded struct {
		ID int64 `json:"id"`
	}

	require.Equal(t, http.StatusCreated, c.do(t.Context(), t, http.MethodPost, path, item, &seeded))

	return seeded.ID
}

// certificateOf returns the managed certificate labelled with uid.
func (c control) certificateOf(ctx context.Context, t tester, uid string) schema.Certificate {
	t.Helper()

	var all []schema.Certificate

	require.Equal(t, http.StatusOK, c.do(ctx, t, http.MethodGet, "/_fake/certificates", nil, &all))

	all = slices.DeleteFunc(all, func(certificate schema.Certificate) bool { return certificate.Labels[uidLabel] != uid })
	require.Len(t, all, 1, "the managed certificates labelled %s", uid)

	return all[0]
}

// issue sets the issuance of the managed certificate with id to status.
func (c control) issue(t *testing.T, id int64, status string) {
	t.Helper()

	require.Equal(t, http.StatusNoContent, c.do(t.Context(), t, http.MethodPost, "/_fake/certificates/"+itoa(id)+"/issuance",
		map[string]string{"status": status}, nil))
}

// owned returns the balancers labelled with uid.
func (c control) owned(ctx context.Context, t tester, uid string) []schema.LoadBalancer {
	t.Helper()

	var all []schema.LoadBalancer

	require.Equal(t, http.StatusOK, c.do(ctx, t, http.MethodGet, "/_fake/balancers", nil, &all))

	return slices.DeleteFunc(all, func(b schema.LoadBalancer) bool { return b.Labels[uidLabel] != uid })
}

func (c control) balancer(t *testing.T, id int64) schema.LoadBalancer {
	t.Helper()

	var found schema.LoadBalancerGetResponse

	require.Equal(t, http.StatusOK, c.do(t.Context(), t, http.MethodGet, "/load_balancers/"+itoa(id), nil, &found))

	return found.LoadBalancer
}

func (c control) journal(t *testing.T) []fakehcloud.Request {
	t.Helper()

	var journal []fakehcloud.Request

	require.Equal(t, http.StatusOK, c.do(context.WithoutCancel(t.Context()), t, http.MethodGet, "/_fake/journal", nil, &journal))

	return journal
}

func (c control) clearJournal(t *testing.T) {
	t.Helper()

	require.Equal(t, http.StatusNoContent, c.do(t.Context(), t, http.MethodDelete, "/_fake/journal", nil, nil))
}

// networkID returns the ID of the network the controller attaches
// balancers to, and seeds it on the first call against a fresh fake.
func (c control) networkID(t *testing.T) int64 {
	t.Helper()

	var listed schema.NetworkListResponse

	require.Equal(t, http.StatusOK, c.do(t.Context(), t, http.MethodGet, "/networks?name="+network, nil, &listed))

	if len(listed.Networks) > 0 {
		return listed.Networks[0].ID
	}

	var seeded struct {
		ID int64 `json:"id"`
	}

	require.Equal(t, http.StatusCreated, c.do(t.Context(), t, http.MethodPost, "/_fake/networks", map[string]string{"name": network}, &seeded))

	return seeded.ID
}

// creates and deletes return the requests of the journal that created or
// deleted a balancer, leaving journal as it is.
func creates(journal []fakehcloud.Request) []fakehcloud.Request {
	return slices.DeleteFunc(slices.Clone(journal), func(r fakehcloud.Request) bool {
		return r.Method != http.MethodPost || r.Path != "/load_balancers"
	})
}

func deletes(journal []fakehcloud.Request) []fakehcloud.Request {
	return slices.DeleteFunc(slices.Clone(journal), func(r fakehcloud.Request) bool {
		return r.Method != http.MethodDelete || !strings.HasPrefix(r.Path, "/load_balancers/")
	})
}

func helm(t *testing.T, args ...string) {
	t.Helper()

	cmd := exec.CommandContext(t.Context(), "helm", append([]string{"--kubeconfig", kubeconfig, "--kube-context", kubeContext}, args...)...)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "helm %s\n%s", strings.Join(args, " "), out)
}

func uninstall(t *testing.T) {
	t.Helper()

	helm(t, "uninstall", release, "--namespace", releaseNamespace, "--ignore-not-found", "--wait")
}

// install installs the chart as the README does, with the token in a
// Secret, the controller pointed at the fake, and a default network so
// the kind nodes' InternalIPs are the targets. sets are extra --set
// values, none with a comma.
func install(t *testing.T, sets ...string) {
	t.Helper()

	fake.networkID(t)
	tokenInSecret(t)

	values := append([]string{
		"image.repository=robotlb",
		"image.pullPolicy=Never",
		"existingSecrets[0]=" + tokenSecret,
		"envs.ROBOTLB_HCLOUD_ENDPOINT=" + endpoint,
		"envs.ROBOTLB_DEFAULT_NETWORK=" + network,
		"envs.ROBOTLB_LOG_LEVEL=DEBUG",
	}, sets...)

	// Registered before the install, so a controller that never gets ready
	// leaves its logs too.
	t.Cleanup(func() {
		if t.Failed() {
			logState(t)
		}
	})

	// The tag follows the cluster name, and --set would read a name made of
	// digits as a number, which the chart's schema rejects.
	helm(t, "install", release, chart, "--namespace", releaseNamespace, "--wait", "--timeout", "3m",
		"--set", strings.Join(values, ","), "--set-string", "image.tag="+imageTag)
}

// logState logs what a failed test needs: the controller's logs and the
// fake's journal, before the next test installs the chart again.
func logState(t *testing.T) {
	t.Helper()

	ctx := context.WithoutCancel(t.Context())

	pods, err := kube.CoreV1().Pods(releaseNamespace).List(ctx, metav1.ListOptions{LabelSelector: "app.kubernetes.io/name=" + release})
	if err != nil {
		t.Logf("cannot list the controller pods: %v", err)

		return
	}

	for _, pod := range pods.Items {
		logs, err := kube.CoreV1().Pods(releaseNamespace).GetLogs(pod.Name, &corev1.PodLogOptions{TailLines: new(int64(300))}).DoRaw(ctx)
		t.Logf("logs of %s (error: %v):\n%s", pod.Name, err, logs)
	}

	for _, request := range fake.journal(t) {
		t.Logf("journal: %s %s?%s %s", request.Method, request.Path, request.Query.Encode(), request.Body)
	}
}

// controller runs a fresh installation for the test.
func controller(t *testing.T, sets ...string) {
	t.Helper()

	uninstall(t)
	install(t, sets...)
}

func tokenInSecret(t *testing.T) {
	t.Helper()

	_, err := kube.CoreV1().Namespaces().Create(t.Context(),
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: releaseNamespace}}, metav1.CreateOptions{})
	if !apierrors.IsAlreadyExists(err) {
		require.NoError(t, err)
	}

	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: tokenSecret},
		// 64 characters like a real token, which no name or address the
		// tests read contains, so its redaction changes nothing they check.
		StringData: map[string]string{"ROBOTLB_HCLOUD_TOKEN": strings.Repeat("0123456789abcdef", 4)},
	}
	_, err = kube.CoreV1().Secrets(releaseNamespace).Create(t.Context(), secret, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		stored, getErr := kube.CoreV1().Secrets(releaseNamespace).Get(t.Context(), tokenSecret, metav1.GetOptions{})
		require.NoError(t, getErr)
		secret.ResourceVersion = stored.ResourceVersion
		_, err = kube.CoreV1().Secrets(releaseNamespace).Update(t.Context(), secret, metav1.UpdateOptions{})
	}
	require.NoError(t, err)
}

// namespace creates a namespace for the test and deletes it afterwards,
// waiting until it is gone: the controller has to release every service
// in it first.
func namespace(t *testing.T) string {
	t.Helper()

	created, err := kube.CoreV1().Namespaces().Create(t.Context(),
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "e2e-"}}, metav1.CreateOptions{})
	require.NoError(t, err)

	t.Cleanup(func() {
		// t.Context is cancelled before cleanups run.
		ctx := context.WithoutCancel(t.Context())
		require.NoError(t, kube.CoreV1().Namespaces().Delete(ctx, created.Name, metav1.DeleteOptions{}))
		require.Eventually(t, func() bool {
			_, err := kube.CoreV1().Namespaces().Get(ctx, created.Name, metav1.GetOptions{})

			return apierrors.IsNotFound(err)
		}, waitFor, tick, "namespace %s is not gone", created.Name)
	})

	return created.Name
}

// service creates a LoadBalancer service with one TCP port 80, changed by
// mutate. An empty class leaves spec.loadBalancerClass unset.
func service(t *testing.T, namespace, name, class string, annotations map[string]string, mutate ...func(*corev1.Service)) *corev1.Service {
	t.Helper()

	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, Annotations: annotations},
		Spec: corev1.ServiceSpec{
			Type:     corev1.ServiceTypeLoadBalancer,
			Selector: map[string]string{"app": name},
			Ports:    []corev1.ServicePort{{Name: "http", Protocol: corev1.ProtocolTCP, Port: 80}},
		},
	}
	if class != "" {
		svc.Spec.LoadBalancerClass = &class
	}

	for _, change := range mutate {
		change(svc)
	}

	created, err := kube.CoreV1().Services(namespace).Create(t.Context(), svc, metav1.CreateOptions{})
	require.NoError(t, err)

	return created
}

func get(ctx context.Context, t tester, svc *corev1.Service) *corev1.Service {
	t.Helper()

	got, err := kube.CoreV1().Services(svc.Namespace).Get(ctx, svc.Name, metav1.GetOptions{})
	require.NoError(t, err)

	return got
}

// published waits until the service's status carries an address.
func published(t *testing.T, svc *corev1.Service) *corev1.Service {
	t.Helper()

	var got *corev1.Service

	require.EventuallyWithT(t, func(c *assert.CollectT) {
		got = get(t.Context(), c, svc)
		assert.NotEmpty(c, got.Status.LoadBalancer.Ingress, "service %s/%s has no address in its status", svc.Namespace, svc.Name)
	}, waitFor, tick)

	return got
}

// converged waits until exactly one balancer carries the service's UID and
// done finds nothing to collect for it.
func converged(t *testing.T, svc *corev1.Service, done func(*assert.CollectT, schema.LoadBalancer)) schema.LoadBalancer {
	t.Helper()

	var balancer schema.LoadBalancer

	require.EventuallyWithT(t, func(c *assert.CollectT) {
		owned := fake.owned(t.Context(), c, string(svc.UID))
		require.Len(c, owned, 1, "the balancers of %s/%s", svc.Namespace, svc.Name)

		balancer = owned[0]
		done(c, balancer)
	}, waitFor, tick)

	return balancer
}

// workerIPs returns the InternalIPs of the nodes a balancer may target,
// sorted.
func workerIPs(t *testing.T) []string {
	t.Helper()

	nodes, err := kube.CoreV1().Nodes().List(t.Context(), metav1.ListOptions{})
	require.NoError(t, err)

	var ips []string

	for _, node := range nodes.Items {
		if _, excluded := node.Labels[excludeLabel]; excluded {
			continue
		}

		for _, address := range node.Status.Addresses {
			if address.Type == corev1.NodeInternalIP && !strings.Contains(address.Address, ":") {
				ips = append(ips, address.Address)
			}
		}
	}

	require.NotEmpty(t, ips, "the kind cluster has workers")
	slices.Sort(ips)

	return ips
}

func targetIPs(balancer schema.LoadBalancer) []string {
	ips := make([]string, 0, len(balancer.Targets))
	for _, target := range balancer.Targets {
		if target.IP != nil {
			ips = append(ips, target.IP.IP)
		}
	}

	slices.Sort(ips)

	return ips
}

// forwards reports whether the balancer forwards each TCP port of the
// service to its nodePort, and nothing else.
func forwards(balancer schema.LoadBalancer, svc *corev1.Service) bool {
	if len(balancer.Services) != len(svc.Spec.Ports) {
		return false
	}

	for _, port := range svc.Spec.Ports {
		if !slices.ContainsFunc(balancer.Services, func(s schema.LoadBalancerService) bool {
			return s.Protocol == "tcp" && s.ListenPort == int(port.Port) && s.DestinationPort == int(port.NodePort)
		}) {
			return false
		}
	}

	return true
}

// tcpService is a balancer service from port 80 to nodePort; the fake gives
// it the API's default health check.
func tcpService(nodePort int32) []schema.LoadBalancerService {
	return []schema.LoadBalancerService{{Protocol: "tcp", ListenPort: 80, DestinationPort: int(nodePort)}}
}

func ipTargets(ips []string) []schema.LoadBalancerTarget {
	targets := make([]schema.LoadBalancerTarget, 0, len(ips))
	for _, ip := range ips {
		targets = append(targets, fakehcloud.IPTarget(ip))
	}

	return targets
}

func itoa(id int64) string {
	return strconv.FormatInt(id, 10)
}

// events returns the events about svc with reason.
func events(ctx context.Context, t tester, svc *corev1.Service, reason string) []corev1.Event {
	t.Helper()

	listed, err := kube.CoreV1().Events(svc.Namespace).List(ctx, metav1.ListOptions{
		FieldSelector: fields.AndSelectors(
			fields.OneTermEqualSelector("involvedObject.uid", string(svc.UID)),
			fields.OneTermEqualSelector("reason", reason),
		).String(),
	})
	require.NoError(t, err)

	return listed.Items
}

// untouched asserts that nothing in journal concerns svc, which has no
// finalizer, no address and no event.
func untouched(t *testing.T, journal []fakehcloud.Request, svc *corev1.Service) {
	t.Helper()

	for _, request := range journal {
		assert.NotContains(t, request.Path+"?"+request.Query.Encode()+" "+request.Body, string(svc.UID))
		assert.NotContains(t, []string{svc.Name, svc.Name + "." + svc.Namespace}, request.Query.Get("name"))
	}

	got := get(t.Context(), t, svc)
	assert.Empty(t, got.Finalizers)
	assert.Empty(t, got.Status.LoadBalancer.Ingress)

	listed, err := kube.CoreV1().Events(svc.Namespace).List(t.Context(), metav1.ListOptions{
		FieldSelector: fields.OneTermEqualSelector("involvedObject.uid", string(svc.UID)).String(),
	})
	require.NoError(t, err)
	assert.Empty(t, listed.Items)
}

// served asserts that journal holds requests for svc, the proof that the
// controller has seen every service created before it and that the
// journal is the controller's.
func served(t *testing.T, journal []fakehcloud.Request, svc *corev1.Service) {
	t.Helper()

	require.True(t, slices.ContainsFunc(journal, func(r fakehcloud.Request) bool {
		return strings.Contains(r.Query.Encode()+" "+r.Body, string(svc.UID))
	}), "the journal holds the requests for %s", svc.Name)
}
