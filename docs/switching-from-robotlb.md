# Switching from robotlb

go-robotlb reads the interface of robotlb: its environment variables, annotations, balancer names, labels, finalizer and class. A cluster that runs robotlb can replace the controller with go-robotlb and keep its Hetzner Cloud balancers, with their IDs and addresses, except for the [Services that lose their balancer](#services-that-lose-their-balancer) ([M-P1](dev/contract.md#m-p1), [M-O2](dev/contract.md#m-o2)). This page lists what go-robotlb reads the same way, the behaviour to check before switching, and commands that find the Services and balancers worth a look.

## Services that lose their balancer

go-robotlb deletes the balancers it finds for Services that have the label `service.kubernetes.io/service-proxy-name`, unless `ROBOTLB_SERVICE_PROXY_NAME` is set to the label's value. It releases every such Service that carries the `robotlb/finalizer` finalizer on the first reconcile after the switch, and `robotlb/paused` does not prevent it. A balancer created again later can get another address. The label hands a Service to a service proxy other than the cluster's default one, which opens no node ports for it. Its balancer has no working target, unless that other proxy opens the node ports itself ([M-S1](dev/contract.md#m-s1), [M-S2](dev/contract.md#m-s2)).

List the Services go-robotlb will release, with the value of the label, before the switch:

```bash
kubectl get services --all-namespaces --output json \
  | jq --raw-output '.items[]
      | select(.metadata.finalizers // [] | index("robotlb/finalizer"))
      | select(.metadata.labels // {} | has("service.kubernetes.io/service-proxy-name"))
      | "\(.metadata.namespace)/\(.metadata.name)\t\(.metadata.labels["service.kubernetes.io/service-proxy-name"])"'
```

A listed Service loses its balancer when the balancer carries the Hetzner Cloud label `robotlb/service-uid` with the Service's UID. One without a balancer, for example because its ports have no `nodePort`, keeps its status and loses the finalizer and any managed certificate labelled for it that nobody else uses.

A balancer without the `robotlb/service-uid` label is neither deleted nor adopted here: it stays in the project unmanaged, and its address stays in the Service status. robotlb before 0.1.4 did not set this label, so a balancer it made has none unless a later version added it. The command for [balancers without the label](#before-switching) lists them. Delete such a balancer by hand if no one needs it, or add `robotlb/service-uid` before the switch to have go-robotlb delete it.

To keep the balancer of a listed Service, do one of these before go-robotlb starts:

- Remove the label from the Service, if the cluster's default service proxy should serve it.
- Set `ROBOTLB_SERVICE_PROXY_NAME` to the label's value, if the cluster's own service proxy is configured with that name. go-robotlb then serves only the Services labelled with that value and releases all the others it owns, those without the label included, and deletes their balancers.

See [Services of another service proxy](behaviour.md#services-of-another-service-proxy) for the rule.

## What stays the same

Environment variables. go-robotlb reads these 15 variables under the same names, all but `ROBOTLB_DEFAULT_LB_LOCATION` with the same defaults ([M-P1](dev/contract.md#m-p1)); see item 10 for that one:

`ROBOTLB_HCLOUD_TOKEN`, `ROBOTLB_CLUSTER_NAME`, `ROBOTLB_DEFAULT_NETWORK`, `ROBOTLB_DYNAMIC_NODE_SELECTOR`, `ROBOTLB_DEFAULT_LB_RETRIES`, `ROBOTLB_DEFAULT_LB_TIMEOUT`, `ROBOTLB_DEFAULT_LB_INTERVAL`, `ROBOTLB_DEFAULT_LB_LOCATION`, `ROBOTLB_DEFAULT_LB_TYPE`, `ROBOTLB_DEFAULT_LB_ALGORITHM`, `ROBOTLB_DEFAULT_LB_PROXY_MODE_ENABLED`, `ROBOTLB_DEFAULT_IP_MODE`, `ROBOTLB_IPV6_INGRESS`, `ROBOTLB_RESYNC_INTERVAL`, `ROBOTLB_LOG_LEVEL`.

The other variables in [configuration.md](configuration.md) are new in go-robotlb. The rest of this page assumes they keep their defaults.

Annotations. Services keep their `robotlb/*` annotations; go-robotlb reads them under the same keys. [annotations.md](annotations.md) lists the values each one takes.

Balancers. go-robotlb finds a Service's balancer by the Hetzner Cloud label `robotlb/service-uid` with the Service's UID, and keeps using it under its current name. A balancer without the label can be adopted under one of the names [adoption](behaviour.md#adoption) lists. Adoption adds the label, and the balancer keeps its ID, name, addresses and other labels. Contract items [M-O1](dev/contract.md#m-o1) and [M-O2](dev/contract.md#m-o2) have the exact rules.

Kubernetes objects. The finalizer is `robotlb/finalizer`, Services of class `robotlb` are served, and a failed reconcile raises a Warning event with the reason `SyncLoadBalancerFailed` ([M-K1](dev/contract.md#m-k1)).

Helm chart. go-robotlb's chart takes the token from a Secret listed in `existingSecrets` and other settings as `ROBOTLB_*` variables in `envs`. A values file written for robotlb's chart renders with it, and each of its keys lands where go-robotlb's chart puts it ([M-D1](dev/contract.md#m-d1)). Its [README](../charts/robotlb/README.md) lists the values.

## Behaviour to check

The rules below are how go-robotlb behaves. Check each against the cluster before switching.

1. `robotlb/node-selector` filters the target nodes under either `externalTrafficPolicy` and with `--dynamic-node-selector=false` alike. A node the annotation does not select is not a target ([M-C1](dev/contract.md#m-c1)).
2. Cordoned and `NotReady` nodes stay targets, and the balancer's health check takes a node that does not answer out of rotation. A node stops being a target when it has the `node.kubernetes.io/exclude-from-external-load-balancers` label, is being deleted, or carries the `ToBeDeletedByClusterAutoscaler` taint ([N-C1](dev/contract.md#n-c1), [N-C2](dev/contract.md#n-c2)).
3. A Service with `externalTrafficPolicy: Local` is health-checked over HTTP at `/healthz` on its `healthCheckNodePort`, so the balancer sends traffic to the nodes with a ready endpoint. `--local-health-check=nodeport` checks the `nodePort` over TCP instead; [ports and health checks](behaviour.md#ports-and-health-checks) has the exceptions, and [M-L1](dev/contract.md#m-l1) the exact rule.
4. A Service with the PROXY protocol gets `ipMode: Proxy` in its status, so traffic from inside the cluster goes through the balancer too. `robotlb/ip-mode: VIP` keeps `VIP` ([M-L1](dev/contract.md#m-l1)).
5. Health check settings outside what the Hetzner Cloud API takes are refused: interval 3 to 60 seconds, timeout 1 to 60 seconds, retries 1 to 5. An interval below the timeout is refused too. A variable outside these ranges, or a default interval below the default timeout, stops the controller from starting, and such an annotation is rejected like an [invalid annotation](annotations.md#invalid-annotations) ([N-P1](dev/contract.md#n-p1), [M-L1](dev/contract.md#m-l1)).
6. Besides `robotlb`, the controller serves the class `robotlb.aenix.io/hetzner` by default, and Services without a class while `--handle-unclassed` is on, which it is by default. `--lb-class` sets the other class. Changing `--lb-class` or `--service-proxy-name`, or turning `--handle-unclassed` off, later releases the Services the controller stops serving and deletes their balancers ([M-S1](dev/contract.md#m-s1), [M-S2](dev/contract.md#m-s2)).
7. When go-robotlb releases a Service that is not being deleted, it first removes the addresses of the Service's balancers from `status.loadBalancer.ingress`, whatever the Service's type and class ([M-S2](dev/contract.md#m-s2)), and leaves the entries of another controller there. A balancer deleted or unlabelled by hand is not found, so its address stays; see [lifecycle of a Service](behaviour.md#lifecycle-of-a-service) and [M-S2](dev/contract.md#m-s2).
8. A new balancer for a Service with a private network is not created in a network zone where the network has no subnet: the create is refused, see [placement](behaviour.md#placement). go-robotlb never refuses or moves a balancer that already exists, or that it adopts, for its zone ([N-L14](dev/contract.md#n-l14)).
9. A Service with `spec.loadBalancerSourceRanges`, or with a `service.beta.kubernetes.io/load-balancer-source-ranges` annotation that is not blank, is refused: Hetzner Cloud firewalls do not apply to load balancers, so the ranges could not be enforced. See [invalid annotations](annotations.md#invalid-annotations) and [N-L9](dev/contract.md#n-l9).
10. `ROBOTLB_DEFAULT_LB_LOCATION` is empty by default, where robotlb's default is `hel1`. A new balancer without `robotlb/lb-location` then goes to the location of its Primary IP, else to the network zone of its private network when all subnets of the network are in one zone, else to `hel1`; see [placement](behaviour.md#placement) and [M-P1](dev/contract.md#m-p1). Balancers that exist stay where they are ([M-L7](dev/contract.md#m-l7)). Set the variable to `hel1` to keep `hel1` for new balancers without the annotation.
11. `ROBOTLB_HCLOUD_TOKEN` must be at least 16 characters; a shorter one keeps go-robotlb from starting ([N-P1](dev/contract.md#n-p1)). A Hetzner Cloud API token has 64.

## Before switching

Stop the old controller before go-robotlb starts, so that two controllers do not work on one balancer at once. The commands below need `kubectl`, `jq`, and the `hcloud` CLI with a context for the Hetzner Cloud project.

The commands for items 1, 9 and 10 list the Services go-robotlb serves: those without a class, of class `robotlb`, or of class `robotlb.aenix.io/hetzner`, which a custom `--lb-class` replaces. They and the command for item 6 also list Services with the `service.kubernetes.io/service-proxy-name` label, which go-robotlb does not serve by default; see [Services that lose their balancer](#services-that-lose-their-balancer).

Served Services with `robotlb/node-selector`, with their traffic policy and selector, for item 1:

```bash
kubectl get services --all-namespaces --output json \
  | jq --raw-output '.items[]
      | select(.spec.type == "LoadBalancer" and (.spec.loadBalancerClass // "" | IN("", "robotlb", "robotlb.aenix.io/hetzner")))
      | select(.metadata.annotations["robotlb/node-selector"] != null)
      | "\(.metadata.namespace)/\(.metadata.name)\t\(.spec.externalTrafficPolicy)\t\(.metadata.annotations["robotlb/node-selector"])"'
```

Served Services with source ranges, for item 9:

```bash
kubectl get services --all-namespaces --output json \
  | jq --raw-output '.items[]
      | select(.spec.type == "LoadBalancer" and (.spec.loadBalancerClass // "" | IN("", "robotlb", "robotlb.aenix.io/hetzner")))
      | select((.spec.loadBalancerSourceRanges // []) != [] or (.metadata.annotations["service.beta.kubernetes.io/load-balancer-source-ranges"] // "" | test("\\S")))
      | "\(.metadata.namespace)/\(.metadata.name)"'
```

A Service among these that is not paused gets an event, and a balancer it already has is kept but not updated and does not enforce the ranges ([N-L9](dev/contract.md#n-l9)).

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

For each balancer listed, check whether it belongs to a Service and whether go-robotlb will adopt it, by the rules in [adoption](behaviour.md#adoption), which also say what happens to a balancer it does not adopt. Adoption is only for Services go-robotlb serves; for the others see [Services that lose their balancer](#services-that-lose-their-balancer). To keep a served Service's balancer that adoption does not take, label it by hand with the Service's UID before go-robotlb starts:

```bash
uid="$(kubectl get service <name> --namespace <namespace> --output jsonpath='{.metadata.uid}')"
hcloud load-balancer add-label <balancer> "robotlb/service-uid=${uid}"
```

If the balancer belongs to something else, set `robotlb/balancer` on the Service to give it a balancer of another name.

A `helm upgrade` of the robotlb release to go-robotlb's chart can fail on the Deployment's `strategy`; [replicas and leader election](../charts/robotlb/README.md#replicas-and-leader-election) in the chart's README says when, how to check for it, and how to get past it.

Contract items: [M-S1](dev/contract.md#m-s1), [M-C1](dev/contract.md#m-c1), [N-L9](dev/contract.md#n-l9), [M-L7](dev/contract.md#m-l7), [M-P1](dev/contract.md#m-p1), [M-O1](dev/contract.md#m-o1), [M-O2](dev/contract.md#m-o2), [N-O2](dev/contract.md#n-o2), [N-O3](dev/contract.md#n-o3).
