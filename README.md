# go-robotlb

go-robotlb is a Kubernetes controller under development for `Service` objects of type `LoadBalancer` on bare-metal Hetzner (Robot) nodes. Its goal is to give each such Service a Hetzner Cloud Load Balancer whose targets are the IP addresses of the nodes, either private vSwitch addresses or public ones.

It reads robotlb's configuration: the same `ROBOTLB_*` environment variables with the same defaults, except that `ROBOTLB_DEFAULT_LB_LOCATION` is empty by default, and the same `robotlb/*` annotations. Set `ROBOTLB_DEFAULT_LB_LOCATION` to `hel1` to keep placing new balancers as robotlb did. It labels and names its Hetzner balancers as robotlb does and adopts an unlabelled balancer it finds under the service's name, so that an existing robotlb installation can switch to go-robotlb and keep its balancers and their IP addresses.

## Status

Under development, not yet released. The controller gives each `LoadBalancer` Service it serves a Hetzner Cloud Load Balancer, writes the balancer's address to the Service status, and deletes the balancer, and the managed certificates it created that no other balancer uses, when the Service goes. When it stops serving a Service that still exists, for example once `ROBOTLB_HANDLE_UNCLASSED` is turned off, it first removes the balancer's addresses from the Service status and leaves the addresses of another controller there. A balancer deleted or unlabelled by hand is not found, so its address stays. A failed reconcile raises `SyncLoadBalancerFailed` on every attempt and is retried after a backoff from 5 seconds to 5 minutes, or after the pause of Hetzner's rate limit; a write that lost a conflict is retried after a second without an event. A Warning about a condition that lasts, such as targets the balancer refused, repeats at most once per resync interval while it lasts; with a resync interval under five minutes, each reason slows to about one event every five minutes after a burst of at least 25. The controller remembers its Warnings only while it runs, so a restart or a change of leader raises the lasting ones again. Documentation for installation, annotations and switching from robotlb comes with the first release.

A new balancer goes to the location the Service or `ROBOTLB_DEFAULT_LB_LOCATION` names, else to the location of its Primary IP, else to the network zone of its private network when all subnets of the network are in one zone, else to `hel1`. For a Service that joins a private network, it is not created in a network zone where that network has no subnet: the Service gets an error that names the network and its zones, and setting `robotlb/lb-location` to a location in one of those zones fixes it. A Primary IP in such a zone is refused the same way, and no `robotlb/lb-location` fixes that: a Primary IP in a zone where the network has a subnet does, or a Service without the Primary IP annotation.

A Service that redirects HTTP to HTTPS keeps port 80 as plain HTTP on its own node port until the redirect takes the port; with a managed certificate that waits for the certificate to be issued.

## Helm chart

The controller is deployed with the chart in [charts/robotlb](charts/robotlb); its [README](charts/robotlb/README.md) lists every value. A release publishes the chart to `oci://ghcr.io/aenix-io/charts/robotlb` and the image to `ghcr.io/aenix-io/robotlb`, both signed with cosign.

## Development

See [CONTRIBUTING.md](CONTRIBUTING.md). The behaviour the controller guarantees is catalogued in [docs/dev/contract.md](docs/dev/contract.md).

## License

Apache License 2.0, see [LICENSE](LICENSE).
