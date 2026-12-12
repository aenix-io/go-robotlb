# Behaviour

This page describes what the controller does with Services, Hetzner Cloud balancers and the Kubernetes objects it writes. Settings are in [configuration.md](configuration.md) and the per-Service annotations in [annotations.md](annotations.md).

## Which Services are served

The controller serves a Service of `type: LoadBalancer` when its `spec.loadBalancerClass` is:

- the class set by `--lb-class`, `robotlb.aenix.io/hetzner` by default;
- `robotlb`;
- unset, while `--handle-unclassed` is on, which it is by default.

Any other Service that does not carry the controller's finalizer gets no Hetzner Cloud request, no finalizer, no status write and no event from the controller.

## Lifecycle of a Service

The controller first reads the annotations of a Service it serves. A paused Service stops there and gets no finalizer; see [pausing a Service](annotations.md#pausing-a-service). Any other Service gets the `robotlb/finalizer` finalizer before the controller makes any change in Hetzner Cloud, even when its annotations are invalid, so no balancer outlives its Service. The controller then picks the target nodes, finds or creates the balancer, brings it in line with the Service, and writes the balancer's address to the Service status.

The controller releases a Service that carries its finalizer when the Service is deleted or stops being one it serves:

- its type changes from `LoadBalancer` to another;
- `--lb-class` changes, and the Service's class is no longer served;
- `--handle-unclassed` is turned off, for a Service without a class.

A release first removes the balancer's addresses from the status of a Service that still exists, whatever its type and class: every entry of `status.loadBalancer.ingress` that holds a public or private address of a balancer about to be deleted. Entries that another controller wrote stay. When that status write fails, nothing is deleted and the release is retried. The release then deletes every balancer labelled with the Service's UID, then the Service's [managed certificates](#managed-certificates) that no other balancer uses, and then removes the controller's finalizer, and only that one; finalizers of others stay as they are, in their order. A Primary IP of a deleted balancer is deleted with it or stays in the project, unassigned, as its own `auto_delete` setting says; see [Primary IPs](annotations.md#primary-ips-and-reverse-dns). A release completes even when the annotations do not parse or Hetzner Cloud has no balancer for the Service. Changing `--lb-class` or turning `--handle-unclassed` off therefore deletes the balancers of every Service the controller stops serving.

A deleted Service goes away with its status. A balancer deleted or unlabelled by hand is not found by the release, so its addresses stay in the status.

A served Service is reconciled again when it changes, when a node or one of its EndpointSlices changes in a way that matters for its targets, and otherwise `--resync-interval` seconds after its last successful reconcile, sooner while Hetzner Cloud refuses some of its targets, as [target limit](#target-limit) describes, or while its managed certificate is not issued, as [managed certificates](#managed-certificates) describes. A failed reconcile is retried as [events](#events) describes.

## Targets

The targets of a balancer are IP addresses of nodes. Which nodes depends on the Service's `externalTrafficPolicy`:

- `Cluster`: every admitted node.
- `Local`: the admitted nodes that host an endpoint of the Service which is ready, or serving and terminating. An endpoint with no ready or serving condition counts as ready and serving, and one with no terminating condition as not terminating.

A node is admitted unless it has the `node.kubernetes.io/exclude-from-external-load-balancers` label, is being deleted, or carries the `ToBeDeletedByClusterAutoscaler` taint. Cordoned and `NotReady` nodes stay targets: the balancer's health check takes a node that does not answer out of rotation.

`robotlb/node-selector` filters the nodes of either policy. With `--dynamic-node-selector=false` the policy does not choose the targets: they are every admitted node the selector selects, or every admitted node without a selector. The policy still decides the [health check](#ports-and-health-checks).

The address of a node depends on the balancer's network:

- with a network, from `robotlb/lb-network` or `--default-network`, the node's `InternalIP` addresses, IPv4 only;
- without one, the node's `ExternalIP` addresses, IPv4 and IPv6.

The controller manages only IP targets. Server and label selector targets added to the balancer in Hetzner Cloud are never removed, and they count against the balancer's target limit.

### Target limit

Each balancer type holds a limited number of targets. The controller sorts and deduplicates the addresses and keeps as many as the type holds, less the server and label selector targets the balancer already has. The cut is the same from one reconcile to the next. When addresses are left out, a `LoadBalancerTargetsDropped` event says how many; [events](#events) says when it is raised. A larger type in `robotlb/balancer-type` makes room.

Hetzner Cloud can refuse a single target for good, for example an address it does not accept. The controller logs why and adds the other targets, and a `LoadBalancerTargetsMissing` event gives the number of refused targets; [events](#events) says when it is raised. It tries again after 30 seconds, then after waits that double while targets stay missing, never longer than `--resync-interval`. When the balancer ends up with none of the targets it keeps, the reconcile fails.

## Ports and health checks

Each TCP port of the Service that has a `nodePort` becomes a service of the balancer that listens on the port and forwards to that `nodePort` on every target. It speaks the protocol of `robotlb/lb-protocol`, `tcp` by default; port 80 next to a redirect to HTTPS is the exception, see [HTTPS](#https).

A port the balancer cannot serve gets an error in the Service status, under `status.loadBalancer.ingress[].ports[]`, and the controller raises one `LoadBalancerPortsNotExposed` event:

- `robotlb.aenix.io/ProtocolNotSupported` for a UDP or SCTP port;
- `robotlb.aenix.io/NodePortNotAllocated` for a port without a `nodePort`, as with `allocateLoadBalancerNodePorts: false`.

A Service with no port the balancer can serve gets no new balancer; no reconcile changes an existing balancer or the status, and each fails with an event.

Every balancer service has a health check. Its interval, timeout and retries come from the `robotlb/lb-check-interval`, `robotlb/lb-timeout` and `robotlb/lb-retries` annotations or the matching defaults, and must stay within what the Hetzner Cloud API takes: 3 to 60 seconds, 1 to 60 seconds and 1 to 5. What is checked depends on the traffic policy:

| Policy | Default check | With the setting |
| --- | --- | --- |
| `Cluster` | TCP connect to the `nodePort` | `--cluster-healthz`: HTTP `GET /healthz` on port 10256, kube-proxy's health endpoint |
| `Local` | HTTP `GET /healthz` on the Service's `healthCheckNodePort`, which answers only on nodes with a ready endpoint | `--local-health-check=nodeport`: TCP connect to the `nodePort` |

A `Local` Service without a `healthCheckNodePort` is checked over TCP at the `nodePort`. `robotlb/lb-check-protocol` replaces the automatic check with one of each port's `nodePort`; see [health check annotations](annotations.md#health-check-annotations).

### PROXY protocol and ipMode

With `robotlb/lb-proxy-mode: "true"`, or `--default-lb-proxy-mode-enabled`, the balancer sends the PROXY protocol header to the targets.

The Service status carries an `ipMode` for each address. It is `Proxy` when the balancer speaks the PROXY protocol and `--default-ip-mode`, `VIP` by default, otherwise. `robotlb/ip-mode` overrides both. With `Proxy`, kube-proxy does not short-cut traffic from inside the cluster to the address, so it goes through the balancer and gets the PROXY header like traffic from outside.

## HTTPS

With `robotlb/lb-protocol: https` every port of the balancer, except a port 80 next to a redirect, terminates TLS, with the certificates of `robotlb/http-certificates`, or with the Service's managed certificate once it is issued; until then, see [managed certificates](#managed-certificates). [Annotations](annotations.md#http-and-https) lists what each HTTP annotation takes and needs.

### Managed certificates

`robotlb/http-managed-certificate-domains` asks for a certificate that Hetzner Cloud issues for the domains. The controller looks for a managed certificate labelled `robotlb/service-uid` with the Service's UID that has the same domains, in any order. When there is none, it creates one, labelled with the Service's UID and named after the balancer, followed by `-` and eight hexadecimal digits of a hash of the domains.

The controller does not wait for the issuance. Until Hetzner Cloud has issued the certificate:

- a port the balancer already serves over HTTPS keeps its certificates and takes its other settings;
- any other port is left as it is, or is not added yet;
- the reconcile does not fail. No reconcile of the Service is skipped, and it is reconciled again after 30 seconds, then after waits that double, never longer than `--resync-interval`.

When the issuance fails, the controller asks Hetzner Cloud to retry it, at most once per reconcile and never while an issuance runs. When Hetzner Cloud refuses to create the certificate or to retry its issuance, the refusal does not stop the rest of the balancer from converging, and a later reconcile tries again.

New domains get a new certificate: the controller creates it, moves the ports to it once it is issued, and then deletes the old one. Every successful reconcile deletes the Service's managed certificates for domains it no longer asks for, all of them when it asks for none, once neither a port of the balancer nor anything else uses them.

Only managed certificates labelled with the Service's UID are ever deleted. One that another balancer uses, or that Hetzner Cloud refuses to delete as `resource_in_use`, is kept without failing the reconcile or the release. A release leaves it in the project. A release deletes the certificates only once every balancer labelled with the Service's UID is gone: when a balancer cannot be deleted, the release keeps them and fails, and the next release tries both again.

### Port 80 and the redirect

`robotlb/http-redirect-http: "true"` turns the redirect on at the balancer's port 443, and the redirect holds port 80. While a port redirects, the balancer's service on port 80 is never deleted as unwanted, and the Service's port 80 is not added there again.

A port 80 of the Service next to the redirect serves plain HTTP on its own `nodePort` until the redirect can be turned on. A port 443 the balancer already serves over HTTPS turns it on with the certificates it has; one without certificates yet waits for the managed certificate. Then the service on port 80 is deleted and the redirect is turned on.

Without a port 80 in the Service, the balancer's service on port 80 is deleted at once, even while the redirect waits: the `nodePort` it sends to is no longer the Service's, and Kubernetes may give it to another Service.

## Service status

The controller writes `status.loadBalancer.ingress` with:

- the balancer's public IPv4 address;
- its public IPv6 address as well, with `--ipv6-ingress`;
- only its private IPv4 address when the Service asks for no public interface and its balancer has none, as contract item [N-K3](dev/contract.md#n-k3) says.

Each entry carries the `ipMode` and every port of the Service, with the error of a port the balancer cannot serve. An unchanged status is not written again.

## Events

The controller raises events on the Service through the core `v1` Events API, from the component `robotlb`; the chart's ClusterRole always grants creating and patching them.

| Reason | Type | When |
| --- | --- | --- |
| `SyncLoadBalancerFailed` | Warning | A reconcile or a release failed. The note says why, with a hint when the fix is in the Service, for example for a balancer that belongs to another Service. No event comes from a write that lost its optimistic lock, which is retried after a second, or from a failure to read the Service itself. |
| `LoadBalancerPortsNotExposed` | Warning | Some ports have no balancer service; raised when the controller writes the status, and the note lists the ports with the reason. |
| `LoadBalancerTargetsDropped` | Warning | The balancer type holds fewer targets than the Service has target addresses, counting the balancer's server and label selector targets; the note says how many addresses were left out. |
| `LoadBalancerTargetsMissing` | Warning | Hetzner Cloud refused some targets; the note gives their number, and the controller log says why. |
| `LoadBalancerPrimaryIPsNotApplied` | Warning | An existing balancer does not have the Primary IPs the Service names; a balancer takes Primary IPs only when it is created. |
| `LoadBalancerSettingIgnored` | Warning | The Service asks for something its balancer does without, such as `spec.sessionAffinity: ClientIP`: Hetzner Cloud balancers have no client IP affinity. |
| `LoadBalancerCertificatePending` | Normal | The managed certificate waits to be issued, and the HTTPS listeners that need it wait too. Raised when the certificate for its domains starts pending, unless its issuance failed or was refused first. The controller remembers this only while it runs, so a restart or a change of leader can announce the same pending certificate once more. |
| `LoadBalancerCertificateFailed` | Warning | Hetzner Cloud cannot issue the managed certificate, or refused to create it or to retry its issuance; the note gives Hetzner Cloud's reason. |
| `LoadBalancerCertificateInUse` | Warning | Managed certificates of the Service are kept because something else uses them; the note names them, with their users when Hetzner Cloud lists them. After a release it says they stay in the project and to delete them by hand if no one needs them. |

`LoadBalancerTargetsDropped`, `LoadBalancerTargetsMissing`, `LoadBalancerPrimaryIPsNotApplied`, `LoadBalancerSettingIgnored`, `LoadBalancerCertificateFailed` and `LoadBalancerCertificateInUse` describe a condition that lasts. Such a Warning is raised when the condition appears or its note changes, then at most once per `--resync-interval` while it lasts. The interval is measured between the starts of the reconciles that raise it, so a long reconcile can bring two of them closer together. Only a successful reconcile, as contract item [M-K1](dev/contract.md#m-k1) defines it, raises these Warnings and `LoadBalancerCertificatePending`, and only a release whose Hetzner Cloud calls end without an error raises `LoadBalancerCertificateInUse` for the certificates it left. M-K1 also lists the exceptions to the repeat. A reconcile that fails raises `SyncLoadBalancerFailed` instead, so a condition that comes with the failure, such as every target refused, shows only in its note. The controller keeps its Warnings, the waits after refused targets or a pending certificate, and the gauges in memory only, so a restart or a change of leader starts them over, and a lasting Warning can be raised again before its interval has passed. `SyncLoadBalancerFailed` is not one of them: it comes with every failed attempt, which the backoff spaces.

A repeated note is counted on its event. A different note becomes an event of its own until ten different notes of one reason follow each other within ten minutes; from then on client-go combines them on one event that carries the latest note. client-go also limits the events about one object, and each reason of a Service has its own share: a burst of at least 25 events, since the allowance refills during the burst, and then about one event every five minutes. The repeats of a lasting Warning reach that limit only with a resync interval under five minutes; a reason whose note keeps changing, or `SyncLoadBalancerFailed` on frequent attempts, can reach it at any interval.

The controller cuts every note to 1024 bytes. An event that client-go combines carries `(combined from similar events):` and a space before the latest note, so its message can be longer. The Hetzner Cloud token never appears in an event, a log line or an error: it is replaced wherever it occurs, inside a longer word too. A token shorter than 16 characters keeps the controller from starting. [Logs](#logs) says what redaction cannot reach. A failing Service gets no more `SyncLoadBalancerFailed` events than reconcile attempts. After an error the attempts back off from 5 seconds to 5 minutes; after the Hetzner Cloud rate limit they wait for the [pause](#hetzner-cloud-api-budget) instead.

## Balancer names and ownership

Every balancer the controller manages carries the Hetzner Cloud label `robotlb/service-uid` with the UID of its Service. The controller looks a Service's balancer up by that label first; only [adoption](#adoption) looks balancers up by name, and a release never does. A reconcile that finds more than one balancer with the label fails and changes none of them; a release deletes them all.

A new balancer is named:

- the value of `robotlb/balancer`, as it is;
- otherwise `<service>.<namespace>`, or `<cluster>.<service>.<namespace>` with `--cluster-name`.

A default name longer than 128 characters is cut to 111 and ends in `-` and the 16 hexadecimal digits of the FNV-1a 64-bit hash of the whole name, so two long names stay distinct.

A balancer is never renamed and never moved to another location, even when the annotations change. Two Services never share a balancer.

### Adoption

When no balancer carries the Service's label, the controller looks for an unlabelled balancer before it creates one. Without `robotlb/balancer` it tries two names, in this order:

1. the legacy name, which is the bare Service name;
2. the default name, `<service>.<namespace>` with the cluster name in front when one is set.

With `robotlb/balancer` it tries only that name. An unlabelled balancer under one of these names is adopted when all its targets are IP targets and at least one of them is an address of the Service's target nodes. Adoption adds the `robotlb/service-uid` label and keeps the balancer's name, its other labels, its ID and its addresses. From then on the balancer is reconciled like one the controller created.

A balancer is not adopted:

- when it has server or label selector targets;
- when none of its targets is a target node of the Service;
- while the Service has no target nodes at all.

Under the legacy name such a balancer, or one labelled for another Service, is passed over without an event, and the next name is tried; when no name gives a balancer, a new one is created under the default name, with new addresses. Under the default name, or the `robotlb/balancer` name, it is an error, since a new balancer cannot take a name that is in use. For an unlabelled balancer the event note says what to do: label it with the Service's UID if it is the Service's, or set `robotlb/balancer` to give the Service another name. While the Service has no target nodes, an unlabelled balancer with only IP targets is neither adopted nor passed over; the reconcile fails with a note that it waits for the nodes.

A balancer labelled with another Service's UID is never taken, whatever its name; under the default or `robotlb/balancer` name the event gives that UID and suggests setting `robotlb/balancer`. A balancer without the Service's label is never changed or deleted, except for the label that adoption adds. After adoption the balancer's IP targets become the Service's target addresses, so IP targets that are not among them are removed.

## Placement

A new balancer goes to the first of these that applies:

1. the location in `robotlb/lb-location`, else in `--default-lb-location`, which is empty by default;
2. the location of its Primary IP, from `robotlb/lb-primary-ipv4` or `robotlb/lb-primary-ipv6`;
3. the network zone of its private network, when all subnets of the network are in one zone; Hetzner Cloud picks a location there;
4. `hel1`.

When the Service joins a private network, a balancer outside the network's zones could not join it. So before the create, the controller checks that the network zone of the placement, whatever chose it, holds a subnet of the network, and looks the location up for that when the placement is a location. When the zone holds none, the create is refused before any change: the event names the network and its zones and says to set `robotlb/lb-location`. A location that does not exist is refused the same way, and the event names it. A network without any subnet is refused too, and needs a subnet first. Without a network, Hetzner Cloud checks the location when it creates the balancer.

A Primary IP in a network zone where the network has no subnet is refused before the create as well, with an event that names the Primary IP and the network. `robotlb/lb-location` does not fix that; a Primary IP in a zone of the network does, or none. [Primary IPs](annotations.md#primary-ips-and-reverse-dns) lists the other checks of a Primary IP.

A balancer that exists, created or [adopted](#adoption), is never moved to another zone, and the controller never refuses it for the zone it is in.

## Private-only balancers

`robotlb/lb-public-interface: "false"` asks for a balancer without a public interface. It needs a network, from `robotlb/lb-network` or `--default-network`; without one the Service is rejected with an event. The balancer is created in its network from the start; [Service status](#service-status) says which address the status carries.

A balancer is never left without an interface. Its public interface is turned off only while it is attached to a network, and turned on before its last network is detached. A private-only balancer therefore gets a public interface for the time it moves to another private IP, or to another network when Hetzner Cloud keeps it in one network at a time: the public interface is turned on, the balancer is detached and attached again, and the public interface is turned off. A private-only balancer that stays attached never gets its public interface turned on.

## Hetzner Cloud API budget

Hetzner Cloud limits the requests of a project per hour. The controller keeps its share small:

- A reconcile of a Service whose relevant state has not changed can be skipped, with no request, until the wait after the last successful one has passed: `--resync-interval`, or the shorter wait while Hetzner Cloud refuses some of its targets. The reconcile after a failed one is never skipped, and none is while the Service's managed certificate is not issued.
- A node heartbeat, or an EndpointSlice rebuilt on the same nodes, does not cause a reconcile that makes requests.
- A balancer that already matches gets no request that changes it.

The Hetzner Cloud calls of one reconcile or release run under a five minute deadline, so a call that hangs fails the reconcile instead of holding one of the `--max-concurrent-reconciles` workers.

Every request names go-robotlb and its version in the User-Agent. `locked`, `conflict` and `robot_unavailable` answers and 5xx errors are retried at most twice, after 1 and 2 seconds. Other errors, such as `invalid_input` or a 404, are not retried within the reconcile, and neither is a request that gets no answer within 30 seconds.

When Hetzner Cloud answers 429, the controller stops sending requests for every Service until a pause ends. The pause lasts as long as Hetzner Cloud needs, by its rate limit headers, to give 60 requests back, and at least 10 seconds and at most 16 minutes. Without usable headers it starts at one minute and doubles for each 429 in a row, up to 16 minutes. Services resume spread over a quarter of the pause, so they do not all start at once. The [rate limit metrics](#probes-and-metrics) show how much of the budget is left and whether requests are paused.

## Leader election

With `--leader-elect`, which the chart sets from `leaderElection.enabled`, only the replica that holds the lease reconciles. The other replicas make no Hetzner Cloud request. The lease is named by `--leader-election-id`; the chart sets it to the release's full name, in the release namespace. A replica that shuts down gives the lease up, so another one takes over without waiting for it to expire. Running more than one replica needs leader election; the chart refuses `replicas` above 1 without it.

## Logs

The controller writes its logs to standard output, one record per line, in `--log-format`. `--log-level` filters every line the controller and its libraries write through its logger: controller-runtime, client-go when it logs through the logger in its context, as for the informers and leader election, and Go's standard `log` package. logr has no warning level, so a library line that means a warning, such as a failed lease renewal, is an info line, and `warn` and `error` leave it out. klog's own lines are the exception: every level but `off` writes them, because klog hands its info, warning and fatal lines over as info and a fatal klog line ends the process. A lost lease still shows at every level, as the error the process exits with on standard error. A failed reconcile shows as an error line, which every level but `off` writes, and an event; one that the Hetzner Cloud rate limit stopped writes an info line instead, so at `warn` and `error` only its event shows.

Every log line is redacted as it is written, the controller's own records, klog's lines and those of the standard `log` package alike: the Hetzner Cloud token is replaced wherever it occurs. Redaction sees each line as the log handler wrote it, so a token inside a value the handler encodes, such as bytes it writes as base64 in JSON, keeps that encoding. A Go runtime panic and the error the process exits with go to standard error, outside the logger, and are not redacted.

## Probes and metrics

`/healthz` and `/readyz` on `--health-probe-bind-address`, `:8081` by default, answer on every replica.

`/metrics` on `--metrics-bind-address`, `:8080` by default, serves Prometheus metrics:

- controller-runtime's metrics of the `service` controller, such as `controller_runtime_reconcile_total` and `controller_runtime_reconcile_errors_total`, and of its work queue;
- `hcloud_api_requests_total` by `code`, `method` and `api_endpoint`, `hcloud_api_request_duration_seconds` by `method`, and `hcloud_api_in_flight_requests`, for the requests to Hetzner Cloud;
- `robotlb_balancers_managed`, `robotlb_services_targets_missing`, `robotlb_targets_dropped`, `robotlb_certificates_failed` and `robotlb_certificates_pending`, gauges of the served Services as their last successful reconcile since the controller started left them: the Services that have a balancer, those whose balancer refused targets, the targets the limits of the balancer types left out, the Services whose managed certificate failed or was refused, from that failure until it is issued or its domains change, and the other Services whose managed certificate is not issued yet. The controller remembers the failure only while it runs, so after a restart or a change of leader a retry still pending counts as pending until the next failure. A released Service no longer counts;
- `robotlb_hetzner_ratelimit_limit`, `robotlb_hetzner_ratelimit_remaining`, `robotlb_hetzner_ratelimit_gate_closed`, `robotlb_hetzner_ratelimit_pause_seconds` and `robotlb_hetzner_ratelimit_exceeded_total`, for the rate limit of the Hetzner Cloud API. The [chart README](../charts/robotlb/README.md#metrics) says what each one means and how to alert on the remaining requests.

The chart can expose the port with a Service and a Prometheus Operator ServiceMonitor; see the `metrics` values in the [chart README](../charts/robotlb/README.md).
