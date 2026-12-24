# Behaviour

This page describes what the controller does on the normal path; the exact rule, failures, races and restarts included, is the [contract](dev/contract.md), whose items each section names. Settings are in [configuration.md](configuration.md) and the per-Service annotations in [annotations.md](annotations.md).

## Which Services are served

The controller serves a Service of `type: LoadBalancer` when its `spec.loadBalancerClass` is:

- the class set by `--lb-class`, `robotlb.aenix.io/hetzner` by default;
- `robotlb`;
- unset, while `--handle-unclassed` is on, which it is by default.

The label `service.kubernetes.io/service-proxy-name` can keep such a Service from being served; see [Services of another service proxy](#services-of-another-service-proxy).

A Service of another class that does not carry the controller's finalizer gets no Hetzner Cloud request, no finalizer, no status write and no event from the controller ([N-S1](dev/contract.md#n-s1)).

Contract items: [M-S1](dev/contract.md#m-s1), [N-S1](dev/contract.md#n-s1), [N-S2](dev/contract.md#n-s2).

### Services of another service proxy

A balancer forwards to node ports, so it works only for a Service whose node ports the cluster's service proxy opens. The label `service.kubernetes.io/service-proxy-name` hands a Service to another proxy. kube-proxy skips every Service that has the label ([source](https://github.com/kubernetes/kubernetes/blob/v1.35.0/cmd/kube-proxy/app/server.go#L563-L576)). Cilium does the same by default, and with its `k8s-service-proxy-name` option set it handles only the Services labelled with that name ([source](https://github.com/cilium/cilium/blob/v1.20.2/pkg/k8s/utils/utils.go#L68-L84)).

`--service-proxy-name` follows the same rule, on top of the class:

- Empty, the default: the controller serves only Services without the label. A Service that has it with any value, the empty one included, is not served.
- Set to a name: the controller serves only Services whose label has exactly that value. A Service without the label is not served.

Set it to the name the cluster's own service proxy is configured with, and leave it empty when that proxy has none.

A Service this rule leaves out is treated like one of another class. Without the controller's finalizer it gets no Hetzner Cloud request, no finalizer, no status write and no event ([N-S5](dev/contract.md#n-s5)). With the finalizer it is released, which deletes its balancer if it has one, as [below](#lifecycle-of-a-service).

Contract items: [M-S1](dev/contract.md#m-s1), [M-S2](dev/contract.md#m-s2), [N-S5](dev/contract.md#n-s5).

## Lifecycle of a Service

The controller first reads the annotations of a Service it serves. A paused Service stops there and gets no finalizer ([M-S3](dev/contract.md#m-s3)); see [pausing a Service](annotations.md#pausing-a-service). The controller adds the `robotlb/finalizer` finalizer before the first change it makes in Hetzner Cloud ([M-K1](dev/contract.md#m-k1)). It then picks the target nodes, finds or creates the balancer, brings it in line with the Service, and writes the balancer's address to the Service status.

The controller releases a Service that carries its finalizer when the Service is deleted or stops being one it serves:

- its type changes from `LoadBalancer` to another;
- `--lb-class` changes, and the Service's class is not served any more;
- `--handle-unclassed` is turned off, for a Service without a class;
- its `service.kubernetes.io/service-proxy-name` label or `--service-proxy-name` changes, and the two no longer fit.

A release first removes the addresses of the Service's balancers from the status of a Service that is not being deleted, and leaves the entries another controller wrote. It then deletes the balancers labelled with the Service's UID and the Service's [managed certificates](#managed-certificates) that nobody else uses, and removes the controller's finalizer; the finalizers of others stay as they are ([N-K1](dev/contract.md#n-k1)). A Primary IP of a deleted balancer is deleted with it or stays in the project, unassigned, as its own `auto_delete` setting says; see [Primary IPs](annotations.md#primary-ips-and-reverse-dns). A release also completes when the annotations do not parse or Hetzner Cloud has no balancer for the Service ([N-S4](dev/contract.md#n-s4)). Changing `--lb-class` or `--service-proxy-name`, or turning `--handle-unclassed` off, therefore deletes the balancers of the Services the controller stops serving.

A deleted Service goes away with its status. A balancer deleted or unlabelled by hand is not found by the release, so its addresses stay in the status.

Without the controller's finalizer there is no release: a later reconcile that finds the Service deleted or no longer served forgets its memo record, per-service history and gauges by namespace and name, without deleting a balancer. A Service recreated under the same name drops the previous UID's records ([M-S4](dev/contract.md#m-s4)).

A served Service is reconciled again when it changes, when a node or one of its EndpointSlices changes in a way that matters for its targets, when the controller starts or a new leader takes over, and otherwise when the wait its last successful reconcile set has passed: `--resync-interval` seconds, or the waits that [target limit](#target-limit) and [managed certificates](#managed-certificates) describe. A failed reconcile is retried as [events](#events) describes.

Contract items: [M-S2](dev/contract.md#m-s2), [M-S3](dev/contract.md#m-s3), [N-S3](dev/contract.md#n-s3), [N-S4](dev/contract.md#n-s4), [M-S4](dev/contract.md#m-s4), [M-K1](dev/contract.md#m-k1), [N-K1](dev/contract.md#n-k1), [M-H1](dev/contract.md#m-h1), [N-H6](dev/contract.md#n-h6).

## Targets

The targets of a balancer are IP addresses of nodes. Which nodes depends on the Service's `externalTrafficPolicy`:

- `Cluster`: the admitted nodes.
- `Local`: the admitted nodes that host an endpoint of the Service which is ready, or serving and terminating. An endpoint without a ready or serving condition counts as ready and serving, and one without a terminating condition as not terminating.

A node is admitted unless it has the `node.kubernetes.io/exclude-from-external-load-balancers` label, is being deleted, or carries the `ToBeDeletedByClusterAutoscaler` taint. Cordoned and `NotReady` nodes stay targets: the balancer's health check takes a node that does not answer out of rotation.

`robotlb/node-selector` filters the nodes of either policy. With `--dynamic-node-selector=false` the policy does not choose the targets: they are the admitted nodes the selector selects, or the admitted nodes when there is no selector. The policy still decides the [health check](#ports-and-health-checks).

The address of a node depends on the balancer's network:

- with a network, from `robotlb/lb-network` or `--default-network`, the node's IPv4 `InternalIP` addresses;
- without one, the node's `ExternalIP` addresses, IPv4 and IPv6.

The controller manages the IP targets. Server and label selector targets added to the balancer in Hetzner Cloud stay ([N-C3](dev/contract.md#n-c3)), and they count against the balancer's target limit.

Contract items: [M-C1](dev/contract.md#m-c1), [M-C2](dev/contract.md#m-c2), [N-C1](dev/contract.md#n-c1), [N-C2](dev/contract.md#n-c2), [N-C3](dev/contract.md#n-c3), [N-C4](dev/contract.md#n-c4).

### Target limit

Each balancer type holds a limited number of targets. The controller sorts and deduplicates the addresses and keeps as many as the type holds, less the server and label selector targets the balancer already has; the cut is the same from one reconcile to the next. When addresses are left out, a `LoadBalancerTargetsDropped` event says how many. A larger type in `robotlb/balancer-type` makes room, but [changing the type interrupts traffic](annotations.md#what-a-change-does).

Hetzner Cloud can refuse a single target for good, for example an address it does not accept. The controller logs why and adds the other targets, and a `LoadBalancerTargetsMissing` event gives the number of refused targets. It tries again after 30 seconds, then after waits that double while targets stay missing, up to `--resync-interval`. When there are targets to keep and the balancer ends up with none of them, the reconcile fails ([M-C4](dev/contract.md#m-c4)).

Contract items: [M-C3](dev/contract.md#m-c3), [M-C4](dev/contract.md#m-c4), [N-C5](dev/contract.md#n-c5).

## Ports and health checks

A TCP port of the Service that has a `nodePort` becomes a service of the balancer that listens on the port and forwards to that `nodePort` on the targets, except port 80 while a redirect holds it ([M-L1](dev/contract.md#m-l1)) and the ports past the [port limit](#port-limit). It speaks the protocol of `robotlb/lb-protocol`, `tcp` by default; [HTTPS](#https) describes port 80 next to a redirect and a port that waits for its managed certificate.

A port the balancer cannot serve gets an error in the Service status, under `status.loadBalancer.ingress[].ports[]`, and the controller raises a `LoadBalancerPortsNotExposed` event:

- `robotlb.aenix.io/ProtocolNotSupported` for a UDP or SCTP port;
- `robotlb.aenix.io/NodePortNotAllocated` for a port without a `nodePort`, as with `allocateLoadBalancerNodePorts: false`;
- `robotlb.aenix.io/BalancerTypeLimitExceeded` for a port past the [port limit](#port-limit).

A Service without a port the balancer can serve gets no new balancer, an existing balancer and the status stay as they are ([N-L5](dev/contract.md#n-l5)), and its reconcile fails with an event.

Each balancer service has a health check. Its interval, timeout and retries come from the `robotlb/lb-check-interval`, `robotlb/lb-timeout` and `robotlb/lb-retries` annotations or the matching defaults, within what the Hetzner Cloud API takes: 3 to 60 seconds, 1 to 60 seconds and 1 to 5. The interval must not be below the timeout: defaults that break this keep the controller from starting, and an interval or timeout annotation that breaks it is rejected. What is checked depends on the traffic policy:

| Policy | Default check | With the setting |
| --- | --- | --- |
| `Cluster` | TCP connect to the `nodePort` | `--cluster-healthz`: HTTP `GET /healthz` on port 10256, kube-proxy's health endpoint |
| `Local` | HTTP `GET /healthz` on the Service's `healthCheckNodePort`, which kube-proxy answers as healthy on nodes with a ready endpoint | `--local-health-check=nodeport`: TCP connect to the `nodePort` |

A `Local` Service without a `healthCheckNodePort` is checked over TCP at the `nodePort`. `robotlb/lb-check-protocol` replaces the automatic check with one of each port's `nodePort`; see [health check annotations](annotations.md#health-check-annotations).

Contract items: [M-L1](dev/contract.md#m-l1), [M-L5](dev/contract.md#m-l5), [N-L1](dev/contract.md#n-l1), [N-L5](dev/contract.md#n-l5).

### Port limit

Each balancer type holds a limited number of ports: `lb11` holds 5, `lb21` 15 and `lb31` 30. The controller reads the limit of the type the Service asks for from Hetzner Cloud. When the Service has more ports, the balancer gets the first ones in the order of `spec.ports`, and is otherwise reconciled as usual. The others get the error above, and the event says how many ports the type holds. Use fewer ports, or a larger type in `robotlb/balancer-type` or `--default-lb-type`. Changing the type [interrupts traffic](annotations.md#what-a-change-does): Hetzner Cloud restarts the health checks, and the balancer forwards nothing until they pass, about 20 seconds with the default health check. A port added before the others in `spec.ports` can take the place of one that is already served.

A port without a balancer service for another reason, such as a UDP port, does not count. With `robotlb/http-redirect-http: "true"`, port 443 always gets a place, and port 80 does not count, since the redirect takes it over. While the redirect waits for the managed certificate, port 80 is not served by a balancer that is full.

Contract items: [N-L15](dev/contract.md#n-l15), [M-L2](dev/contract.md#m-l2).

### PROXY protocol and ipMode

With `robotlb/lb-proxy-mode: "true"`, or `--default-lb-proxy-mode-enabled` for a Service without that annotation, the balancer sends the PROXY protocol header to the targets.

The Service status carries an `ipMode` for each address. It is `Proxy` when the balancer speaks the PROXY protocol, and `--default-ip-mode`, `VIP` by default, otherwise. `robotlb/ip-mode` overrides both. With `Proxy`, kube-proxy does not short-cut traffic from inside the cluster to the address, so it goes through the balancer and, with the PROXY protocol, gets its header like traffic from outside.

Contract items: [M-L1](dev/contract.md#m-l1), [M-K1](dev/contract.md#m-k1).

## HTTPS

With `robotlb/lb-protocol: https` the balancer's ports terminate TLS, with the certificates of `robotlb/http-certificates`, or with the Service's managed certificate once it is issued; a port 80 next to a redirect speaks plain HTTP. [Annotations](annotations.md#http-and-https) lists what each HTTP annotation takes and needs.

Contract items: [M-L4](dev/contract.md#m-l4), [N-L7](dev/contract.md#n-l7).

### Managed certificates

`robotlb/http-managed-certificate-domains` asks for a certificate that Hetzner Cloud issues for the domains. The controller looks for a managed certificate labelled `robotlb/service-uid` with the Service's UID that has the same domains, in any order. When it finds none, it creates one, labelled with the Service's UID and named after the balancer, followed by `-` and eight hexadecimal digits of a hash of the domains.

The controller does not wait for the issuance. While Hetzner Cloud has not issued the certificate:

- a port the balancer already serves over HTTPS keeps its certificates and takes its other settings;
- another port stays as it is, or is not added yet;
- the pending certificate does not fail the reconcile, and the Service is reconciled again after 30 seconds, then after waits that double, up to `--resync-interval`.

When the issuance fails, the controller asks Hetzner Cloud to retry it once per reconcile, and not while an issuance runs. When Hetzner Cloud refuses to create the certificate or to retry its issuance, the rest of the balancer still converges, and a later reconcile tries again.

New domains get a new certificate: the controller creates it, moves the ports to it once it is issued, and then deletes the old one. A successful reconcile deletes the Service's managed certificates for domains it does not ask for any more, once they are not in use.

Only managed certificates labelled with the Service's UID are ever deleted ([N-L12](dev/contract.md#n-l12)). One that another balancer uses, or that Hetzner Cloud refuses to delete as `resource_in_use`, is kept without failing the reconcile or the release, and a release leaves it in the project. A release deletes the Service's certificates once its balancers are gone.

Contract items: [M-L9](dev/contract.md#m-l9), [N-L12](dev/contract.md#n-l12).

### Port 80 and the redirect

`robotlb/http-redirect-http: "true"` turns the redirect on at the balancer's port 443, and the redirect holds port 80: while a port redirects, the balancer's service on port 80 is not deleted as unwanted, and the Service's port 80 is not added there again.

A port 80 of the Service next to the redirect serves plain HTTP on its own `nodePort` while the redirect cannot be turned on yet, unless the balancer has no place for it ([port limit](#port-limit)). A port 443 the balancer already serves over HTTPS turns it on with the certificates it has; one without certificates yet waits for the managed certificate. Then the service on port 80 is deleted and the redirect is turned on.

Without a port 80 in the Service, the balancer's service on port 80 is deleted right away, also while the redirect waits: the `nodePort` it sends to is not the Service's any more, and Kubernetes may give it to another Service.

Contract items: [N-L11](dev/contract.md#n-l11), [N-L2](dev/contract.md#n-l2).

## Service status

The controller writes `status.loadBalancer.ingress` with:

- when the Service asks for a public interface, the balancer's public IPv4 address, and its public IPv6 address as well with `--ipv6-ingress`;
- when it asks for none, the balancer's private IPv4 address, once it has one.

Each entry carries the `ipMode` and the ports of the Service, with the error of a port the balancer cannot serve. An unchanged status is not written again.

Contract items: [M-K1](dev/contract.md#m-k1), [N-K2](dev/contract.md#n-k2), [N-K3](dev/contract.md#n-k3).

## Events

The controller raises events on the Service through the core `v1` Events API, from the component `robotlb`; the chart's ClusterRole grants creating and patching them ([M-D2](dev/contract.md#m-d2)).

| Reason | Type | When |
| --- | --- | --- |
| `SyncLoadBalancerFailed` | Warning | A reconcile or a release failed. The note says why, with a hint when the fix is in the Service, for example for a balancer that belongs to another Service. When a status write conflict is the reconcile's only failure, or a conflict on the status clear or the finalizer removal is a release's only failure, it is retried without this event after waits that double from one second to five minutes, and the Service counts in `robotlb_services_conflict_backoff` until it is reconciled successfully, released or forgotten by name ([M-P2](dev/contract.md#m-p2)); a sole conflict on adding the finalizer, which comes before any Hetzner Cloud request, is retried after one second. Outside rate-limit handling, a status conflict joined with another failure suppresses neither this event nor the returned error. When a rate limit and a status write conflict coincide, the rate-limit pause applies and this event is raised. |
| `LoadBalancerPortsNotExposed` | Warning | Some ports have no balancer service; raised when the controller writes the status, and the note lists the ports with the reason. For ports past the [port limit](#port-limit) it starts with the limit and what to do about it. |
| `LoadBalancerTargetsDropped` | Warning | The balancer type holds fewer targets than the Service has target addresses, counting the balancer's server and label selector targets; the note says how many addresses were left out. |
| `LoadBalancerTargetsMissing` | Warning | Hetzner Cloud refused some targets; the note gives their number, and the controller log says why. |
| `LoadBalancerPrimaryIPsNotApplied` | Warning | An existing balancer does not have the Primary IPs the Service names; a balancer takes Primary IPs when it is created ([M-L6](dev/contract.md#m-l6)). |
| `LoadBalancerSettingIgnored` | Warning | The Service asks for something its balancer does without, such as `spec.sessionAffinity: ClientIP`, since Hetzner Cloud balancers have no client IP affinity ([M-L8](dev/contract.md#m-l8)). |
| `LoadBalancerCertificatePending` | Normal | The managed certificate waits to be issued, and the HTTPS listeners that need it wait too ([M-L9](dev/contract.md#m-l9)). |
| `LoadBalancerCertificateFailed` | Warning | Hetzner Cloud cannot issue the managed certificate, or refused to create it or to retry its issuance; the note gives Hetzner Cloud's reason. |
| `LoadBalancerCertificateInUse` | Warning | Managed certificates of the Service are kept because something else uses them; the note names them, with their users when Hetzner Cloud lists them. After a release it says they stay in the project and to delete them by hand if no one needs them. |

`LoadBalancerTargetsDropped`, `LoadBalancerTargetsMissing`, `LoadBalancerPrimaryIPsNotApplied`, `LoadBalancerSettingIgnored`, `LoadBalancerCertificateFailed` and `LoadBalancerCertificateInUse` describe a condition that lasts. A successful reconcile raises such a Warning when it first finds the condition or finds its note changed, and again, while the condition lasts, on the first successful reconcile after `--resync-interval` has passed. A release raises `LoadBalancerCertificateInUse` for the certificates it left. A reconcile that fails raises `SyncLoadBalancerFailed` instead, and its note can carry the condition, such as a balancer that took none of its targets. The controller keeps its Warnings in memory, so after a restart, a change of leader, a completed release or name-based cleanup a lasting one can be raised again before its interval has passed. Contract item [M-K1](dev/contract.md#m-k1) has the exact rule: what counts as a successful reconcile, how the interval is measured, and the exceptions to the repeat.

A repeated note is counted on its event. A different note becomes an event of its own, and once ten different notes of one reason follow each other within ten minutes, client-go combines them on one event that carries the latest note. client-go also limits the events about one object, and each reason of a Service has its own share: a burst of at least 25 events, since the allowance refills during the burst, and then about one event every five minutes. The repeats of a lasting Warning reach that limit with a resync interval under five minutes; a reason whose note keeps changing, or `SyncLoadBalancerFailed` on frequent attempts, can reach it at any interval.

The controller cuts each note to 1024 bytes. An event that client-go combines carries `(combined from similar events):` and a space before the latest note, so its message can be longer. The Hetzner Cloud token is replaced wherever it occurs in an event, a log line or an error ([N-H5](dev/contract.md#n-h5)); [logs](#logs) says what redaction cannot reach, and a token shorter than 16 characters keeps the controller from starting ([N-P1](dev/contract.md#n-p1)). A failing Service gets no more `SyncLoadBalancerFailed` events than reconcile attempts ([N-H4](dev/contract.md#n-h4)): after an error the attempts back off from 5 seconds to 5 minutes, and after the Hetzner Cloud rate limit they wait for the [pause](#hetzner-cloud-api-budget) instead.

Contract items: [M-K1](dev/contract.md#m-k1), [M-D2](dev/contract.md#m-d2), [N-H4](dev/contract.md#n-h4), [N-H5](dev/contract.md#n-h5).

## Balancer names and ownership

A balancer the controller manages carries the Hetzner Cloud label `robotlb/service-uid` with the UID of its Service ([M-O1](dev/contract.md#m-o1)). The controller looks a Service's balancer up by that label first; [adoption](#adoption) looks balancers up by name, and a release does not ([N-O1](dev/contract.md#n-o1)). When more than one balancer carries the label, the reconcile fails ([M-O1](dev/contract.md#m-o1)), and a release deletes them ([N-S4](dev/contract.md#n-s4)).

A new balancer is named:

- the value of `robotlb/balancer`, as it is;
- otherwise `<service>.<namespace>`, or `<cluster>.<service>.<namespace>` with `--cluster-name`.

A default name longer than 128 characters is cut to 111 and ends in `-` and the 16 hexadecimal digits of the FNV-1a 64-bit hash of the whole name, so two long names stay distinct.

A balancer is never renamed and never moved to another location, even when the annotations change ([N-O4](dev/contract.md#n-o4)). Within one controller process, two Services never share a balancer ([N-O5](dev/contract.md#n-o5)).

Contract items: [M-O1](dev/contract.md#m-o1), [N-O1](dev/contract.md#n-o1), [N-O4](dev/contract.md#n-o4), [N-O5](dev/contract.md#n-o5), [N-S4](dev/contract.md#n-s4).

### Adoption

When no balancer carries the Service's label, the controller looks for an unlabelled balancer before it creates one. Without `robotlb/balancer` it tries two names, in this order:

1. the legacy name, which is the bare Service name;
2. the default name, `<service>.<namespace>` with the cluster name in front when one is set.

With `robotlb/balancer` it tries that name. An unlabelled balancer under one of these names is adopted when all its targets are IP targets and at least one of them is an address of the Service's target nodes ([M-O2](dev/contract.md#m-o2)). Adoption adds the `robotlb/service-uid` label and keeps the balancer's name, its other labels, its ID and its addresses. From then on the balancer is reconciled like one the controller created.

Within one controller process, the lookup by name and the adoption run for one Service at a time, so two Services reconciled at once never both adopt one balancer ([N-O5](dev/contract.md#n-o5)).

A balancer is not adopted ([N-O3](dev/contract.md#n-o3)):

- when it has server or label selector targets;
- when none of its targets is a target node of the Service;
- while the Service has no target nodes at all.

Under the legacy name such a balancer, or one labelled for another Service, is passed over without an event, and the next name is tried; when no name gives a balancer, a new one is created under the default name, with new addresses. Under the default name, or the `robotlb/balancer` name, it is an error, since a new balancer cannot take a name that is in use. For an unlabelled balancer the event note says what to do: label it with the Service's UID if it is the Service's, or set `robotlb/balancer` to give the Service another name. While the Service has no target nodes, an unlabelled balancer with IP targets alone is neither adopted nor passed over; the reconcile fails with a note that it waits for the nodes.

A balancer labelled with another Service's UID is never taken, whatever its name ([N-O2](dev/contract.md#n-o2)); under the default or `robotlb/balancer` name the event gives that UID and suggests setting `robotlb/balancer`. A balancer without the Service's label is never changed or deleted, except for the label that adoption adds ([N-O1](dev/contract.md#n-o1)). After adoption the balancer's IP targets become the Service's target addresses, so IP targets that are not among them are removed.

Contract items: [M-O2](dev/contract.md#m-o2), [N-O1](dev/contract.md#n-o1), [N-O2](dev/contract.md#n-o2), [N-O3](dev/contract.md#n-o3), [N-O5](dev/contract.md#n-o5).

## Placement

A new balancer goes to the first of these that applies:

1. the location in `robotlb/lb-location`, else in `--default-lb-location`, which is empty by default;
2. the location of its Primary IP, from `robotlb/lb-primary-ipv4` or `robotlb/lb-primary-ipv6`;
3. the network zone of its private network, when all subnets of the network are in one zone; Hetzner Cloud picks a location there;
4. `hel1`.

When the Service joins a private network, a balancer outside the network's zones could not join it. So before the create, the controller checks that the network zone of the placement holds a subnet of the network. When it does not, the create is refused before any change ([N-L14](dev/contract.md#n-l14)): the event names the network and its zones and says to set `robotlb/lb-location`. A location that does not exist is refused the same way, and the event names it; a network without a subnet needs a subnet first. Without a network, Hetzner Cloud checks the location when it creates the balancer.

A Primary IP in a network zone where the network has no subnet is refused before the create as well, with an event that names the Primary IP and the network. `robotlb/lb-location` does not fix that; a Primary IP in a zone of the network does, or none. [Primary IPs](annotations.md#primary-ips-and-reverse-dns) lists the other checks of a Primary IP.

A balancer that exists, created or [adopted](#adoption), is never moved to another zone, and the controller never refuses it for the zone it is in ([N-L14](dev/contract.md#n-l14)).

Contract items: [M-L7](dev/contract.md#m-l7), [M-L6](dev/contract.md#m-l6), [N-L13](dev/contract.md#n-l13), [N-L14](dev/contract.md#n-l14).

## Private-only balancers

`robotlb/lb-public-interface: "false"` asks for a balancer without a public interface. It needs a network, from `robotlb/lb-network` or `--default-network`; without one the Service is rejected with an event. The balancer is created in its network from the start; [Service status](#service-status) says which address the status carries.

A balancer is never left without an interface: its public interface goes off only while it is attached to a network, and comes on before its last network is detached ([N-L6](dev/contract.md#n-l6)). A private-only balancer therefore gets a public interface for the time it moves to another private IP, or to another network when Hetzner Cloud keeps it in one network at a time: the public interface is turned on, the balancer is detached and attached again, and the public interface is turned off. A private-only balancer that stays attached never gets its public interface turned on ([N-L6](dev/contract.md#n-l6)).

Contract items: [M-L3](dev/contract.md#m-l3), [N-L6](dev/contract.md#n-l6).

## Hetzner Cloud API budget

Hetzner Cloud limits the requests of a project per hour. The controller keeps its share small:

- A reconcile of a Service whose relevant state has not changed can be skipped, with no request, while the wait after the last successful one lasts ([M-H1](dev/contract.md#m-h1)). A reconcile after a failure that raised `SyncLoadBalancerFailed` is not skipped, and neither is one while the Service's managed certificate is not issued.
- A node heartbeat, or an EndpointSlice rebuilt on the same nodes, causes no reconcile that makes requests ([N-H6](dev/contract.md#n-h6)).
- A balancer that already matches gets no request that changes it ([N-L4](dev/contract.md#n-l4)).

The Hetzner Cloud calls of one reconcile or release run under a five minute deadline, so a call that hangs fails the reconcile instead of holding one of the `--max-concurrent-reconciles` workers.

Each request names go-robotlb and its version in the User-Agent ([M-P1](dev/contract.md#m-p1)). `locked`, `conflict` and `robot_unavailable` answers and 5xx errors are retried at most twice, after 1 and 2 seconds ([M-H1](dev/contract.md#m-h1)). Other errors, such as `invalid_input` or a 404, are not retried within the reconcile, and neither is a request that gets no answer within 30 seconds.

When Hetzner Cloud answers 429, the controller holds the requests of all Services back while a pause lasts ([N-H1](dev/contract.md#n-h1)). The pause lasts as long as Hetzner Cloud needs, by its rate limit headers, to give 60 requests back, and at least 10 seconds and at most 16 minutes. Without usable headers it starts at one minute, and a 429 soon after a pause ends doubles the next pause, up to 16 minutes ([M-H1](dev/contract.md#m-h1)). A 429 while requests are paused does not lengthen the pause. Services resume spread over a quarter of the pause, so they do not all start at once. The [rate limit metrics](#probes-and-metrics) show how much of the budget is left and whether requests are paused.

Contract items: [M-H1](dev/contract.md#m-h1), [M-P1](dev/contract.md#m-p1), [N-H1](dev/contract.md#n-h1), [N-H2](dev/contract.md#n-h2), [N-H3](dev/contract.md#n-h3), [N-H6](dev/contract.md#n-h6), [N-K4](dev/contract.md#n-k4), [N-L4](dev/contract.md#n-l4).

## Leader election

With `--leader-elect`, which the chart sets from `leaderElection.enabled`, the replica that holds the lease reconciles, and the other replicas make no Hetzner Cloud request ([N-P2](dev/contract.md#n-p2)). The lease is named by `--leader-election-id`; the chart sets it to the release's full name, in the release namespace. A replica that shuts down tries to give the lease up, so that another one can take over without waiting for it to expire. Running more than one replica needs leader election; the chart refuses `replicas` above 1 without it ([N-D4](dev/contract.md#n-d4)).

Contract items: [N-P2](dev/contract.md#n-p2), [N-D4](dev/contract.md#n-d4).

## Logs

The controller writes its logs to standard output, one record per line, in `--log-format`. `--log-level` filters the lines the controller and its libraries write through its logger: controller-runtime, client-go when it logs through the logger in its context, as for the informers and leader election, and Go's standard `log` package. logr has no warning level, so a library line that means a warning, such as a failed lease renewal, is an info line, and `warn` and `error` leave it out. klog's own lines are the exception: every level but `off` writes them, because klog hands its info, warning and fatal lines over as info and a fatal klog line ends the process ([N-P3](dev/contract.md#n-p3)). A lost lease shows as the error the process exits with, on standard error, which the log level does not filter. A failed reconcile shows as an error line and as the event the [events](#events) table names for it; one that the Hetzner Cloud rate limit stopped writes an info line instead of the error line.

Every log line is redacted as it is written, the controller's own records, klog's lines and those of the standard `log` package alike: the Hetzner Cloud token is replaced wherever it occurs ([N-H5](dev/contract.md#n-h5)). Redaction sees each line as the log handler wrote it, so a token inside a value the handler encodes, such as bytes it writes as base64 in JSON, keeps that encoding. A Go runtime panic and the error the process exits with go to standard error, outside the logger, and are not redacted.

Contract items: [N-P3](dev/contract.md#n-p3), [N-H5](dev/contract.md#n-h5).

## Probes and metrics

`/healthz` and `/readyz` on `--health-probe-bind-address`, `:8081` by default, answer on each replica.

`/metrics` on `--metrics-bind-address`, `:8080` by default, serves Prometheus metrics:

- controller-runtime's metrics of the `service` controller, such as `controller_runtime_reconcile_total` and `controller_runtime_reconcile_errors_total`, and of its work queue;
- `hcloud_api_requests_total` by `code`, `method` and `api_endpoint`, `hcloud_api_request_duration_seconds` by `method`, and `hcloud_api_in_flight_requests`, for the requests to Hetzner Cloud;
- `robotlb_balancers_managed`, `robotlb_services_targets_missing`, `robotlb_targets_dropped`, `robotlb_certificates_failed`, `robotlb_certificates_pending` and `robotlb_services_conflict_backoff`, gauges of the served Services that contract item [M-P2](dev/contract.md#m-p2) describes; a conflict on a status write or on the finalizer removal of a release raises no event, so alert on `robotlb_services_conflict_backoff > 0` lasting about 15 minutes to catch one that persists, keeping in mind that a Service paused while a conflict is pending stays counted;
- `robotlb_hetzner_ratelimit_limit`, `robotlb_hetzner_ratelimit_remaining`, `robotlb_hetzner_ratelimit_gate_closed`, `robotlb_hetzner_ratelimit_pause_seconds` and `robotlb_hetzner_ratelimit_exceeded_total`, for the rate limit of the Hetzner Cloud API. The [chart README](../charts/robotlb/README.md#metrics) says what each one means and how to alert on the remaining requests.

A paused Service that is not known to this controller process yet, after a restart included, counts in `robotlb_balancers_managed` when it is served, is not being deleted, carries the finalizer and has a published ingress address, with zero target and certificate gauges until a successful reconcile finds their conditions. Otherwise it does not count. A paused reconcile never overwrites the gauges of a Service the controller already knows.

The chart can expose the port with a Service and a Prometheus Operator ServiceMonitor; see the `metrics` values in the [chart README](../charts/robotlb/README.md).

Contract items: [M-P1](dev/contract.md#m-p1), [M-P2](dev/contract.md#m-p2), [M-H2](dev/contract.md#m-h2).
