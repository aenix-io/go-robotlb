package hetzner_test

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/hetznercloud/hcloud-go/v2/hcloud/schema"
	"github.com/stretchr/testify/require"

	"github.com/aenix-io/go-robotlb/internal/hetzner"
	"github.com/aenix-io/go-robotlb/test/fakehcloud"
)

// token is the API token every test client uses; no error or log line may
// contain it.
const token = "hcloud-token-6f1c0b2e9d8a7354"

var start = time.Date(2026, time.December, 9, 12, 0, 0, 0, time.UTC)

type harness struct {
	fake   *fakehcloud.Server
	clock  *fakehcloud.Clock
	logs   *bytes.Buffer
	client *hetzner.Client
}

func newHarness(t *testing.T) *harness {
	t.Helper()

	fake := fakehcloud.New()
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)

	h := &harness{fake: fake, clock: fakehcloud.NewClock(start), logs: &bytes.Buffer{}}
	h.client = hetzner.New(token,
		hetzner.WithEndpoint(server.URL),
		hetzner.WithClock(h.clock),
		hetzner.WithLogger(slog.New(slog.NewJSONHandler(h.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))),
		hetzner.WithInstantPolls(),
	)

	return h
}

// release releases uid and returns the error alone.
func (h *harness) release(t *testing.T, uid string) error {
	t.Helper()

	_, err := h.client.Release(t.Context(), uid, nil)

	return errors.WithStack(err)
}

// only returns the one balancer the fake holds.
func (h *harness) only(t *testing.T) schema.LoadBalancer {
	t.Helper()

	all := h.fake.Balancers()
	require.Len(t, all, 1)

	return all[0]
}

func (h *harness) balancer(t *testing.T, id int64) schema.LoadBalancer {
	t.Helper()

	balancer, ok := h.fake.Balancer(id)
	require.True(t, ok, "balancer %d exists", id)

	return balancer
}

// calls returns "METHOD path" of each request.
func calls(requests []fakehcloud.Request) []string {
	out := make([]string, 0, len(requests))
	for _, request := range requests {
		out = append(out, request.Method+" "+request.Path)
	}

	return out
}

// commands returns the action of each mutating request on a balancer, or
// its method and path for anything else.
func commands(requests []fakehcloud.Request) []string {
	out := []string{}

	for _, request := range requests {
		if !request.Mutating() {
			continue
		}

		_, command, found := strings.Cut(request.Path, "/actions/")
		if found {
			out = append(out, command)

			continue
		}

		out = append(out, request.Method+" "+request.Path)
	}

	return out
}

func balancerPath(id int64) string {
	return "/load_balancers/" + strconv.FormatInt(id, 10)
}

func tcpService(listen, destination int) hetzner.Service {
	return hetzner.Service{
		ListenPort:      listen,
		DestinationPort: destination,
		HealthCheck: hetzner.HealthCheck{
			Protocol: hetzner.HealthCheckTCP,
			Port:     destination,
			Interval: 15 * time.Second,
			Timeout:  10 * time.Second,
			Retries:  3,
		},
	}
}

func httpChecked(listen, destination, checkPort int) hetzner.Service {
	svc := tcpService(listen, destination)
	svc.HealthCheck.Protocol = hetzner.HealthCheckHTTP
	svc.HealthCheck.Port = checkPort
	svc.HealthCheck.Path = "/healthz"

	return svc
}

// newSpec returns the spec of service web in namespace shop with uid,
// changed by edits.
func newSpec(uid string, edits ...func(*hetzner.Spec)) *hetzner.Spec {
	spec := &hetzner.Spec{
		ServiceUID:      uid,
		Name:            "web.shop",
		LegacyName:      "web",
		Location:        "hel1",
		Type:            "lb11",
		PublicInterface: true,
		Algorithm:       hetzner.AlgorithmLeastConnections,
		Services:        []hetzner.Service{tcpService(80, 30080)},
		Targets:         []string{"198.51.100.1", "198.51.100.2"},
	}

	for _, edit := range edits {
		edit(spec)
	}

	return spec
}

// serviceSchema returns svc as the API reports it.
func serviceSchema(svc hetzner.Service) schema.LoadBalancerService {
	out := schema.LoadBalancerService{
		Protocol:        "tcp",
		ListenPort:      svc.ListenPort,
		DestinationPort: svc.DestinationPort,
		Proxyprotocol:   svc.ProxyProtocol,
		HealthCheck: &schema.LoadBalancerServiceHealthCheck{
			Protocol: string(svc.HealthCheck.Protocol),
			Port:     svc.HealthCheck.Port,
			Interval: int(svc.HealthCheck.Interval / time.Second),
			Timeout:  int(svc.HealthCheck.Timeout / time.Second),
			Retries:  svc.HealthCheck.Retries,
		},
	}

	if svc.HealthCheck.Protocol == hetzner.HealthCheckHTTP {
		out.HealthCheck.HTTP = &schema.LoadBalancerServiceHealthCheckHTTP{Path: svc.HealthCheck.Path, StatusCodes: []string{"2??", "3??"}}
	}

	return out
}

// owned returns a balancer labelled for uid that already matches
// newSpec(uid) in everything but its targets.
func owned(uid string, targets ...schema.LoadBalancerTarget) *schema.LoadBalancer {
	return &schema.LoadBalancer{
		Name:             "web.shop",
		Labels:           map[string]string{hetzner.OwnerLabel: uid},
		LoadBalancerType: schema.LoadBalancerType{Name: "lb11"},
		Algorithm:        schema.LoadBalancerAlgorithm{Type: "least_connections"},
		Services:         []schema.LoadBalancerService{serviceSchema(tcpService(80, 30080))},
		Targets:          targets,
	}
}

func ipTargets(balancer *schema.LoadBalancer) []string {
	out := []string{}

	for _, target := range balancer.Targets {
		if target.Type == "ip" {
			out = append(out, target.IP.IP)
		}
	}

	slices.Sort(out)

	return out
}

func targetsOf(ips ...string) []schema.LoadBalancerTarget {
	out := make([]schema.LoadBalancerTarget, 0, len(ips))
	for _, ip := range ips {
		out = append(out, fakehcloud.IPTarget(ip))
	}

	return out
}

// requireClass stops the test unless err is of class. The classes are
// cockroachdb marks, which the standard errors.Is behind require.ErrorIs
// does not see.
func requireClass(t *testing.T, err error, class error) {
	t.Helper()

	require.True(t, errors.Is(err, class), "want an error of class %q, got %v", class, err)
}

func fault(method, pathSuffix, code string, status, times int) fakehcloud.Fault {
	return fakehcloud.Fault{Match: fakehcloud.Call(method, pathSuffix), Times: times, Status: status, Code: code}
}

var rateLimitHeaders = http.Header{
	"Ratelimit-Limit":     {"3600"},
	"Ratelimit-Remaining": {"0"},
	"Ratelimit-Reset":     {strconv.FormatInt(start.Add(time.Hour).Unix(), 10)},
}
