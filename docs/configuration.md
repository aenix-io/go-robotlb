# Configuration

The controller reads every setting from a command-line flag or from an environment variable. The variable is `ROBOTLB_` followed by the flag name in upper case with `-` as `_`: `--default-lb-type` is `ROBOTLB_DEFAULT_LB_TYPE`. A flag wins over its variable, and the variable wins over the default. `robotlb --help` prints the same list as the table below.

With the Helm chart, put settings in the `envs` value as `NAME: value` and the token in a Secret listed in `existingSecrets`. The chart sets the metrics and probe addresses and the leader election variables itself and refuses them in `envs`: the addresses come from its `metrics` and `probes` values, `ROBOTLB_LEADER_ELECTION_ID` is always the release's full name, and `ROBOTLB_LEADER_ELECT` and the lease namespace follow `leaderElection.enabled`.

## Values and validation

The controller checks its settings before it starts. When any is invalid it exits, and the error names each invalid setting by its flag and its variable, so a single run reports every mistake, a boolean given as a flag included. `--default-lb-location`, `--default-lb-type` and `--default-network` name things in Hetzner Cloud and are not checked at start. A type or network Hetzner Cloud does not know fails the reconcile of each Service that uses it, and a location it does not know fails the create of each new balancer that uses it, with a `SyncLoadBalancerFailed` event.

- Booleans are `true` or `false`. `1`, `0`, `t`, `f`, `T`, `F`, `TRUE`, `True`, `FALSE` and `False` are accepted as well.
- Integers are decimal: `010` is ten. A value outside the range a setting gives is refused.
- Durations are whole seconds.
- Names are checked the way Kubernetes checks them: `--cluster-name` and `--leader-election-namespace` are DNS labels, `--leader-election-id` is a DNS subdomain, and `--lb-class` is a qualified name.
- A listen address is `host:port`, where the host is empty for every interface, an IP address or `localhost`; `0` turns the listener off.
- An empty environment variable counts as unset, and the default applies.
- A boolean flag without a value, such as `--leader-elect`, is `true`.

## Settings

| Flag | Variable | Default | What it does |
| --- | --- | --- | --- |
| `--hcloud-token` | `ROBOTLB_HCLOUD_TOKEN` | empty | Hetzner Cloud API token. Required, at least 16 characters; a shorter one keeps the controller from starting, and the error does not show it. Logs, events and errors never show it; see [logs](behaviour.md#logs). |
| `--hcloud-endpoint` | `ROBOTLB_HCLOUD_ENDPOINT` | empty | Base URL of the Hetzner Cloud API, for tests and API mirrors; empty is the public API. An `http` or `https` URL with a host and without credentials, query or fragment. Over `http` the token travels unencrypted. |
| `--cluster-name` | `ROBOTLB_CLUSTER_NAME` | empty | Put in front of default balancer names, for clusters that share a Hetzner Cloud project. See [balancer names](behaviour.md#balancer-names-and-ownership). |
| `--default-network` | `ROBOTLB_DEFAULT_NETWORK` | empty | Private network a balancer is attached to when the Service names none with `robotlb/lb-network`. With a network the targets are the nodes' private addresses. |
| `--dynamic-node-selector` | `ROBOTLB_DYNAMIC_NODE_SELECTOR` | `true` | Choose target nodes by the Service's external traffic policy. `false` targets every admitted node `robotlb/node-selector` selects, whatever the policy. |
| `--default-lb-retries` | `ROBOTLB_DEFAULT_LB_RETRIES` | `3` | Health check retries, 1 to 5. |
| `--default-lb-timeout` | `ROBOTLB_DEFAULT_LB_TIMEOUT` | `10` | Health check timeout in seconds, 1 to 60. |
| `--default-lb-interval` | `ROBOTLB_DEFAULT_LB_INTERVAL` | `15` | Health check interval in seconds, 3 to 60. |
| `--default-lb-location` | `ROBOTLB_DEFAULT_LB_LOCATION` | empty | Hetzner Cloud location of new balancers. Empty places a new balancer by its Primary IP or its network, else in `hel1`; see [placement](behaviour.md#placement). |
| `--default-lb-type` | `ROBOTLB_DEFAULT_LB_TYPE` | `lb11` | Hetzner Cloud balancer type. |
| `--default-lb-algorithm` | `ROBOTLB_DEFAULT_LB_ALGORITHM` | `least-connections` | Balancer algorithm: `round-robin` or `least-connections`. |
| `--default-lb-proxy-mode-enabled` | `ROBOTLB_DEFAULT_LB_PROXY_MODE_ENABLED` | `false` | Send the PROXY protocol header to the targets. |
| `--default-ip-mode` | `ROBOTLB_DEFAULT_IP_MODE` | `VIP` | `ipMode` written to the Service status: `VIP` or `Proxy`. A Service with the PROXY protocol gets `Proxy` whatever this says. |
| `--ipv6-ingress` | `ROBOTLB_IPV6_INGRESS` | `false` | Write the balancer's public IPv6 address to the Service status next to the IPv4 one. |
| `--resync-interval` | `ROBOTLB_RESYNC_INTERVAL` | `300` | Seconds from a successful reconcile to the next one of a Service nothing changed, 1 to 31536000; shorter while Hetzner Cloud refuses some of its targets or its managed certificate is not issued. |
| `--log-level` | `ROBOTLB_LOG_LEVEL` | `INFO` | `off`, `error`, `warn`, `info`, `debug` or `trace` in any case, or `0` to `5`; empty is `info`. It filters the lines of the controller and its libraries alike; every level but `off` keeps klog's own lines. See [logs](behaviour.md#logs). |
| `--log-format` | `ROBOTLB_LOG_FORMAT` | `json` | `json` or `text`. |
| `--lb-class` | `ROBOTLB_LB_CLASS` | `robotlb.aenix.io/hetzner` | `spec.loadBalancerClass` the controller serves, besides `robotlb`. Changing it releases the Services of the old class and deletes their balancers. |
| `--handle-unclassed` | `ROBOTLB_HANDLE_UNCLASSED` | `true` | Serve `LoadBalancer` Services without a class. Turning it off releases those Services and deletes their balancers. |
| `--leader-elect` | `ROBOTLB_LEADER_ELECT` | `false` | Reconcile only while holding the leader lease. Needed to run more than one replica. |
| `--leader-election-namespace` | `ROBOTLB_LEADER_ELECTION_NAMESPACE` | empty | Namespace of the leader lease; empty is the controller's own. |
| `--leader-election-id` | `ROBOTLB_LEADER_ELECTION_ID` | `robotlb-leader` | Name of the leader lease. |
| `--metrics-bind-address` | `ROBOTLB_METRICS_BIND_ADDRESS` | `:8080` | Listen address of the Prometheus metrics endpoint; `0` turns it off. |
| `--health-probe-bind-address` | `ROBOTLB_HEALTH_PROBE_BIND_ADDRESS` | `:8081` | Listen address of `/healthz` and `/readyz`; `0` turns them off. |
| `--cluster-healthz` | `ROBOTLB_CLUSTER_HEALTHZ` | `false` | Health-check the nodes of `externalTrafficPolicy: Cluster` Services over HTTP at port 10256, path `/healthz`, instead of over TCP at the nodePort. |
| `--local-health-check` | `ROBOTLB_LOCAL_HEALTH_CHECK` | `healthcheck-nodeport` | Health check of `externalTrafficPolicy: Local` Services: `healthcheck-nodeport` checks the Service's `healthCheckNodePort` over HTTP, `nodeport` checks the nodePort over TCP. |
| `--max-concurrent-reconciles` | `ROBOTLB_MAX_CONCURRENT_RECONCILES` | `4` | Services reconciled at the same time, 1 or more. |

The health check interval, timeout and retries, location, type, algorithm, PROXY protocol, network and `ipMode` settings are defaults: a Service overrides each of them with an [annotation](annotations.md).
