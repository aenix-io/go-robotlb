# go-robotlb

go-robotlb is a Kubernetes controller that gives a `Service` of type `LoadBalancer` a Hetzner Cloud Load Balancer whose targets are the nodes of the cluster, for clusters on bare-metal Hetzner (Robot) servers. It targets the nodes' private addresses in a Hetzner Cloud network or their public addresses, writes the balancer's address to the Service status, and deletes the balancer, and the managed certificates it created that no other balancer uses, when the Service goes ([M-S2](docs/dev/contract.md#m-s2)). Contract items [M-S1](docs/dev/contract.md#m-s1), [M-C1](docs/dev/contract.md#m-c1), [M-C2](docs/dev/contract.md#m-c2) and [M-K1](docs/dev/contract.md#m-k1) have the exact rules for the rest.

It reads robotlb's configuration, annotations, balancer names and labels, so a cluster that runs robotlb can switch to go-robotlb and keep its balancers and their addresses, except those of [Services with a service proxy label](docs/switching-from-robotlb.md#services-that-lose-their-balancer); see [switching from robotlb](docs/switching-from-robotlb.md). One default differs: `ROBOTLB_DEFAULT_LB_LOCATION` is empty ([M-P1](docs/dev/contract.md#m-p1)). Set it to `hel1` to keep placing new balancers as robotlb did.

## Install

A release is installed from the chart registry as below. To run a commit that is not released, install the chart from a checkout as its [README](charts/robotlb/README.md#installing) shows, with an image built by `make container` and pushed to a registry the cluster can pull from, set in `image.repository` and `image.tag`.

The controller needs a Hetzner Cloud API token with read and write access to the project. Keep it in a Secret and list the Secret in the chart's `existingSecrets`:

```bash
kubectl create namespace robotlb-system
kubectl create secret generic hcloud-token --namespace robotlb-system \
  --from-literal=ROBOTLB_HCLOUD_TOKEN=<token>
helm install robotlb oci://ghcr.io/aenix-io/charts/robotlb --version <version> \
  --namespace robotlb-system --set 'existingSecrets[0]=hcloud-token'
```

Controller settings go into the chart's `envs` value as `ROBOTLB_*` variables, for example a private network for the balancers:

```yaml
envs:
  ROBOTLB_DEFAULT_NETWORK: my-network
```

## Example

```yaml
apiVersion: v1
kind: Service
metadata:
  name: web
  namespace: default
  annotations:
    robotlb/balancer-type: lb21
spec:
  type: LoadBalancer
  loadBalancerClass: robotlb.aenix.io/hetzner
  selector:
    app: web
  ports:
    - name: http
      port: 80
      targetPort: 8080
```

The controller creates a balancer named `web.default` that listens on port 80 and forwards to the Service's `nodePort` on the target nodes, then writes the balancer's public address to `status.loadBalancer.ingress`. The class can be left out: Services without a class are served by default. A Service with the label `service.kubernetes.io/service-proxy-name` is not served unless `ROBOTLB_SERVICE_PROXY_NAME` is set to the label's value; see [Services of another service proxy](docs/behaviour.md#services-of-another-service-proxy). Contract items [M-S1](docs/dev/contract.md#m-s1), [M-O1](docs/dev/contract.md#m-o1) and [M-L1](docs/dev/contract.md#m-l1) have the exact rules.

## Placement and HTTPS

A new balancer goes to the location the Service or `ROBOTLB_DEFAULT_LB_LOCATION` names, else to the location of its Primary IP, else to the network zone of its private network when all subnets of the network are in one zone, else to `hel1`. For a Service that joins a private network, it is not created in a network zone where that network has no subnet ([N-L14](docs/dev/contract.md#n-l14)): the Service gets an error that names the network and its zones, and setting `robotlb/lb-location` to a location in one of those zones fixes it; a network without any subnet needs a subnet first. A Primary IP in such a zone is refused the same way, and `robotlb/lb-location` does not fix that: a Primary IP in a zone where the network has a subnet does, or a Service without the Primary IP annotation. See [placement](docs/behaviour.md#placement) and contract items [M-L7](docs/dev/contract.md#m-l7), [N-L14](docs/dev/contract.md#n-l14) and [M-L6](docs/dev/contract.md#m-l6).

A Service that redirects HTTP to HTTPS serves port 80 as plain HTTP on its own node port while the redirect waits; with a managed certificate, the redirect waits for the certificate to be issued. See [HTTPS](docs/behaviour.md#https) and contract item [N-L11](docs/dev/contract.md#n-l11).

## Release and warnings

When the controller stops serving a Service that is not being deleted, for example once `ROBOTLB_HANDLE_UNCLASSED` is turned off or the Service gets a `service.kubernetes.io/service-proxy-name` label, it first removes the balancer's addresses from the Service status and leaves the addresses of another controller there. A balancer deleted or unlabelled by hand is not found, so its address stays. See [lifecycle of a Service](docs/behaviour.md#lifecycle-of-a-service) and contract item [M-S2](docs/dev/contract.md#m-s2).

A Service without the controller's finalizer is not released when it is deleted or stops being served, for example after the finalizer was removed by hand from a Service stuck in Terminating. The controller then forgets its in-memory records by name and does not delete its balancer. A Service recreated under the same name drops the previous UID's records ([M-S4](docs/dev/contract.md#m-s4)).

A failed reconcile raises `SyncLoadBalancerFailed` and is retried after a backoff from 5 seconds to 5 minutes, or after the pause of Hetzner's rate limit. When a status write conflict is the reconcile's only failure, or a conflict on the status clear or the finalizer removal is a release's only failure, it is retried without that event after waits that double from 1 second to 5 minutes, and the Service counts in the `robotlb_services_conflict_backoff` gauge until it is reconciled successfully, released or forgotten by name; a sole conflict on adding the finalizer is retried after 1 second. Outside rate-limit handling, a status conflict joined with another failure suppresses neither the event nor the returned error. When a rate limit and a status write conflict coincide, the pause applies and the event is raised. A Warning about a condition that lasts, such as targets the balancer refused, repeats about once per resync interval while it lasts, measured between the starts of the reconciles that raise it, so a long reconcile can bring two of them closer together; with a resync interval under five minutes, each reason slows to about one event every five minutes after a burst of at least 25. The controller keeps its Warnings in memory, so after a restart, a change of leader, a completed release or name-based cleanup a lasting one can be raised again before its interval has passed. See [events](docs/behaviour.md#events); contract item [M-K1](docs/dev/contract.md#m-k1) has the exact rule.

## Documentation

- [Configuration](docs/configuration.md): the settings, their environment variables and their defaults.
- [Annotations](docs/annotations.md): what a Service can ask of its balancer.
- [Behaviour](docs/behaviour.md): which Services are served and how they are released, targets, health checks, HTTPS and managed certificates, status, events, names and adoption, placement, private-only balancers, the API budget, leader election, logs and metrics.
- [Switching from robotlb](docs/switching-from-robotlb.md): what stays the same and what to check first.

## Helm chart

The chart is in [charts/robotlb](charts/robotlb); its [README](charts/robotlb/README.md) lists the values. A release publishes the chart to `oci://ghcr.io/aenix-io/charts/robotlb` and the image to `ghcr.io/aenix-io/robotlb`, both signed with cosign.

## Development

See [CONTRIBUTING.md](CONTRIBUTING.md). The behaviour the controller guarantees is catalogued in [docs/dev/contract.md](docs/dev/contract.md).

## License

Apache License 2.0, see [LICENSE](LICENSE).
