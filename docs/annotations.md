# Annotations

A Service tunes its balancer with `robotlb/*` annotations. An annotation always wins over the controller's [setting](configuration.md) for the same thing. Without the annotation the setting applies.

## Reference

| Annotation | Value | Without it |
| --- | --- | --- |
| `robotlb/balancer` | Name of the balancer, used as it is. Not empty. | The default name, see [balancer names](behaviour.md#balancer-names-and-ownership). |
| `robotlb/node-selector` | Kubernetes label selector, such as `pool=edge,zone in (a,b),!draining`. Filters the target nodes; an empty value selects every node. | No filter. |
| `robotlb/lb-check-interval` | Health check interval, whole seconds from 3 to 60. | `--default-lb-interval`, 15 |
| `robotlb/lb-timeout` | Health check timeout, whole seconds from 1 to 60. | `--default-lb-timeout`, 10 |
| `robotlb/lb-retries` | Health check retries, 1 to 5. | `--default-lb-retries`, 3 |
| `robotlb/lb-proxy-mode` | `true` or `false`: send the PROXY protocol header to the targets. | `--default-lb-proxy-mode-enabled`, false |
| `robotlb/lb-network` | Name of the private network to attach the balancer to. An empty value turns the default network off for this Service. | `--default-network` |
| `robotlb/lb-private-ip` | IPv4 address of the balancer in its network. Read only when the balancer has a network. | Hetzner Cloud picks an address. |
| `robotlb/lb-location` | Hetzner Cloud location, such as `fsn1`. Not empty. Used only when the balancer is created. | `--default-lb-location`; when that is empty too, see [placement](behaviour.md#placement). |
| `robotlb/balancer-type` | Hetzner Cloud balancer type, such as `lb21`. Not empty. | `--default-lb-type`, lb11 |
| `robotlb/lb-algorithm` | `round-robin` or `least-connections`. | `--default-lb-algorithm`, least-connections |
| `robotlb/ip-mode` | `VIP` or `Proxy`: the `ipMode` in the Service status. | `Proxy` with the PROXY protocol, else `--default-ip-mode` |
| `robotlb/lb-public-interface` | `true` or `false`. `false` gives a balancer without a public address, reachable only in its network. | `true` |
| `robotlb/paused` | `true` or `false`. `true` makes the controller leave the Service alone, see [pausing a Service](#pausing-a-service). | `false` |

Booleans in annotations are exactly `true` or `false`, and integers are decimal.

## What a change does

The controller applies a changed annotation to the existing balancer: the health check, PROXY protocol, network, private IP, type, algorithm, public interface, `ipMode` and target nodes follow it. Two annotations never change an existing balancer:

- `robotlb/balancer`: a balancer is never renamed. The controller keeps using the balancer labelled with the Service's UID under its old name.
- `robotlb/lb-location`: a balancer never moves. A Service created again gets a new balancer, with new addresses, in the new location.

Before changing to a type that holds fewer targets, the controller removes the IP targets the new type leaves out. Hetzner Cloud refuses the change when the balancer's server and label selector targets alone do not fit the new type.

## Networks and the private IP

With a network, from `robotlb/lb-network` or `--default-network`, the balancer is attached to that network and its targets are the nodes' private addresses. Without one, the targets are the nodes' public addresses. See [targets](behaviour.md#targets).

`robotlb/lb-private-ip` asks for one address in the network. It has to be an IPv4 address inside the network's range. Without a network the annotation is ignored and not checked.

`robotlb/lb-public-interface: "false"` needs a network. The Service status then carries the balancer's private address. Without a network the Service is rejected. A change of `robotlb/lb-private-ip`, or of `robotlb/lb-network` when Hetzner Cloud keeps the balancer in one network at a time, turns the public interface on while the balancer moves, since a balancer is never left without an interface; see [private-only balancers](behaviour.md#private-only-balancers).

## Pausing a Service

`robotlb/paused: "true"` makes the controller leave the Service alone. It makes no Hetzner Cloud request for it, writes no status, raises no event and adds no finalizer, whatever the other annotations say, even ones it would reject. Changes made to the balancer by hand stay while the pause lasts.

A pause stops reconciles only. A finalizer the Service already has stays, so deleting a paused Service, or making it stop being served, still deletes its balancer. When the pause ends, the next reconcile is a full one and brings the balancer's settings back to what the Service asks for.

## Invalid annotations

When an annotation does not parse or is out of range, the controller makes no Hetzner Cloud request for the Service. It raises a `SyncLoadBalancerFailed` Warning event whose note names every rejected annotation with its value, and retries after 5 seconds, then with a delay that doubles up to 5 minutes. The balancer and the Service status stay as they were until the annotations are fixed.

Some values can be checked only against Hetzner Cloud, and their event names the value that failed rather than the annotation. The network of `robotlb/lb-network`, and whether `robotlb/lb-private-ip` lies in it, are checked before any balancer is created or changed. When the Service joins a network, the location of a new balancer must exist and lie in a zone where the network has a subnet, see [placement](behaviour.md#placement); without a network, Hetzner Cloud checks the location when it creates the balancer. The type is checked by Hetzner Cloud during the reconcile.

A Service with `spec.loadBalancerSourceRanges`, or with a non-empty `service.beta.kubernetes.io/load-balancer-source-ranges` annotation, is rejected the same way, together with any invalid annotations: Hetzner Cloud firewalls do not apply to load balancers, so the ranges could not be enforced. Any ranges are refused, `0.0.0.0/0` included, and an empty annotation is ignored. A balancer the Service already has stays as it was, open to every address, until the ranges are removed.

A Service that is being deleted is still released when its annotations do not parse: the controller deletes its balancer and removes the finalizer.
