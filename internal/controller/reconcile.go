package controller

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/cockroachdb/errors"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/util/sets"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/aenix-io/go-robotlb/internal/annotations"
	"github.com/aenix-io/go-robotlb/internal/hetzner"
	"github.com/aenix-io/go-robotlb/internal/memo"
	"github.com/aenix-io/go-robotlb/internal/naming"
	"github.com/aenix-io/go-robotlb/internal/targets"
)

// reconcile converges the balancer of svc, which the controller serves.
func (r *ServiceReconciler) reconcile(ctx context.Context, svc *corev1.Service) (ctrl.Result, error) {
	settings, paused, err := r.settings(ctx, svc)
	if err != nil || paused {
		return ctrl.Result{}, err
	}

	if len(settings.Listeners) == 0 {
		return ctrl.Result{}, errors.Errorf("no port can be exposed: %s", describePorts(settings.PortErrors))
	}

	ips, err := r.targetIPs(ctx, svc, settings)
	if err != nil {
		return ctrl.Result{}, err
	}

	fingerprint := memo.Fingerprint(svc, ips, settings.Listeners)
	now := r.now()

	if remaining, unchanged := r.Memo.Unchanged(svc.UID, fingerprint, now); unchanged {
		return ctrl.Result{RequeueAfter: remaining}, nil
	}

	hetznerCtx, cancel := r.hetznerContext(ctx)
	result, err := r.Balancers.Reconcile(hetznerCtx, r.spec(svc, settings, ips))

	cancel()

	settings.PortErrors = append(settings.PortErrors, leftOut(svc, &result, err != nil)...)

	if err != nil {
		var statusErr error

		// A later step failed after the balancer was found or created, so
		// its address is published all the same, if it has one.
		if len(r.ingress(svc, settings, result.Balancer)) > 0 {
			statusErr = r.writeStatus(ctx, svc, settings, &result)
		}

		reconcileErr := errors.Mark(errors.Wrap(err, "failed to reconcile the load balancer"), errHetznerReconcile)

		return ctrl.Result{}, errors.Join(reconcileErr, statusErr)
	}

	err = r.writeStatus(ctx, svc, settings, &result)
	if err != nil {
		return ctrl.Result{}, err
	}

	requeue, failed := r.report(svc, settings, &result, now)
	r.Metrics.observe(svc.UID, &result, failed)

	// Nothing in the cluster changes when Hetzner issues the certificate, so
	// no reconcile may be skipped until it has; an earlier record would skip
	// a revert to what it applied.
	if result.CertificatePending {
		r.Memo.Forget(svc.UID)
	} else {
		r.Memo.Record(svc.UID, fingerprint, now, requeue)
	}

	log.FromContext(ctx).Info("load balancer reconciled", "balancer", result.Balancer.Name, "targets", len(ips))

	return ctrl.Result{RequeueAfter: requeue}, nil
}

// report raises the events for what the balancer of svc could not do. It
// returns how soon to reconcile svc again, after the resync interval or
// sooner while targets are missing or the managed certificate is not
// issued, and whether the issuance of that certificate counts as failed.
func (r *ServiceReconciler) report(svc *corev1.Service, settings *annotations.Settings, result *hetzner.Result, now time.Time) (time.Duration, bool) {
	// The same domains in any order are one certificate (M-L9).
	domains := strings.Join(slices.Compact(slices.Sorted(slices.Values(settings.HTTP.ManagedCertificateDomains))), ", ")

	r.mu.Lock()
	seen := r.historyOf(svc.UID)
	seen.conflictRetries = 0
	wait := r.retry(seen, result)
	announce := seen.announce(result, domains)
	failed := seen.refused(result, domains)
	r.mu.Unlock()

	r.warnDue(svc, r.conditions(settings, result, domains), now)

	if announce {
		r.event(svc, corev1.EventTypeNormal, ReasonCertificatePending,
			"the managed certificate for "+domains+" is pending; the https listeners that need it wait until Hetzner issues it")
	}

	return wait, failed
}

// conditions returns, by reason, the note of each Warning about a
// condition that lasts, empty for one that does not hold. A managed
// certificate that is pending again after a failure is left out: that
// failure still holds.
func (r *ServiceReconciler) conditions(settings *annotations.Settings, result *hetzner.Result, domains string) map[string]string {
	notes := map[string]string{
		ReasonSettingIgnored:       strings.Join(settings.Warnings, "; "),
		ReasonPrimaryIPsNotApplied: "",
		ReasonTargetsDropped:       "",
		ReasonTargetsMissing:       "",
		ReasonCertificateInUse:     "",
		ReasonCertificateFailed:    "",
	}

	if len(result.PrimaryIPsNotApplied) > 0 {
		notes[ReasonPrimaryIPsNotApplied] = "Primary IPs the load balancer does not have: " + strings.Join(result.PrimaryIPsNotApplied, ", ") +
			"; a load balancer takes Primary IPs only when it is created"
	}

	if result.TargetsDropped > 0 {
		notes[ReasonTargetsDropped] = fmt.Sprintf("targets left out: %d, a balancer of type %s takes no more", result.TargetsDropped, settings.Type)
	}

	if result.TargetsRefused > 0 {
		notes[ReasonTargetsMissing] = fmt.Sprintf("targets the load balancer refused: %d; they are retried until it takes them, and the controller log says why", result.TargetsRefused)
	}

	if len(result.CertificatesInUse) > 0 {
		notes[ReasonCertificateInUse] = "managed certificates kept while something else uses them: " + describeInUse(result.CertificatesInUse)
	}

	switch {
	case result.CertificateFailed != "":
		notes[ReasonCertificateFailed] = "the managed certificate for " + domains + " cannot be issued: " + result.CertificateFailed +
			"; it is retried until it is"
	case result.CertificatePending:
		delete(notes, ReasonCertificateFailed)
	}

	return notes
}

// describeInUse names each certificate with the users Hetzner lists.
func describeInUse(certificates []hetzner.CertificateInUse) string {
	described := make([]string, 0, len(certificates))

	for _, certificate := range certificates {
		if len(certificate.UsedBy) == 0 {
			described = append(described, certificate.Name)

			continue
		}

		described = append(described, certificate.Name+" (used by "+strings.Join(certificate.UsedBy, ", ")+")")
	}

	return strings.Join(described, ", ")
}

// settings parses the annotations of svc and adds the finalizer, unless
// svc is paused: a paused svc gets no finalizer and loses its memo record,
// since its balancer may be changed by hand meanwhile.
func (r *ServiceReconciler) settings(ctx context.Context, svc *corev1.Service) (*annotations.Settings, bool, error) {
	settings, err := annotations.Parse(svc, r.Config)
	if err == nil && settings.Paused {
		r.Memo.Forget(svc.UID)
		r.Metrics.observePaused(svc)

		return nil, true, nil
	}

	// The finalizer goes on before any balancer exists, so none outlives
	// its service unreleased.
	if !controllerutil.ContainsFinalizer(svc, Finalizer) {
		finalizerErr := r.patchFinalizers(ctx, svc, func() { controllerutil.AddFinalizer(svc, Finalizer) })
		if finalizerErr != nil {
			return nil, false, finalizerErr
		}
	}

	// A published address is what tells a service that has a balancer from
	// one the finalizer went on before its balancer was created.
	if len(svc.Status.LoadBalancer.Ingress) > 0 && errors.Is(err, annotations.ErrSourceRangesUnsupported) {
		err = errors.Mark(err, errBalancerIgnoresRanges)
	}

	return settings, false, errors.Wrap(err, "failed to read the service settings")
}

func (r *ServiceReconciler) spec(svc *corev1.Service, settings *annotations.Settings, ips []string) *hetzner.Spec {
	name, legacyName := naming.For(settings.Name, r.Config.ClusterName, svc.Name, svc.Namespace)

	return &hetzner.Spec{
		ServiceUID:                string(svc.UID),
		Name:                      name,
		LegacyName:                legacyName,
		Location:                  settings.Location,
		Type:                      settings.Type,
		Algorithm:                 settings.Algorithm,
		PublicInterface:           settings.PublicInterface,
		Network:                   settings.Network,
		PrivateIP:                 settings.PrivateIP,
		PrimaryIPv4:               settings.PrimaryIPv4,
		PrimaryIPv6:               settings.PrimaryIPv6,
		IPv4RDNS:                  settings.IPv4RDNS,
		IPv6RDNS:                  settings.IPv6RDNS,
		ManagedCertificateDomains: settings.HTTP.ManagedCertificateDomains,
		Services:                  settings.Listeners,
		Targets:                   ips,
	}
}

// targetIPs returns the addresses of the nodes svc targets, unplanned: the
// Hetzner layer sorts and cuts them to the limit of the balancer type.
func (r *ServiceReconciler) targetIPs(ctx context.Context, svc *corev1.Service, settings *annotations.Settings) ([]string, error) {
	var nodes corev1.NodeList

	err := r.Client.List(ctx, &nodes)
	if err != nil {
		return nil, errors.Wrap(err, "failed to list the nodes")
	}

	var endpointNodes sets.Set[string]

	if settings.Mode == targets.ModeLocal {
		var endpointSlices discoveryv1.EndpointSliceList

		err = r.Client.List(ctx, &endpointSlices, client.InNamespace(svc.Namespace),
			client.MatchingLabels{discoveryv1.LabelServiceName: svc.Name})
		if err != nil {
			return nil, errors.Wrap(err, "failed to list the endpoint slices")
		}

		endpointNodes = sets.New[string]()
		for i := range endpointSlices.Items {
			endpointNodes = endpointNodes.Union(targets.SliceNodes(&endpointSlices.Items[i]))
		}
	}

	selected := targets.Select(nodes.Items, settings.Mode, endpointNodes, settings.Selector)

	return targets.Addresses(selected, settings.Private()), nil
}

// leftOut returns the status of each port of svc the balancer type has no
// place for. A reconcile that failed may not have added a port that has a
// place now, so a port the status of svc names stays among them.
func leftOut(svc *corev1.Service, result *hetzner.Result, failed bool) []corev1.PortStatus {
	var ports []corev1.PortStatus

	for _, port := range svc.Spec.Ports {
		tcp := port.Protocol == corev1.ProtocolTCP || port.Protocol == ""
		if !tcp || port.NodePort == 0 {
			continue
		}

		if slices.Contains(result.ServicesDropped, int(port.Port)) || failed && wasLeftOut(svc, port.Port) {
			ports = append(ports, corev1.PortStatus{Port: port.Port, Protocol: corev1.ProtocolTCP, Error: new(annotations.PortErrorTypeLimit)})
		}
	}

	return ports
}

// wasLeftOut reports whether the status of svc says that the balancer type
// has no place for port.
func wasLeftOut(svc *corev1.Service, port int32) bool {
	return slices.ContainsFunc(svc.Status.LoadBalancer.Ingress, func(ingress corev1.LoadBalancerIngress) bool {
		return slices.ContainsFunc(ingress.Ports, func(status corev1.PortStatus) bool {
			return status.Port == port && status.Error != nil && *status.Error == annotations.PortErrorTypeLimit
		})
	})
}

// limitNote says what to do about the ports the balancer type has no place
// for, and is empty without any. It goes before the list of ports, which
// may be longer than a note.
func limitNote(settings *annotations.Settings, result *hetzner.Result) string {
	if len(result.ServicesDropped) == 0 {
		return ""
	}

	return fmt.Sprintf("the service has %d ports that need a place and a balancer of type %s holds %d: use fewer ports, or a larger type through %s or --default-lb-type; ",
		result.MaxServices+len(result.ServicesDropped), settings.Type, result.MaxServices, annotations.BalancerType)
}

// writeStatus writes the balancer's addresses and the state of every port
// to the status of svc, unless the status already says so.
func (r *ServiceReconciler) writeStatus(ctx context.Context, svc *corev1.Service, settings *annotations.Settings, result *hetzner.Result) error {
	want := corev1.LoadBalancerStatus{Ingress: r.ingress(svc, settings, result.Balancer)}
	if equality.Semantic.DeepEqual(svc.Status.LoadBalancer, want) {
		return nil
	}

	base := svc.DeepCopy()
	svc.Status.LoadBalancer = want

	err := r.Client.Status().Patch(ctx, svc, client.MergeFrom(base))
	if err != nil {
		return errors.Mark(errors.Wrap(err, "failed to write the service status"), errStatusWrite)
	}

	if len(settings.PortErrors) > 0 {
		r.warn(svc, ReasonPortsNotExposed, limitNote(settings, result)+"the load balancer does not expose "+describePorts(settings.PortErrors))
	}

	return nil
}

func (r *ServiceReconciler) ingress(svc *corev1.Service, settings *annotations.Settings, balancer hetzner.Balancer) []corev1.LoadBalancerIngress {
	var addresses []string

	switch {
	case !settings.PublicInterface:
		addresses = []string{balancer.PrivateIP}
	case r.Config.IPv6Ingress:
		addresses = []string{balancer.IPv4, balancer.IPv6}
	default:
		addresses = []string{balancer.IPv4}
	}

	var ingress []corev1.LoadBalancerIngress

	for _, address := range addresses {
		if address == "" {
			continue
		}

		ingress = append(ingress, corev1.LoadBalancerIngress{
			IP:     address,
			IPMode: new(settings.IPMode),
			Ports:  portStatuses(svc, settings.PortErrors),
		})
	}

	return ingress
}

// portStatuses lists every port of svc, with the error of each port the
// balancer does not expose.
func portStatuses(svc *corev1.Service, portErrors []corev1.PortStatus) []corev1.PortStatus {
	statuses := make([]corev1.PortStatus, 0, len(svc.Spec.Ports))

	for _, port := range svc.Spec.Ports {
		status := corev1.PortStatus{Port: port.Port, Protocol: port.Protocol}
		if status.Protocol == "" {
			status.Protocol = corev1.ProtocolTCP
		}

		for _, failed := range portErrors {
			if failed.Port == status.Port && failed.Protocol == status.Protocol {
				status.Error = failed.Error
			}
		}

		statuses = append(statuses, status)
	}

	return statuses
}

func describePorts(ports []corev1.PortStatus) string {
	described := make([]string, 0, len(ports))

	for _, port := range ports {
		reason := ""
		if port.Error != nil {
			reason = " (" + *port.Error + ")"
		}

		described = append(described, fmt.Sprintf("port %d/%s%s", port.Port, port.Protocol, reason))
	}

	return strings.Join(described, ", ")
}

// release deletes the balancers of svc and gives the service up.
func (r *ServiceReconciler) release(ctx context.Context, svc *corev1.Service) error {
	hetznerCtx, cancel := r.hetznerContext(ctx)
	result, err := r.Balancers.Release(hetznerCtx, string(svc.UID), func(addresses []string) error {
		return r.clearIngress(ctx, svc, addresses)
	})

	cancel()

	if err != nil {
		return errors.Wrap(err, "failed to release the load balancer")
	}

	r.Memo.Forget(svc.UID)
	r.Metrics.forget(svc.UID)

	if len(result.CertificatesInUse) > 0 {
		r.warnDue(svc, map[string]string{ReasonCertificateInUse: "managed certificates left in the project because something else uses them: " +
			describeInUse(result.CertificatesInUse) + "; delete them by hand if no one needs them"}, r.now())
	}

	err = r.patchFinalizers(ctx, svc, func() { controllerutil.RemoveFinalizer(svc, Finalizer) })
	if err != nil {
		return errors.Mark(err, errReleaseFinalizer)
	}

	// The history goes only now: a retry of the patch must not warn again.
	r.forget(svc.UID)

	log.FromContext(ctx).Info("load balancer released")

	return nil
}

// clearIngress removes from the status of svc the entries that hold one of
// addresses, unless svc is being deleted: its status goes with it. Entries
// of another controller stay, and the optimistic lock keeps one it writes
// meanwhile.
func (r *ServiceReconciler) clearIngress(ctx context.Context, svc *corev1.Service, addresses []string) error {
	ingress := svc.Status.LoadBalancer.Ingress
	kept := slices.DeleteFunc(slices.Clone(ingress), func(entry corev1.LoadBalancerIngress) bool {
		return slices.Contains(addresses, entry.IP)
	})

	if !svc.DeletionTimestamp.IsZero() || len(kept) == len(ingress) {
		return nil
	}

	base := svc.DeepCopy()
	svc.Status.LoadBalancer.Ingress = kept

	err := r.Client.Status().Patch(ctx, svc, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}))

	return errors.Mark(errors.Wrap(err, "failed to clear the service status"), errStatusWrite)
}

// patchFinalizers applies change to the finalizers of svc under an
// optimistic lock, so a concurrent change of the list is never overwritten.
func (r *ServiceReconciler) patchFinalizers(ctx context.Context, svc *corev1.Service, change func()) error {
	base := svc.DeepCopy()

	change()

	err := r.Client.Patch(ctx, svc, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}))

	return errors.Wrap(err, "failed to update the finalizers")
}
