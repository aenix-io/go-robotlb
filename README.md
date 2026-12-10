# go-robotlb

go-robotlb is a Kubernetes controller under development for `Service` objects of type `LoadBalancer` on bare-metal Hetzner (Robot) nodes. Its goal is to give each such Service a Hetzner Cloud Load Balancer whose targets are the IP addresses of the nodes, either private vSwitch addresses or public ones.

It reads robotlb's configuration: the same `ROBOTLB_*` environment variables with the same defaults. Compatibility with robotlb's `robotlb/*` annotations and with the labels and names of its Hetzner balancers is planned, so that an existing robotlb installation can switch to go-robotlb and keep its balancers and their IP addresses.

## Status

Under development, not yet usable. The binary reads and validates its configuration and starts a controller manager with health probes; it does not manage load balancers yet. Documentation for installation, annotations and switching from robotlb comes with the first release.

## Helm chart

The controller is deployed with the chart in [charts/robotlb](charts/robotlb); its [README](charts/robotlb/README.md) lists every value. A release publishes the chart to `oci://ghcr.io/aenix-io/charts/robotlb` and the image to `ghcr.io/aenix-io/robotlb`, both signed with cosign.

## Development

See [CONTRIBUTING.md](CONTRIBUTING.md). The behaviour the controller guarantees is catalogued in [docs/dev/contract.md](docs/dev/contract.md).

## License

Apache License 2.0, see [LICENSE](LICENSE).
