# Annotations

A Service tunes its balancer with `robotlb/*` annotations. An annotation wins over the controller's [setting](configuration.md) for the same thing. Without the annotation the setting applies. The [contract](dev/contract.md) is the exact rule, and each section names the items it follows.

## Reference

| Annotation | Value | Without it |
| --- | --- | --- |
| `robotlb/balancer` | Name of the balancer, used as it is. Not empty. | The default name, see [balancer names](behaviour.md#balancer-names-and-ownership). |
| `robotlb/node-selector` | Kubernetes label selector, such as `pool=edge,zone in (a,b),!draining`. Filters the target nodes; an empty value does not filter. | No filter. |
| `robotlb/lb-check-interval` | Health check interval, whole seconds from 3 to 60 and not below the timeout. | `--default-lb-interval`, 15 |
| `robotlb/lb-timeout` | Health check timeout, whole seconds from 1 to 60 and not above the interval. | `--default-lb-timeout`, 10 |
| `robotlb/lb-retries` | Health check retries, 1 to 5. | `--default-lb-retries`, 3 |
| `robotlb/lb-proxy-mode` | `true` or `false`: send the PROXY protocol header to the targets. | `--default-lb-proxy-mode-enabled`, false |
| `robotlb/lb-network` | Name of the private network to attach the balancer to. An empty value turns the default network off for this Service. | `--default-network` |
| `robotlb/lb-private-ip` | IPv4 address of the balancer in its network. Ignored when the balancer has no network. | Hetzner Cloud picks an address. |
| `robotlb/lb-location` | Hetzner Cloud location, such as `fsn1`. Not empty. Used when the balancer is created; see [what a change does](#what-a-change-does). | `--default-lb-location`; when that is empty too, see [placement](behaviour.md#placement). |
| `robotlb/balancer-type` | Hetzner Cloud balancer type, such as `lb21`. Not empty. The type limits how many [targets](behaviour.md#target-limit) and [ports](behaviour.md#port-limit) the balancer has. Changing it [interrupts traffic](#what-a-change-does). | `--default-lb-type`, lb11 |
| `robotlb/lb-algorithm` | `round-robin` or `least-connections`. | `--default-lb-algorithm`, least-connections |
| `robotlb/ip-mode` | `VIP` or `Proxy`: the `ipMode` in the Service status. | `Proxy` with the PROXY protocol, else `--default-ip-mode` |
| `robotlb/lb-public-interface` | `true` or `false`. `false` gives a balancer without a public address, reachable in its network. | `true` |
| `robotlb/lb-primary-ipv4` | Primary IP for the public IPv4 address: its ID, a positive decimal, or its name, without spaces. Used when the balancer is created; see [what a change does](#what-a-change-does). | Hetzner Cloud assigns an address. |
| `robotlb/lb-primary-ipv6` | Primary IP for the public IPv6 address, by ID or name as above. Used when the balancer is created; see [what a change does](#what-a-change-does). | Hetzner Cloud assigns an address. |
| `robotlb/lb-ipv4-rdns` | Reverse DNS name of the public IPv4 address, a lowercase DNS name. | The reverse DNS stays as it is. |
| `robotlb/lb-ipv6-rdns` | Reverse DNS name of the public IPv6 address, a lowercase DNS name. | The reverse DNS stays as it is. |
| `robotlb/lb-protocol` | `tcp`, `http` or `https`, for the ports of the Service. | `tcp` |
| `robotlb/http-certificates` | Certificates in Hetzner Cloud, by ID or name, separated by commas. Needs `https`. | `https` needs this or `robotlb/http-managed-certificate-domains`. |
| `robotlb/http-managed-certificate-domains` | Domains of a certificate Hetzner Cloud issues, lowercase DNS names separated by commas, each may start with `*.`. Needs `https`, and not together with `robotlb/http-certificates`. | `https` needs this or `robotlb/http-certificates`. |
| `robotlb/http-redirect-http` | `true` or `false`: redirect plain HTTP on port 80 to HTTPS. Needs `https` and a TCP port 443 with a `nodePort`. | `false` |
| `robotlb/http-sticky-sessions` | `true` or `false`: keep a client on one target with a cookie. Needs `http` or `https`. | `false` |
| `robotlb/http-cookie-name` | Name of the sticky sessions cookie, an HTTP token of at most 100 characters. Needs `robotlb/http-sticky-sessions: "true"`. | Hetzner Cloud's default. |
| `robotlb/http-cookie-lifetime` | Lifetime of the sticky sessions cookie, whole seconds from 30 to 86400. Needs `robotlb/http-sticky-sessions: "true"`. | Hetzner Cloud's default. |
| `robotlb/lb-check-protocol` | `tcp`, `http` or `https`: check each port's `nodePort` over this protocol instead of the [automatic check](behaviour.md#ports-and-health-checks). | The automatic check. |
| `robotlb/lb-check-path` | Path of an `http` or `https` check: starts with `/`, has no whitespace, at most 256 characters. | `/` |
| `robotlb/lb-check-domain` | Host name an `http` or `https` check sends, a lowercase DNS name of at most 128 characters. | No host name. |
| `robotlb/lb-check-status-codes` | Status codes an `http` or `https` check accepts, at most 20, separated by commas: three characters each, a digit or `?` for any digit, such as `2??`. | `2??` and `3??` |
| `robotlb/paused` | `true` or `false`. `true` makes the reconciles that read it leave the Service alone, see [pausing a Service](#pausing-a-service). | `false` |

Booleans in annotations are exactly `true` or `false`, and integers are decimal. In a list, spaces around an entry are ignored and an empty entry is rejected.

Contract items: [M-O1](dev/contract.md#m-o1), [M-C1](dev/contract.md#m-c1), [M-C2](dev/contract.md#m-c2), [M-L1](dev/contract.md#m-l1), [M-L2](dev/contract.md#m-l2), [M-L3](dev/contract.md#m-l3), [M-L4](dev/contract.md#m-l4), [M-L5](dev/contract.md#m-l5), [M-L6](dev/contract.md#m-l6), [M-L7](dev/contract.md#m-l7), [M-S3](dev/contract.md#m-s3).

## What a change does

The controller applies a changed annotation to the existing balancer: the health check, PROXY protocol, protocol, certificates, redirect, sticky sessions, network, private IP, type, algorithm, public interface, reverse DNS, `ipMode` and target nodes follow it, except a port waiting for its managed certificate, see [managed certificates](behaviour.md#managed-certificates). These annotations leave an existing balancer as it is:

- `robotlb/balancer`: a balancer keeps its name ([N-O4](dev/contract.md#n-o4)). The controller keeps using the balancer labelled with the Service's UID under its old name.
- `robotlb/lb-location`: a balancer keeps its location ([N-O4](dev/contract.md#n-o4)). A Service created again gets a new balancer, with new addresses, in the new location.
- `robotlb/lb-primary-ipv4` and `robotlb/lb-primary-ipv6`: a balancer keeps the addresses it was created with, so a Primary IP named later is not applied.

Removing `robotlb/lb-ipv4-rdns` or `robotlb/lb-ipv6-rdns` leaves the reverse DNS as it is.

Changing the type interrupts traffic. Hetzner Cloud restarts the health checks of all the balancer's services, and the balancer forwards nothing until they pass again. With the default health check this takes about 20 seconds. A changed `--default-lb-type` does the same to every balancer whose Service has no `robotlb/balancer-type`.

Before changing to a type that holds fewer targets, the controller removes the IP targets the new type leaves out, and before a type that holds fewer ports, the balancer services on ports that are not wanted or have no place there ([N-L15](dev/contract.md#n-l15)). Hetzner Cloud refuses the change when the balancer's server and label selector targets alone do not fit the new type.

Contract items: [M-L2](dev/contract.md#m-l2), [M-L6](dev/contract.md#m-l6), [N-O4](dev/contract.md#n-o4).

## Networks and the private IP

With a network, from `robotlb/lb-network` or `--default-network`, the balancer is attached to that network and its targets are the nodes' private addresses. Without one, the targets are the nodes' public addresses. See [targets](behaviour.md#targets).

`robotlb/lb-private-ip` asks for one address in the network. It has to be an IPv4 address inside the network's range. Without a network the annotation is ignored and not checked.

`robotlb/lb-public-interface: "false"` needs a network. [Service status](behaviour.md#service-status) says which address the status then carries. Without a network the Service is rejected. A change of `robotlb/lb-private-ip`, or of `robotlb/lb-network` when Hetzner Cloud keeps the balancer in one network at a time, turns the public interface on while the balancer moves, since a balancer is never left without an interface ([N-L6](dev/contract.md#n-l6)); see [private-only balancers](behaviour.md#private-only-balancers).

Contract items: [M-L2](dev/contract.md#m-l2), [M-L3](dev/contract.md#m-l3), [M-C2](dev/contract.md#m-c2), [N-L6](dev/contract.md#n-l6).

## HTTP and HTTPS

`robotlb/lb-protocol` sets the protocol of the Service's ports, with the exceptions [HTTPS](behaviour.md#https) names. With `https` the balancer terminates TLS with one of two kinds of certificate, and a Service that names both is rejected ([N-L7](dev/contract.md#n-l7)):

- the certificates `robotlb/http-certificates` names, which must exist in the Hetzner Cloud project. One that does not is an error that names it, and no balancer is created or changed until it exists ([N-L13](dev/contract.md#n-l13)).
- a managed certificate for the domains in `robotlb/http-managed-certificate-domains`, which the controller asks Hetzner Cloud to issue; see [managed certificates](behaviour.md#managed-certificates).

`robotlb/http-redirect-http: "true"` puts the redirect on the Service's port 443, which must be a TCP port with a `nodePort`. A port 80 of the Service serves plain HTTP, without certificates, before the redirect takes the port over; see [port 80 and the redirect](behaviour.md#port-80-and-the-redirect). The other ports speak `https` without a redirect.

`robotlb/http-sticky-sessions: "true"` works with `http` and `https`. The cookie name and lifetime are optional.

An HTTP annotation is rejected whenever it is present without what it needs, even with the value `false` ([N-L7](dev/contract.md#n-l7)). So `robotlb/http-redirect-http: "false"` on a `tcp` Service is rejected. The rules:

- `https` needs exactly one of `robotlb/http-certificates` and `robotlb/http-managed-certificate-domains`;
- both of them, and `robotlb/http-redirect-http`, need `https`;
- `robotlb/http-sticky-sessions` needs `http` or `https`;
- `robotlb/http-cookie-name` and `robotlb/http-cookie-lifetime` need `robotlb/http-sticky-sessions: "true"`.

Contract items: [M-L4](dev/contract.md#m-l4), [N-L7](dev/contract.md#n-l7), [N-L11](dev/contract.md#n-l11), [N-L13](dev/contract.md#n-l13).

## Health check annotations

`robotlb/lb-check-protocol` replaces the automatic health check of each port with a check of the port's `nodePort` over `tcp`, `http` or `https`; `https` is an HTTP check over TLS. An `http` or `https` check requests `robotlb/lb-check-path`, sends `robotlb/lb-check-domain` as the host name when it is set, and accepts the status codes in `robotlb/lb-check-status-codes`. The interval, timeout and retries still come from their own annotations or defaults.

`robotlb/lb-check-path`, `robotlb/lb-check-domain` and `robotlb/lb-check-status-codes` need `robotlb/lb-check-protocol` set to `http` or `https`, and are rejected whenever they are present without it ([N-L8](dev/contract.md#n-l8)). The automatic HTTP check of `--cluster-healthz` or of a `Local` Service keeps its `/healthz` path.

Contract items: [M-L1](dev/contract.md#m-l1), [M-L5](dev/contract.md#m-l5), [N-L8](dev/contract.md#n-l8).

## Primary IPs and reverse DNS

`robotlb/lb-primary-ipv4` and `robotlb/lb-primary-ipv6` give a new balancer an existing Primary IP as its public address. Without a location from `robotlb/lb-location` or `--default-lb-location`, the balancer goes to the Primary IP's location; see [placement](behaviour.md#placement).

Before it creates the balancer, the controller checks each Primary IP. It refuses the create, with an error that names the Primary IP, when the Primary IP:

- does not exist;
- is assigned to another resource, or is blocked;
- is of the other address family;
- is in another location than the one set, or than the other Primary IP;
- is in a network zone where the Service's private network has no subnet; this error names the network too.

A Primary IP needs the public interface: with `robotlb/lb-public-interface: "false"` the annotation is an error ([M-L6](dev/contract.md#m-l6)).

A Primary IP changes only through its balancer ([N-L10](dev/contract.md#n-l10)): a new balancer takes it, and the reverse DNS annotations below set the name of its address. No request unassigns or deletes a Primary IP, and the controller never sets its `auto_delete` ([N-L10](dev/contract.md#n-l10)). When the balancer is deleted, that setting of the Primary IP decides whether it is deleted too or stays in the project, unassigned.

`robotlb/lb-ipv4-rdns` and `robotlb/lb-ipv6-rdns` set the reverse DNS of the balancer's public addresses, Primary IPs included. The controller sets a name when the address carries another one. Without the annotation, or on a balancer without a public interface, the reverse DNS is left as it is.

Contract items: [M-L6](dev/contract.md#m-l6), [M-L7](dev/contract.md#m-l7), [N-L10](dev/contract.md#n-l10), [N-L13](dev/contract.md#n-l13), [N-L14](dev/contract.md#n-l14).

## Pausing a Service

No reconcile that reads the Service paused makes a Hetzner Cloud request, writes the status, raises an event or adds a finalizer, whatever the other annotations say, even ones it would reject ([M-S3](dev/contract.md#m-s3)).

The pause stops reconciles, not releases: a finalizer the Service already has stays, so deleting a paused Service, or making it stop being served, still deletes its balancer. When the pause ends, the Service is reconciled again as [behaviour](behaviour.md) describes.

Contract items: [M-S3](dev/contract.md#m-s3).

## Invalid annotations

When an annotation does not parse or is out of range, the reconcile that reads it stops before its Hetzner Cloud requests, and the balancer and the Service status stay as they are. The controller raises a `SyncLoadBalancerFailed` Warning event whose note names the rejected annotations with their values, up to the 1024 bytes a note holds, and retries with the backoff [events](behaviour.md#events) describes.

Other values are checked against Hetzner Cloud, and their event names the value that failed rather than the annotation. The network of `robotlb/lb-network`, and whether `robotlb/lb-private-ip` lies in it, are checked before a balancer is created or changed ([N-L13](dev/contract.md#n-l13)). When the Service joins a network, the location of a new balancer must exist and lie in a zone where the network has a subnet, see [placement](behaviour.md#placement); without a network, Hetzner Cloud checks the location when it creates the balancer. The certificates of `robotlb/http-certificates` are checked before a balancer is created or changed, and the Primary IPs before a balancer is created. The type is checked by Hetzner Cloud during the reconcile.

A value beyond a limit of the Hetzner Cloud API that the [reference](#reference) gives, such as the cookie lifetime or the length of the health check path, is rejected with its annotation like other invalid values.

A Service with `spec.loadBalancerSourceRanges`, or with a `service.beta.kubernetes.io/load-balancer-source-ranges` annotation that is not blank, is rejected the same way, together with its invalid annotations: Hetzner Cloud firewalls do not apply to load balancers, so the ranges could not be enforced. Any ranges are refused, `0.0.0.0/0` included ([N-L9](dev/contract.md#n-l9)), and an annotation that is empty or only whitespace is ignored. A balancer the Service already has is kept but not updated while the ranges are there, and it does not enforce them ([N-L9](dev/contract.md#n-l9)).

A Service that is being deleted, or that stops being served, is still released when its annotations do not parse: the controller deletes its balancer and removes the finalizer.

Contract items: [M-L4](dev/contract.md#m-l4), [N-L7](dev/contract.md#n-l7), [N-L8](dev/contract.md#n-l8), [N-L9](dev/contract.md#n-l9), [N-L13](dev/contract.md#n-l13), [N-L14](dev/contract.md#n-l14), [N-S4](dev/contract.md#n-s4).
