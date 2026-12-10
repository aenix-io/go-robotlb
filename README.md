# go-robotlb

go-robotlb is a Kubernetes controller under development for `Service` objects of type `LoadBalancer` on bare-metal Hetzner (Robot) nodes. Its goal is to give each such Service a Hetzner Cloud Load Balancer whose targets are the IP addresses of the nodes, either private vSwitch addresses or public ones.

It reads robotlb's configuration: the same `ROBOTLB_*` environment variables with the same defaults, and the same `robotlb/*` annotations. It labels and names its Hetzner balancers as robotlb does and adopts an unlabelled balancer it finds under the service's name, so that an existing robotlb installation can switch to go-robotlb and keep its balancers and their IP addresses.

## Status

Under development, not yet released. The controller gives each `LoadBalancer` Service it serves a Hetzner Cloud Load Balancer, writes the balancer's address to the Service status, and deletes the balancer when the Service goes. Documentation for installation, annotations and switching from robotlb comes with the first release.

A new balancer for a Service that joins a private network is not created in a network zone where that network has no subnet; the Service gets an error that names the network and its zones, and setting `robotlb/lb-location` to a location in one of those zones fixes it.

## Helm chart

The controller is deployed with the chart in [charts/robotlb](charts/robotlb); its [README](charts/robotlb/README.md) lists every value. A release publishes the chart to `oci://ghcr.io/aenix-io/charts/robotlb` and the image to `ghcr.io/aenix-io/robotlb`, both signed with cosign.

## Development

See [CONTRIBUTING.md](CONTRIBUTING.md). The behaviour the controller guarantees is catalogued in [docs/dev/contract.md](docs/dev/contract.md).

## License

Apache License 2.0, see [LICENSE](LICENSE).
