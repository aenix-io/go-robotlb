// Package naming builds the names of the Hetzner Cloud load balancers of
// services.
package naming

// MaxLength is the longest name For returns for a balancer without an
// explicit name.
const MaxLength = 128

// For returns the name a service's balancer is created and adopted under,
// and the legacy name an unlabelled balancer of the service may carry.
//
// An explicit name is returned as is, with no legacy name. Otherwise the
// name is <service>.<namespace>, prefixed with <cluster>. when cluster is
// set; a name longer than MaxLength is cut and ends in "-" and the FNV-1a
// 64 hash of the whole name in 16 hex digits. The legacy name is then the
// bare service name.
//
//nolint:revive // the stub keeps the parameter names its implementation documents and uses
func For(explicit, cluster, service, namespace string) (string, string) {
	return "", ""
}

//nolint:revive // the stub keeps the parameter name its implementation uses
func hash(name string) string {
	return ""
}
