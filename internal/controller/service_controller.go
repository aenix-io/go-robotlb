package controller

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/cockroachdb/errors"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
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
	"github.com/aenix-io/go-robotlb/internal/logging"
	"github.com/aenix-io/go-robotlb/internal/memo"
	"github.com/aenix-io/go-robotlb/internal/ratelimit"
)

const (
	// Finalizer marks a Service whose balancer the controller manages.
	Finalizer = "robotlb/finalizer"
	// ClassRobotlb is the loadBalancerClass served besides the configured one.
	ClassRobotlb = "robotlb"
	// LabelServiceProxyName names the service proxy that serves a Service in
	// place of the cluster's default one, which skips a Service with the label.
	LabelServiceProxyName = "service.kubernetes.io/service-proxy-name"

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
	// MaxEventNote is the longest note, in bytes, of an event the controller
	// raises (M-K1).
	MaxEventNote = 1024

	conflictRetry = time.Second
	// reconcileTimeout bounds the Hetzner calls of a reconcile or release,
	// so a Hetzner action that never finishes fails it instead of holding a
	// worker. Five minutes leave room for the retries and action polls of
	// one reconcile, each request of which has a shorter timeout of its own.
	reconcileTimeout = 5 * time.Minute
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
	Recorder  record.EventRecorder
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
	namesMu   sync.Mutex
	names     map[types.NamespacedName]types.UID
}

// history is what the reconciles of a service saw that the next ones
// need.
type history struct {
	// targetRetries and certificateRetries count the reconciles in a row
	// that left targets refused and the managed certificate not issued.
	targetRetries, certificateRetries int
	// conflictRetries counts the sole conflicts on a status write, or on the
	// finalizer removal of a release, since the last success; a rate-limited
	// attempt does not count.
	conflictRetries int
	// warned holds, by reason, the Warning of each condition that lasts:
	// its note and when it was last raised.
	warned map[string]warning
	// announced are the managed domains whose pending certificate was
	// announced; empty once it is issued.
	announced string
	// failed is whether the issuance of the certificate for failedDomains
	// counts as failed.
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

var errStatusWrite = errors.New("service status write")

var errHetznerReconcile = errors.New("hetzner reconcile failed")

// errReleaseFinalizer marks the finalizer removal of a release, whose
// conflict backs off like a status write conflict: each retry runs the
// release at Hetzner again.
var errReleaseFinalizer = errors.New("release finalizer removal")

// Reconcile releases the balancer of a Service the controller owns and no
// longer serves, and converges the balancer of a Service it serves.
func (r *ServiceReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var svc corev1.Service

	err := r.Client.Get(ctx, req.NamespacedName, &svc)
	if err != nil {
		if apierrors.IsNotFound(err) {
			r.forgetState(req.NamespacedName)
		}

		return ctrl.Result{}, errors.Wrap(client.IgnoreNotFound(err), "failed to get the service")
	}

	owned := controllerutil.ContainsFinalizer(&svc, Finalizer)
	deleting := !svc.DeletionTimestamp.IsZero()
	serves := r.serves(&svc)

	var result ctrl.Result

	switch {
	case owned && (deleting || !serves):
		r.rememberUID(&svc)
		err = r.release(ctx, &svc)
	case serves && !deleting:
		r.rememberUID(&svc)
		result, err = r.reconcile(ctx, &svc)
	default:
		r.forgetState(req.NamespacedName)

		return ctrl.Result{}, nil
	}

	if err != nil {
		return r.failed(ctx, &svc, err)
	}

	return result, nil
}

// serves reports whether svc is a LoadBalancer of a class the controller
// serves whose node ports the configured service proxy opens.
func (r *ServiceReconciler) serves(svc *corev1.Service) bool {
	if svc.Spec.Type != corev1.ServiceTypeLoadBalancer || !r.proxyServes(svc) {
		return false
	}

	if svc.Spec.LoadBalancerClass == nil {
		return r.Config.HandleUnclassed
	}

	class := *svc.Spec.LoadBalancerClass

	return class == r.Config.LBClass || class == ClassRobotlb
}

// proxyServes reports whether the configured service proxy handles svc. Without
// a name it is kube-proxy's rule: the label excludes a Service by being
// there, even empty.
func (r *ServiceReconciler) proxyServes(svc *corev1.Service) bool {
	name, labelled := svc.Labels[LabelServiceProxyName]
	if r.Config.ServiceProxyName == "" {
		return !labelled
	}

	return name == r.Config.ServiceProxyName
}

// failed turns the error of a reconcile or release into its outcome: a
// requeue after the rate-limit pause, an exponentially backed-off retry
// after a sole conflict on a status write or on the finalizer removal of a
// release, a quick retry after a sole conflict on adding the finalizer, and
// otherwise the error, which the workqueue backs off on. The pause is checked first so a
// conflicting status write can neither shorten it nor suppress its event.
// Every outcome drops the memo record, since the balancer may have taken
// part of the change; sole conflict retries without a rate-limit error raise
// no event.
func (r *ServiceReconciler) failed(ctx context.Context, svc *corev1.Service, err error) (ctrl.Result, error) {
	r.Memo.Forget(svc.UID)

	if pause, limited := hetzner.RetryAfter(err); limited {
		r.warn(svc, ReasonSyncFailed, r.note(svc, err))
		log.FromContext(ctx).Info("Hetzner Cloud rate limit reached", "pause", pause)

		return ctrl.Result{RequeueAfter: ratelimit.Spread(pause, svc.Namespace+"/"+svc.Name)}, nil
	}

	if apierrors.IsConflict(err) && !errors.Is(err, errHetznerReconcile) {
		if !errors.Is(err, errStatusWrite) && !errors.Is(err, errReleaseFinalizer) {
			return ctrl.Result{RequeueAfter: conflictRetry}, nil
		}

		r.mu.Lock()
		seen := r.historyOf(svc.UID)
		wait := backoff(seen.conflictRetries, conflictRetry, lastRetry)
		seen.conflictRetries++
		r.mu.Unlock()
		r.Metrics.conflict(svc.UID)

		return ctrl.Result{RequeueAfter: wait}, nil
	}

	r.warn(svc, ReasonSyncFailed, r.note(svc, err))

	return ctrl.Result{}, errors.New(r.redact(err.Error()))
}

func (r *ServiceReconciler) warn(svc *corev1.Service, reason, note string) {
	r.event(svc, corev1.EventTypeWarning, reason, note)
}

// event raises an event about svc with note redacted, then cut to
// MaxEventNote bytes, so a cut never leaves part of the token.
func (r *ServiceReconciler) event(svc *corev1.Service, eventType, reason, note string) {
	r.Recorder.Eventf(svc, eventType, reason, "%s", truncate(r.redact(note), MaxEventNote))
}

// note is the event note for err: the error and what the user can do
// about it.
func (r *ServiceReconciler) note(svc *corev1.Service, err error) string {
	note := err.Error()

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

// redact replaces the token in text by the rule every output follows.
func (r *ServiceReconciler) redact(text string) string {
	return logging.Redact(string(r.Config.HCloudToken), text)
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
		wait = min(wait, backoff(seen.targetRetries, firstWait, r.Config.ResyncInterval))
		seen.targetRetries++
	} else {
		seen.targetRetries = 0
	}

	if result.CertificatePending {
		wait = min(wait, backoff(seen.certificateRetries, firstWait, r.Config.ResyncInterval))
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

// refused reports whether the issuance of the managed certificate for
// domains counts as failed: from a failure or refusal until it is issued or
// the domains change, a retry pending after it included.
func (seen *history) refused(result *hetzner.Result, domains string) bool {
	switch {
	case result.CertificateFailed != "":
		seen.failed, seen.failedDomains = true, domains
	case !result.CertificatePending || seen.failedDomains != domains:
		seen.failed = false
	}

	return seen.failed
}

// backoff is first doubled for each of the retries before, at most last.
func backoff(retries int, first, last time.Duration) time.Duration {
	wait := first
	for range retries {
		if wait >= last {
			break
		}

		wait *= 2
	}

	return min(wait, last)
}

// rememberUID indexes svc by name and drops the previous UID's state when
// the name was recreated.
func (r *ServiceReconciler) rememberUID(svc *corev1.Service) {
	name := client.ObjectKeyFromObject(svc)

	r.namesMu.Lock()
	defer r.namesMu.Unlock()

	if previous, found := r.names[name]; found && previous != svc.UID {
		r.forgetUID(previous)
	}

	if r.names == nil {
		r.names = map[types.NamespacedName]types.UID{}
	}

	r.names[name] = svc.UID
}

// forgetState drops all per-service state associated with name.
func (r *ServiceReconciler) forgetState(name types.NamespacedName) {
	r.namesMu.Lock()
	defer r.namesMu.Unlock()

	uid, found := r.names[name]
	if !found {
		return
	}

	r.forgetUID(uid)
	delete(r.names, name)
}

func (r *ServiceReconciler) forgetUID(uid types.UID) {
	r.Memo.Forget(uid)
	r.forget(uid)
	r.Metrics.forget(uid)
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
