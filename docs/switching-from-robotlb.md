# Switching from robotlb

go-robotlb reads the interface of robotlb: its environment variables, annotations, balancer names, labels, finalizer and class. A cluster that runs robotlb can replace the controller with go-robotlb and keep its Hetzner Cloud balancers, with their IDs and addresses. This page lists what go-robotlb reads the same way, the behaviour to check before switching, and commands that find the Services and balancers worth a look.

## What stays the same

Environment variables. go-robotlb reads these 15 variables under the same names, all but `ROBOTLB_DEFAULT_LB_LOCATION` with the same defaults; see item 10 for that one:

`ROBOTLB_HCLOUD_TOKEN`, `ROBOTLB_CLUSTER_NAME`, `ROBOTLB_DEFAULT_NETWORK`, `ROBOTLB_DYNAMIC_NODE_SELECTOR`, `ROBOTLB_DEFAULT_LB_RETRIES`, `ROBOTLB_DEFAULT_LB_TIMEOUT`, `ROBOTLB_DEFAULT_LB_INTERVAL`, `ROBOTLB_DEFAULT_LB_LOCATION`, `ROBOTLB_DEFAULT_LB_TYPE`, `ROBOTLB_DEFAULT_LB_ALGORITHM`, `ROBOTLB_DEFAULT_LB_PROXY_MODE_ENABLED`, `ROBOTLB_DEFAULT_IP_MODE`, `ROBOTLB_IPV6_INGRESS`, `ROBOTLB_RESYNC_INTERVAL`, `ROBOTLB_LOG_LEVEL`.

The other variables in [configuration.md](configuration.md) exist only in go-robotlb. This page assumes they keep their defaults.

Annotations. Services keep their `robotlb/*` annotations; go-robotlb reads them under the same keys. [annotations.md](annotations.md) lists the values each one takes.

Balancers. go-robotlb finds a Service's balancer by the Hetzner Cloud label `robotlb/service-uid` with the Service's UID, and keeps using it under its current name. A balancer without the label can be adopted under one of the names [adoption](behaviour.md#adoption) lists. Adoption adds the label, and the balancer keeps its ID, name, addresses and other labels.

Kubernetes objects. The finalizer is `robotlb/finalizer`, Services of class `robotlb` are served, and a failed reconcile raises a Warning event with the reason `SyncLoadBalancerFailed`.

Helm chart. go-robotlb's chart takes the token from a Secret listed in `existingSecrets` and other settings as `ROBOTLB_*` variables in `envs`. A values file written for robotlb's chart renders with it, and each of its keys lands where go-robotlb's chart puts it. Its [README](../charts/robotlb/README.md) lists every value.

## Behaviour to check

The rules below are how go-robotlb behaves. Check each against the cluster before switching.

1. `robotlb/node-selector` filters the target nodes under every `externalTrafficPolicy` and with `--dynamic-node-selector=false` alike. A Service with the annotation targets only the nodes it selects.
2. Cordoned and `NotReady` nodes stay targets, and the balancer's health check takes a node that does not answer out of rotation. A node stops being a target when it has the `node.kubernetes.io/exclude-from-external-load-balancers` label, is being deleted, or carries the `ToBeDeletedByClusterAutoscaler` taint.
3. A Service with `externalTrafficPolicy: Local` is health-checked over HTTP at `/healthz` on its `healthCheckNodePort`, so only nodes with a ready endpoint get traffic. `--local-health-check=nodeport` checks the `nodePort` over TCP instead.
4. A Service with the PROXY protocol gets `ipMode: Proxy` in its status, so traffic from inside the cluster goes through the balancer too. `robotlb/ip-mode: VIP` keeps `VIP`.
5. Health check settings outside what the Hetzner Cloud API takes are refused: interval 3 to 60 seconds, timeout 1 to 60 seconds, retries 1 to 5. A variable outside these ranges stops the controller from starting, and an annotation outside them is rejected like any [invalid annotation](annotations.md#invalid-annotations).
6. Besides `robotlb`, the controller serves the class `robotlb.aenix.io/hetzner` by default, and Services without a class while `--handle-unclassed` is on, which it is by default. `--lb-class` sets the other class. Changing `--lb-class` or turning `--handle-unclassed` off later releases the Services the controller stops serving and deletes their balancers.
7. When go-robotlb releases a Service that still exists, it first removes the addresses of the Service's balancers from `status.loadBalancer.ingress`, whatever the Service's type and class, and leaves the entries of another controller there. A balancer deleted or unlabelled by hand is not found, so its address stays; see [lifecycle of a Service](behaviour.md#lifecycle-of-a-service).
8. A new balancer for a Service with a private network is created only in a location whose zone holds a subnet of the network; elsewhere the create is refused, see [placement](behaviour.md#placement). go-robotlb never refuses or moves a balancer that already exists, or that it adopts, for its zone.
9. A Service with `spec.loadBalancerSourceRanges`, or with a `service.beta.kubernetes.io/load-balancer-source-ranges` annotation that is not blank, is refused: Hetzner Cloud firewalls do not apply to load balancers, so the ranges could not be enforced. See [invalid annotations](annotations.md#invalid-annotations).
10. `ROBOTLB_DEFAULT_LB_LOCATION` is empty by default, where robotlb's default is `hel1`. A new balancer without `robotlb/lb-location` then goes to the location of its Primary IP, else to the network zone of its private network when all subnets of the network are in one zone, else to `hel1`; see [placement](behaviour.md#placement). Balancers that exist stay where they are. Set the variable to `hel1` to keep `hel1` for every new balancer without the annotation.
11. `ROBOTLB_HCLOUD_TOKEN` must be at least 16 characters; a shorter one keeps go-robotlb from starting. A Hetzner Cloud API token has 64.

## Before switching

Stop the old controller before go-robotlb starts, so that two controllers never work on one balancer. The commands below need `kubectl`, `jq`, and the `hcloud` CLI with a context for the Hetzner Cloud project.

The commands for items 1, 9 and 10 list only the Services go-robotlb serves: those without a class, of class `robotlb`, or of class `robotlb.aenix.io/hetzner`, which a custom `--lb-class` replaces.

Served Services with `robotlb/node-selector`, with their traffic policy and selector, for item 1:

```bash
kubectl get services --all-namespaces --output json \
  | jq --raw-output '.items[]
      | select(.spec.type == "LoadBalancer" and (.spec.loadBalancerClass // "" | IN("", "robotlb", "robotlb.aenix.io/hetzner")))
      | select(.metadata.annotations["robotlb/node-selector"] != null)
      | "\(.metadata.namespace)/\(.metadata.name)\t\(.spec.externalTrafficPolicy)\t\(.metadata.annotations["robotlb/node-selector"])"'
```

Each of these targets only the nodes its selector matches, whatever its traffic policy and `--dynamic-node-selector` say.

Served Services with source ranges, for item 9:

```bash
kubectl get services --all-namespaces --output json \
  | jq --raw-output '.items[]
      | select(.spec.type == "LoadBalancer" and (.spec.loadBalancerClass // "" | IN("", "robotlb", "robotlb.aenix.io/hetzner")))
      | select((.spec.loadBalancerSourceRanges // []) != [] or (.metadata.annotations["service.beta.kubernetes.io/load-balancer-source-ranges"] // "" | test("\\S")))
      | "\(.metadata.namespace)/\(.metadata.name)"'
```

Each of these that is not paused gets an event, and no reconcile changes its balancer until the ranges are removed; meanwhile the balancer is open to every address.

Served Services without `robotlb/lb-location`, for item 10:

```bash
kubectl get services --all-namespaces --output json \
  | jq --raw-output '.items[]
      | select(.spec.type == "LoadBalancer" and (.spec.loadBalancerClass // "" | IN("", "robotlb", "robotlb.aenix.io/hetzner")))
      | select(.metadata.annotations["robotlb/lb-location"] == null)
      | "\(.metadata.namespace)/\(.metadata.name)"'
```

Unless `ROBOTLB_DEFAULT_LB_LOCATION` is set, each of these that gets a new balancer is placed as item 10 says, which includes one whose balancer go-robotlb neither finds by its label nor adopts.

`LoadBalancer` Services without a class, which go-robotlb serves by default, to check against item 6:

```bash
kubectl get services --all-namespaces --output json \
  | jq --raw-output '.items[]
      | select(.spec.type == "LoadBalancer" and .spec.loadBalancerClass == null)
      | "\(.metadata.namespace)/\(.metadata.name)"'
```

Balancers without the `robotlb/service-uid` label:

```bash
hcloud load-balancer list --output json \
  | jq --raw-output '.[] | select(.labels["robotlb/service-uid"] == null) | "\(.id)\t\(.name)"'
```

For each balancer listed, check whether it belongs to a Service and whether go-robotlb will adopt it, by the rules in [adoption](behaviour.md#adoption), which also say what happens to a balancer it does not adopt. To keep a balancer that adoption does not take, label it by hand with the Service's UID before go-robotlb starts:

```bash
uid="$(kubectl get service <name> --namespace <namespace> --output jsonpath='{.metadata.uid}')"
hcloud load-balancer add-label <balancer> "robotlb/service-uid=${uid}"
```

If the balancer belongs to something else, set `robotlb/balancer` on the Service to give it a balancer of another name.
