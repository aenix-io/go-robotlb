// Package naming builds the names of the Hetzner Cloud load balancers of
// services.
package naming

import (
	"fmt"
	"hash/fnv"
)

// MaxLength is the longest name For returns for a balancer without an
// explicit name.
const MaxLength = 128

// hashLength is the length of "-" and 16 hex digits.
const hashLength = 17

// For returns the name a service's balancer is created and adopted under,
// and the legacy name an unlabelled balancer of the service may carry.
//
// An explicit name is returned as is, with no legacy name. Otherwise the
// name is <service>.<namespace>, prefixed with <cluster>. when cluster is
// set; a name longer than MaxLength is cut and ends in "-" and the FNV-1a
// 64 hash of the whole name in 16 hex digits. The legacy name is then the
// bare service name.
func For(explicit, cluster, service, namespace string) (string, string) {
	if explicit != "" {
		return explicit, ""
	}

	name := service + "." + namespace
	if cluster != "" {
		name = cluster + "." + name
	}

	if len(name) > MaxLength {
		name = name[:MaxLength-hashLength] + "-" + hash(name)
	}

	return name, service
}

func hash(name string) string {
	sum := fnv.New64a()
	_, _ = sum.Write([]byte(name))

	return fmt.Sprintf("%016x", sum.Sum64())
}
