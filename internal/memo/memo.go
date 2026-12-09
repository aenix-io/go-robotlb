// Package memo remembers what the last successful reconcile of each service
// acted on, so that an unchanged service costs no Hetzner request until its
// next resync.
package memo

import (
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/aenix-io/go-robotlb/internal/hetzner"
)

// Memo maps a service UID to the fingerprint of its last successful
// reconcile and the time that record stays valid. The zero Memo is empty
// and ready to use; a Memo is safe for concurrent use.
type Memo struct{}

// Fingerprint digests everything a reconcile of svc acts on: its spec, its
// robotlb/* annotations except robotlb/balancer and robotlb/lb-location,
// which matter only to create or adopt a balancer, the target IPs in any order
// and the listeners. Status and other metadata do not count.
//
//nolint:revive // the stub keeps the parameter names its implementation documents and uses
func Fingerprint(svc *corev1.Service, targetIPs []string, listeners []hetzner.Service) string {
	return ""
}

// Unchanged reports whether a reconcile of the service with uid may be
// skipped at now: its record has fingerprint and has not expired. The
// duration is how long the record stays valid.
//
//nolint:revive // the stub keeps the parameter names its implementation documents and uses
func (m *Memo) Unchanged(uid types.UID, fingerprint string, now time.Time) (time.Duration, bool) {
	return 0, false
}

// Record remembers that the service with uid was reconciled at now with
// fingerprint, valid for validFor; it replaces any earlier record.
//
//nolint:revive // the stub keeps the parameter names its implementation documents and uses
func (m *Memo) Record(uid types.UID, fingerprint string, now time.Time, validFor time.Duration) {}

// Forget drops the record of the service with uid.
//
//nolint:revive // the stub keeps the parameter names its implementation documents and uses
func (m *Memo) Forget(uid types.UID) {}
