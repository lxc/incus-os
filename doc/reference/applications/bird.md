# BIRD

The BIRD (`bird`) application runs the [BIRD Internet Routing Daemon](https://bird.network.cz/) on the host.
BIRD is installed from the [CZ.NIC Labs package repository](https://pkg.labs.nic.cz/doc/?project=bird) (tagged releases only).
It allows an IncusOS system to take part in a routed network, for example running BGP to top-of-rack switches,
announcing routes for instances using `routed` NICs and importing routes from the network.

## Configuration

BIRD is configured through a raw `bird.conf`, set through the application's `config` field.
The current configuration is shown with `show` and changed with `edit`:

    incus admin os application show bird
    incus admin os application edit bird

```yaml
config:
  config: |
    router id 192.0.2.1;
    protocol device {}
    ...
```

The configuration is validated with `bird -p` before being applied. A valid configuration is then written to
`/var/lib/bird/bird.conf` and loaded with `birdc configure`, so existing sessions aren't reset unless the configuration requires it.
Setting an empty configuration stops the daemon.

An initial configuration can be provided at install time with a [`bird` seed](../seed.md),
or in the application configuration of the image customizer. It's applied when the application first starts,
so BGP sessions come up right after installation, without any API call. If it doesn't pass `bird -p`,
the error is logged, the daemon isn't started and the seed is retried on the next boot until a
configuration is set through the API.

## Networking

* Routes are installed with the `bird` routing protocol. The application ships a `systemd-networkd` configuration
  setting `ManageForeignRoutes=no` so that network reconfiguration doesn't remove them.
* When the application is installed, TCP port 179 (BGP) and UDP ports 3784, 3785 and 4784 (single hop and multihop
  BFD) are allowed on interfaces that have firewall rules configured.
* The host side of a `routed` NIC has no address. Routes whose next hop is such an instance should be exported to the
  kernel with `onlink = true`, otherwise BIRD doesn't recognize them when scanning the kernel table and keeps re-adding them.

## BGP EVPN

BIRD can run BGP EVPN for the VXLANs of the [network configuration](../system/network.md#vxlans): it learns the MAC
addresses on the bridge of the VTEP, advertises them to the other hosts and installs theirs in the forwarding table of the
VXLAN device. IncusOS generates the BIRD configuration for this from the network configuration and the application's
`evpn` settings, and puts it around the raw configuration:

```yaml
config:
  config: |
    router id 10.255.0.11;
    protocol device {}
    # The routing towards the other VTEPs: fabric, kernel, filters, ...
  evpn:
    asn: 4200000101
    route_target_asn: 65000
    peers:
      - {name: hv2, address: 10.255.0.12, asn: 4200000102}
    route_targets:
      - {vxlan: red, route_target: "65001:200"}
    receive_limit: 20000
```

The `evpn` settings consist of:

* `asn`: The local AS number of the EVPN sessions.

* `route_target_asn`: Optionally, the AS number of the automatic route targets `<asn>:<vni>` (defaults to `asn`). It
  must be the same on all hosts, so set it when the hosts have their own AS numbers.

* `peers`: Optionally, the EVPN peers (other hosts, route reflectors or switches) to reach over multihop sessions
  of their own, each with a `name`, an `address` and an `asn`. Leave it out when EVPN runs on sessions of the raw
  configuration, see below.

* `route_targets`: Optionally, route targets other than the automatic one, each with the `vxlan` and its `route_target`
  (`<asn>:<number>`), for example to match the route target a switch uses for that VNI.

* `bfd`: Optionally, use BFD on the EVPN sessions. The raw configuration needs a `bfd` protocol with a `multihop`
  block.

* `receive_limit`: Optionally, the maximum number of EVPN routes accepted from a peer.

From the network configuration, the `vtep` address is the source of the EVPN sessions and the address of the local
VXLAN tunnel endpoint, which must be IPv4. Each VXLAN gets its own EVPN instance on the bridge of the VTEP, with the route
distinguisher `<vtep>:<vni>`, so its VNI can be at most 65535, and the `vlan` of the VXLAN mapped to its VNI. Routes are
only accepted when their tunnel endpoint is within the `firewall_sources` of the VXLANs.

The raw configuration is responsible for reaching the other VTEPs: EVPN next hops are resolved in the main routing
table, for example through BGP routes from the fabric. Without a raw configuration,
IncusOS uses a minimal one with a router ID, the `device` protocol and the `direct` protocol, which is enough when the
VTEPs share a network. The generated names start with `incusos_`, so the raw configuration shouldn't use that prefix.

### EVPN on the fabric sessions

EVPN can also share a BGP session with IPv4 and IPv6, as is common with leaf switches. IncusOS puts a template,
`incusos_evpn_channel`, before the raw configuration. It holds the EVPN channel: the import filter, the receive limit,
the vtep address as next hop and recursive next hop resolution. A template or protocol of the raw configuration
inherits it with `from` and adds its own channels:

```yaml
config:
  config: |
    router id 10.255.0.11;
    protocol device {}
    template bgp fabric from incusos_evpn_channel {
      local as 4200000101;
      ipv4 { import all; export none; };
      ipv6 { import all; export none; };
    }
    protocol bgp leaf1 from fabric { neighbor 10.0.1.1 as 65001; }
  evpn:
    asn: 4200000101
    route_target_asn: 65000
```

The EVPN next hop is the vtep address, also when the session uses another address, so the leaf has to pass EVPN
routes on with their next hop unchanged. A BIRD template inherits from one template only: when the raw
configuration's templates already inherit from each other, the first of them inherits from `incusos_evpn_channel`.
The multihop sessions of the `peers` use the same template.

When the network configuration changes, IncusOS regenerates the EVPN part and reloads BIRD. A network configuration
that doesn't fit the `evpn` settings, for example one that removes a VXLAN with a route target set, is rejected.

## Running `birdc` commands

Read-only `birdc` commands can be run through the application's debug endpoint, which returns the command's output:

    incus query -X POST /os/1.0/applications/bird/:debug --data '{"action":"birdc","config":{"command":"show protocols"}}' | jq -r .

`birdc` runs in restricted mode, so only `show` commands are allowed. For example:

| Command                                     | Shows                                       |
| ------------------------------------------- | ------------------------------------------- |
| `show protocols`                            | Sessions and their state                    |
| `show protocols all <name>`                 | Details of one session                      |
| `show bfd sessions`                         | BFD sessions                                |
| `show route table master6`                  | Routes in a table                           |
| `show route for <prefix> all`               | All paths and attributes for a prefix       |
| `show route export <protocol>`              | Routes sent to a peer                       |

Use the application configuration API to change the configuration, which triggers `birdc configure`.

## Metrics

The state of the BIRD protocols is included in the IncusOS [metrics](../metrics.md):

| Metric                             | Labels                                | Description                                          |
| ---------------------------------- | ------------------------------------- | ---------------------------------------------------- |
| `incusos_bird_protocol_up`         | `name`, `proto`                       | 1 if the protocol is up.                             |
| `incusos_bird_bgp_established`     | `name`                                | 1 if the BGP session is established.                 |
| `incusos_bird_channel_up`          | `name`, `proto`, `channel`            | 1 if the channel is up (not reported for pipes).     |
| `incusos_bird_channel_routes`      | `name`, `proto`, `channel`, `type`    | Imported, exported and preferred route counts.       |

Passive BGP templates that only accept dynamic sessions (`neighbor range`) stay in the `start` state,
so exclude them when alerting on `incusos_bird_protocol_up`.
