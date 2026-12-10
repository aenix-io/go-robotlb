package controller

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/cockroachdb/errors"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/aenix-io/go-robotlb/internal/annotations"
	"github.com/aenix-io/go-robotlb/internal/config"
	"github.com/aenix-io/go-robotlb/internal/hetzner"
	"github.com/aenix-io/go-robotlb/internal/memo"
	"github.com/aenix-io/go-robotlb/internal/ratelimit"
)

const (
	// Finalizer marks a Service whose balancer the controller manages.
	Finalizer = "robotlb/finalizer"
	// ClassRobotlb is the loadBalancerClass served besides the configured one.
	ClassRobotlb = "robotlb"

	// ReasonSyncFailed is the reason of the Warning event a failed reconcile
	// raises.
	ReasonSyncFailed = "SyncLoadBalancerFailed"
	// ReasonTargetsDropped is the reason of the Warning event for targets the
	// limit of the balancer type left out.
	ReasonTargetsDropped = "LoadBalancerTargetsDropped"
	// ReasonTargetsMissing is the reason of the Warning event for targets
	// Hetzner refused.
	ReasonTargetsMissing = "LoadBalancerTargetsMissing"
	// ReasonPortsNotExposed is the reason of the Warning event for ports the
	// balancer cannot listen on.
	ReasonPortsNotExposed = "LoadBalancerPortsNotExposed"
	// ReasonPrimaryIPsNotApplied is the reason of the Warning event for
	// wanted Primary IPs an existing balancer does not have.
	ReasonPrimaryIPsNotApplied = "LoadBalancerPrimaryIPsNotApplied"
	// ReasonCertificateFailed is the reason of the Warning event for a
	// managed certificate Hetzner cannot issue.
	ReasonCertificateFailed = "LoadBalancerCertificateFailed"
	// ReasonSettingIgnored is the reason of the Warning event for what a
	// service asks that its balancer does without.
	ReasonSettingIgnored = "LoadBalancerSettingIgnored"
	// ReasonCertificatePending is the reason of the Normal event that
	// announces a managed certificate waiting to be issued.
	ReasonCertificatePending = "LoadBalancerCertificatePending"
	// ReasonCertificateInUse is the reason of the Warning event for
	// managed certificates of the service kept because something else uses
	// them.
	ReasonCertificateInUse = "LoadBalancerCertificateInUse"
	// ActionReconcile is the action of every event the controller raises.
	ActionReconcile = "Reconcile"
	// MaxEventNote is the longest event note, in bytes, the events API takes.
	MaxEventNote = 1024

	conflictRetry = time.Second
	// reconcileTimeout bounds the Hetzner calls of a reconcile or release,
	// so a Hetzner action that never finishes fails it instead of holding a
	// worker. Five minutes leave room for the retries and action polls of
	// one reconcile, each request of which has a shorter timeout of its own.
	reconcileTimeout = 5 * time.Minute
	// wholeToken is the length from which redact replaces the token even
	// inside a longer word, where escaping such as %20 or \n can put it.
	wholeToken = 16
	// firstWait is how soon a service whose balancer refused some targets,
	// or whose managed certificate is not issued, is reconciled again; each
	// wait doubles while its condition lasts.
	firstWait = 30 * time.Second
)

// ServiceReconciler gives each LoadBalancer Service it serves a Hetzner
// Cloud balancer and releases the balancer when the Service goes.
type ServiceReconciler struct {
	Client    client.Client
	Balancers hetzner.Balancers
	Recorder  events.EventRecorder
	Config    *config.Config
	Memo      *memo.Memo
	// Metrics are the service gauges; nil keeps none.
	Metrics *ServiceMetrics
	// Now is the clock of the memo; nil is time.Now.
	Now func() time.Time
	// HetznerTimeout bounds the Hetzner calls of a reconcile or release;
	// zero is reconcileTimeout.
	HetznerTimeout time.Duration

	mu        sync.Mutex
	histories map[types.UID]*history
}

// history is what the reconciles of a service saw that the next ones
// need.
type history struct {
	// targetRetries and certificateRetries count the reconciles in a row
	// that left targets refused and the managed certificate not issued.
	targetRetries, certificateRetries int
	// warned holds, by reason, the Warning of each condition that lasts:
	// its note and when it was last raised.
	warned map[string]warning
	// announced are the managed domains whose pending certificate was
	// announced; empty once it is issued.
	announced string
	// failed is whether the certificate for failedDomains counts as
	// refused.
	failed        bool
	failedDomains string
}

type warning struct {
	note string
	at   time.Time
}

// errBalancerIgnoresRanges marks the error of a service that has a
// balancer and asks for source ranges.
var errBalancerIgnoresRanges = errors.New("the balancer ignores the source ranges")

// Reconcile releases the balancer of a Service the controller owns and no
// longer serves, and converges the balancer of a Service it serves.
func (r *ServiceReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var svc corev1.Service

	err := r.Client.Get(ctx, req.NamespacedName, &svc)
	if err != nil {
		return ctrl.Result{}, errors.Wrap(client.IgnoreNotFound(err), "failed to get the service")
	}

	owned := controllerutil.ContainsFinalizer(&svc, Finalizer)
	deleting := !svc.DeletionTimestamp.IsZero()
	serves := r.serves(&svc)

	var result ctrl.Result

	switch {
	case owned && (deleting || !serves):
		err = r.release(ctx, &svc)
	case serves && !deleting:
		result, err = r.reconcile(ctx, &svc)
	default:
		return ctrl.Result{}, nil
	}

	if err != nil {
		return r.failed(ctx, &svc, err)
	}

	return result, nil
}

// serves reports whether svc is a LoadBalancer of a class the controller
// serves.
func (r *ServiceReconciler) serves(svc *corev1.Service) bool {
	if svc.Spec.Type != corev1.ServiceTypeLoadBalancer {
		return false
	}

	if svc.Spec.LoadBalancerClass == nil {
		return r.Config.HandleUnclassed
	}

	class := *svc.Spec.LoadBalancerClass

	return class == r.Config.LBClass || class == ClassRobotlb
}

// failed turns the error of a reconcile into its outcome: a quick retry
// when a write lost its optimistic lock, a requeue after the pause when the
// rate limit is reached, and otherwise the error, which the workqueue backs
// off on. Every outcome but the quick retry raises one event and drops the
// memo record, since the balancer may have taken part of the change.
func (r *ServiceReconciler) failed(ctx context.Context, svc *corev1.Service, err error) (ctrl.Result, error) {
	if apierrors.IsConflict(err) {
		return ctrl.Result{RequeueAfter: conflictRetry}, nil
	}

	r.warn(svc, ReasonSyncFailed, r.note(svc, err))
	r.Memo.Forget(svc.UID)

	if pause, limited := hetzner.RetryAfter(err); limited {
		log.FromContext(ctx).Info("Hetzner Cloud rate limit reached", "pause", pause)

		return ctrl.Result{RequeueAfter: ratelimit.Spread(pause, svc.Namespace+"/"+svc.Name)}, nil
	}

	return ctrl.Result{}, errors.New(r.redact(err.Error()))
}

func (r *ServiceReconciler) warn(svc *corev1.Service, reason, note string) {
	r.event(svc, corev1.EventTypeWarning, reason, note)
}

// event raises an event about svc with note cut to the size the events API
// takes.
func (r *ServiceReconciler) event(svc *corev1.Service, eventType, reason, note string) {
	r.Recorder.Eventf(svc, nil, eventType, reason, ActionReconcile, "%s", truncate(note, MaxEventNote))
}

// note is the event note for err: the error and what the user can do
// about it.
func (r *ServiceReconciler) note(svc *corev1.Service, err error) string {
	note := r.redact(err.Error())

	switch {
	case errors.Is(err, hetzner.ErrForeignBalancer):
		note += "; set the " + annotations.Balancer + " annotation to give this service a balancer of another name"
	case errors.Is(err, hetzner.ErrUnrecognisedBalancer):
		note += "; if the balancer is this service's, label it " + hetzner.OwnerLabel + "=" + string(svc.UID) +
			", otherwise set the " + annotations.Balancer + " annotation to give this service another name"
	case errors.Is(err, hetzner.ErrBalancerUnrecognisableWithoutNodes):
		note += "; it is recognised once the service has a target node"
	case errors.Is(err, errBalancerIgnoresRanges):
		note += "; the load balancer the service has ignores the ranges and is no longer updated until they are removed"
	}

	return note
}

// redact replaces a token of wholeToken characters or more wherever it
// occurs. A shorter one is replaced only where no ASCII letter or digit
// stands right before or after it, so that it never changes another word.
func (r *ServiceReconciler) redact(text string) string {
	token := string(r.Config.HCloudToken)

	switch {
	case token == "":
		return text
	case len(token) >= wholeToken:
		return strings.ReplaceAll(text, token, "[redacted]")
	}

	var redacted strings.Builder

	for start := 0; ; {
		found := strings.Index(text[start:], token)
		if found < 0 {
			redacted.WriteString(text[start:])

			return redacted.String()
		}

		at, end := start+found, start+found+len(token)
		redacted.WriteString(text[start:at])

		if at > 0 && isAlphanumeric(text[at-1]) || end < len(text) && isAlphanumeric(text[end]) {
			redacted.WriteString(token)
		} else {
			redacted.WriteString("[redacted]")
		}

		start = end
	}
}

func isAlphanumeric(b byte) bool {
	return '0' <= b && b <= '9' || 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z'
}

// truncate cuts text to at most limit bytes without splitting a character.
func truncate(text string, limit int) string {
	if len(text) <= limit {
		return text
	}

	cut := limit
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}

	return text[:cut]
}

// historyOf returns the history of the service with uid; the caller holds
// mu.
func (r *ServiceReconciler) historyOf(uid types.UID) *history {
	if r.histories == nil {
		r.histories = map[types.UID]*history{}
	}

	seen, ok := r.histories[uid]
	if !ok {
		seen = &history{warned: map[string]warning{}}
		r.histories[uid] = seen
	}

	return seen
}

// retry records a reconcile of the service seen describes and returns how
// soon to try again. Refused targets and a certificate not issued each
// back off on their own, from 30 seconds doubled for every reconcile in a
// row they lasted, at most the resync interval, which a target or
// certificate Hetzner refuses for good would otherwise turn into a request
// every 30 seconds; the sooner wait wins.
func (r *ServiceReconciler) retry(seen *history, result *hetzner.Result) time.Duration {
	wait := r.Config.ResyncInterval

	if result.TargetsRefused > 0 {
		wait = min(wait, r.backoff(seen.targetRetries))
		seen.targetRetries++
	} else {
		seen.targetRetries = 0
	}

	if result.CertificatePending {
		wait = min(wait, r.backoff(seen.certificateRetries))
		seen.certificateRetries++
	} else {
		seen.certificateRetries = 0
	}

	return wait
}

// due returns, by reason, the Warnings to raise at now for notes: a note
// that differs from the last one of its reason, or one whose last Warning
// is a resync interval old. An empty note ends its condition, so the next
// one is new; a reason notes lacks keeps what it had.
func (seen *history) due(notes map[string]string, now time.Time, interval time.Duration) map[string]string {
	raise := map[string]string{}

	for reason, note := range notes {
		last, warned := seen.warned[reason]

		switch {
		case note == "":
			delete(seen.warned, reason)
		case warned && last.note == note && now.Sub(last.at) < interval:
		default:
			seen.warned[reason] = warning{note: note, at: now}
			raise[reason] = note
		}
	}

	return raise
}

// warnDue raises the Warnings of notes that due lets through at now.
func (r *ServiceReconciler) warnDue(svc *corev1.Service, notes map[string]string, now time.Time) {
	r.mu.Lock()
	raise := r.historyOf(svc.UID).due(notes, now, r.Config.ResyncInterval)
	r.mu.Unlock()

	for _, reason := range slices.Sorted(maps.Keys(raise)) {
		r.warn(svc, reason, raise[reason])
	}
}

// announce reports whether the pending managed certificate for domains is
// to be announced: once, unless it failed first, and again for other
// domains or after it was issued.
func (seen *history) announce(result *hetzner.Result, domains string) bool {
	if !result.CertificatePending {
		seen.announced = ""

		return false
	}

	announce := result.CertificateFailed == "" && seen.announced != domains
	seen.announced = domains

	return announce
}

// refused reports whether the managed certificate for domains counts as
// refused: from a refusal until it is issued or the domains change, a retry
// pending after the refusal included.
func (seen *history) refused(result *hetzner.Result, domains string) bool {
	switch {
	case result.CertificateFailed != "":
		seen.failed, seen.failedDomains = true, domains
	case !result.CertificatePending || seen.failedDomains != domains:
		seen.failed = false
	}

	return seen.failed
}

// backoff is 30 seconds doubled for each of the retries before, at most the
// resync interval.
func (r *ServiceReconciler) backoff(retries int) time.Duration {
	wait := firstWait
	for range retries {
		if wait >= r.Config.ResyncInterval {
			break
		}

		wait *= 2
	}

	return min(wait, r.Config.ResyncInterval)
}

func (r *ServiceReconciler) forget(uid types.UID) {
	r.mu.Lock()
	defer r.mu.Unlock()

	delete(r.histories, uid)
}

// hetznerContext returns ctx bounded by the deadline of the Hetzner calls
// of one reconcile or release; the API writes around them are not.
func (r *ServiceReconciler) hetznerContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, cmp.Or(r.HetznerTimeout, reconcileTimeout))
}

func (r *ServiceReconciler) now() time.Time {
	if r.Now == nil {
		return time.Now()
	}

	return r.Now()
}

// SetupWithManager registers the reconciler with mgr: it watches Services,
// and Nodes and EndpointSlices for the Services they affect.
func (r *ServiceReconciler) SetupWithManager(mgr ctrl.Manager) error {
	err := ctrl.NewControllerManagedBy(mgr).
		For(&corev1.Service{}).
		Watches(&corev1.Node{}, handler.EnqueueRequestsFromMapFunc(r.RequestsForNode),
			builder.WithPredicates(NodePredicate())).
		Watches(&discoveryv1.EndpointSlice{}, handler.EnqueueRequestsFromMapFunc(r.RequestsForSlice),
			builder.WithPredicates(SlicePredicate())).
		WithOptions(controller.Options{
			MaxConcurrentReconciles: r.Config.MaxConcurrentReconciles,
			RateLimiter:             RateLimiter(),
		}).
		Complete(r)

	return errors.Wrap(err, "failed to set up the service controller")
}
