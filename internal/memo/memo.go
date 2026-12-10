// Package memo remembers what the last successful reconcile of each service
// acted on, so that an unchanged service costs no Hetzner request until its
// record expires: at the resync, or sooner when the reconcile asked for an
// earlier retry.
//
// The fingerprint ignores finalizers and the deletion timestamp, so the
// caller must handle a service's deletion before it consults the memo, and
// must Forget a service when it releases it or fails to reconcile it. It
// may leave out only annotations that no reconcile of an existing balancer
// reads: a change to one it leaves out waits for the record to expire.
package memo

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cockroachdb/errors"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/aenix-io/go-robotlb/internal/annotations"
	"github.com/aenix-io/go-robotlb/internal/hetzner"
)

// Memo maps a service UID to the fingerprint of its last successful
// reconcile and the time that record stays valid. The zero Memo is empty
// and ready to use; a Memo is safe for concurrent use.
type Memo struct {
	mu      sync.Mutex
	records map[types.UID]record
}

type record struct {
	fingerprint string
	validUntil  time.Time
}

// Fingerprint digests everything a reconcile of svc acts on: its spec, its
// robotlb/* annotations except robotlb/balancer and robotlb/lb-location,
// which matter only to create or adopt a balancer, the target IPs in any order
// and the listeners. Status and other metadata do not count. It panics on a
// service the API server could not have stored.
func Fingerprint(svc *corev1.Service, targetIPs []string, listeners []hetzner.Service) string {
	relevant := map[string]string{}

	for key, value := range svc.Annotations {
		if strings.HasPrefix(key, annotations.Prefix) && key != annotations.Balancer && key != annotations.Location {
			relevant[key] = value
		}
	}

	// Deterministic sorts map keys, so equal inputs encode equally. The API
	// server stores annotation values that are not valid UTF-8 when they come
	// over protobuf; they encode with U+FFFD in place of the bad bytes.
	encoded, err := json.Marshal(struct {
		Spec        corev1.ServiceSpec `json:"spec"`
		Annotations map[string]string  `json:"annotations"`
		Targets     []string           `json:"targets"`
		Listeners   []hetzner.Service  `json:"listeners"`
	}{svc.Spec, relevant, slices.Sorted(slices.Values(targetIPs)), listeners},
		json.Deterministic(true), jsontext.AllowInvalidUTF8(true), json.WithMarshalers(json.MarshalFunc(nanoseconds)))
	if err != nil {
		// A service the API server stored always encodes. Dropping the error
		// would give every service that does not the same digest, and the
		// memo would skip reconciles they need.
		panic(errors.Wrap(err, "failed to encode the service fingerprint"))
	}

	digest := sha256.Sum256(encoded)

	return hex.EncodeToString(digest[:])
}

// nanoseconds encodes a duration, which json/v2 has no default form for.
func nanoseconds(d time.Duration) ([]byte, error) {
	return strconv.AppendInt(nil, int64(d), 10), nil
}

// Unchanged reports whether a reconcile of the service with uid may be
// skipped at now: its record has fingerprint and has not expired. The
// duration is how long the record stays valid.
func (m *Memo) Unchanged(uid types.UID, fingerprint string, now time.Time) (time.Duration, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	rec, ok := m.records[uid]
	if !ok || rec.fingerprint != fingerprint || !now.Before(rec.validUntil) {
		return 0, false
	}

	return rec.validUntil.Sub(now), true
}

// Record remembers that the service with uid was reconciled at now with
// fingerprint, valid for validFor; it replaces any earlier record.
func (m *Memo) Record(uid types.UID, fingerprint string, now time.Time, validFor time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.records == nil {
		m.records = map[types.UID]record{}
	}

	m.records[uid] = record{fingerprint: fingerprint, validUntil: now.Add(validFor)}
}

// Forget drops the record of the service with uid.
func (m *Memo) Forget(uid types.UID) {
	m.mu.Lock()
	defer m.mu.Unlock()

	delete(m.records, uid)
}
