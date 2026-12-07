# Network

IncusOS supports complex network configurations consisting of interfaces, bonds, VLANs and WireGuard. By default, IncusOS will configure each discovered interface to automatically acquire IPv4/IPv6 addresses, DNS, and NTP information from the local network. More complex network setups can be configured via an [install seed](../seed.md), or post-install via the network API.

Before applying any new/updated network configuration, basic validation checks are performed. If this check fails, or the network fails to come up properly as reported by `systemd-networkd`, the changes will be reverted to minimize the chance of accidentally knocking the IncusOS system offline.

Optionally, if the `confirmation_timeout` field is defined when applying a configuration update, IncusOS will automatically roll back the network configuration to the prior state if a followup confirmation command isn't received before the timeout expires. This can be a useful way to test tricky or unknown network configurations that might otherwise break IncusOS' networking configuration.

Be aware that changing network configuration may result in a brief period of time when the system is unreachable over the network.

Most changes to an interface or bond cause its network devices to be recreated, briefly disconnecting any instance attached to its bridge. Changes limited to `vlan_tags`, `roles` or `firewall_rules` are applied to the existing devices instead.

```{note}
IncusOS automatically configures each interface and bond as a network bridge. This allows for easy out-of-the-box configuration of bridged NICs for containers and virtual machines.
```

## Roles

Each interface, bond, VLAN or WireGuard can be assigned one or more _roles_, which are used by IncusOS to control how the network device is used:

* `cluster`: The device is used for internal cluster communication
* `instances`: The device should be made available for use by Incus containers or virtual machines
* `management`: The device is used for management
* `storage`: The device is used for network-attached storage connectivity
* `underlay`: The device carries VXLAN traffic (see [VXLANs](#vxlans))

IncusOS will automatically assign the `cluster` and `management` roles to all interfaces if no roles have been manually configured.
If only the `management` role has been assigned, then the `cluster` role will automatically be assigned to the same interfaces.

## Configuration options

Interfaces, bonds, VLANs and WireGuard have a significant number of fields, which are largely self-descriptive and can be viewed in the [API definition](https://github.com/lxc/incus-os/blob/main/incus-osd/api/system_network.go).

### Specifying hardware addresses (MACs)

One special feature of note is the handling of hardware addresses (MACs). Both interfaces and bonds associate their configuration with the hardware address, which can be specified in two ways:

* Raw MAC: Specify the hardware address directly, such as `10:66:6a:e5:6a:1c`.

* Interface name: If an interface name is provided, such as `enp5s0`, at startup IncusOS will attempt to get its MAC address and substitute that value in the configuration. This is useful when installing IncusOS across multiple physically identical servers with only a single [install seed](../seed.md).

### Top-level configuration options

The following top-level network configuration options can be set:

* `confirmation_timeout`: If defined, will trigger an automatic roll back of the network configuration unless a followup confirmation command is received before the timeout expires.

* `default_confirmation_timeout`: Default value for `confirmation_timeout`. This will be used if no `confirmation_timeout` provided.

* `ignore_service_checks`: If true, don't wait for DNS and NTP to be configured and available; most systems shouldn't need to set this.

* `routing`: If true, the system routes traffic for its instances, for example when it announces routed instance addresses with BGP. See [Routing](#routing).

* `interfaces`: Zero or more interfaces that should be configured for the system.

* `bonds`: Zero or more bonds that should be configured for the system.

* `vlans`: Zero or more VLANs that should be configured for the system.

* `wireguard`: Zero or more WireGuard interfaces that should be configured for the system.

* `loopbacks`: Zero or more loopback interfaces, each with a name, `/32` and `/128` addresses, optional DNS settings and optionally a VRF.

* `vrfs`: Zero or more VRFs (virtual routing and forwarding) that should be configured for the system.

* `vtep`: Optionally, the local VXLAN tunnel endpoint and its bridge, needed for `vxlans`.

* `vxlans`: Zero or more VXLANs (VLANs of the `vtep` bridge mapped to VNIs) whose forwarding is controlled by a routing
  daemon, for example BGP EVPN.

* `dns`: Optionally, configure custom DNS information for the system.

* `proxy`: Optionally, configure a proxy for the system.

* `time`: Optionally, configure custom NTP server(s) and timezone for the system.

### Bridge options

Interfaces and bonds accept a `bridge` option to tune the bridge that IncusOS automatically creates on top of them:

* `disable_multicast_snooping`: If `true`, disable multicast snooping on the bridge.

* `stp`: If `true`, enable the Spanning Tree Protocol on the bridge.

### Ethernet options

Interfaces and bonds accept an `ethernet` option to configure offloading and other Ethernet-level features of the underlying physical devices, which for a bond are all of its members:

* `disable_energy_efficient`: If `true`, disable Energy Efficient Ethernet.

* `disable_gro`: If `true`, disable generic receive offload.

* `disable_gso`: If `true`, disable generic segmentation offload.

* `disable_ipv4_tso`: If `true`, disable TCP segmentation offload for IPv4.

* `disable_ipv6_tso`: If `true`, disable TCP segmentation offload for IPv6.

* `rx_buffer_size`, `rx_jumbo_buffer_size`, `rx_mini_buffer_size` and `tx_buffer_size`: The number of entries in the matching ring buffer, either a positive number or `max` to use the largest size supported by the device.

* `rx_coalesce` and `tx_coalesce`: How long the device may delay its receive and transmit interrupts to batch packets, either a number of microseconds or `adaptive` to let the driver adjust it to the traffic. `0` raises an interrupt for every packet, which gives the lowest latency for storage traffic at the cost of more CPU time. When unset, the driver default is used. Not all devices support this.

* `wakeonlan`: If `true`, enable Wake-on-LAN on the device.

* `wakeonlan_modes`: A list of Wake-on-LAN modes to enable, defaults to `magic`. For the supported values, refer to systemd's [`WakeOnLan` link configuration option](https://www.freedesktop.org/software/systemd/man/latest/systemd.link.html#WakeOnLan=).

* `wakeonlan_password`: The password to use with the `secureon` Wake-on-LAN mode, in the same format as a hardware address.

### Bond options

On top of its `mode` and `members`, a bond accepts an `options` field to tune its behavior. All intervals and delays are in milliseconds:

* `transmit_hash_policy`: The policy used to select the member for outgoing traffic, one of `layer2`, `layer2+3`, `layer3+4`, `encap2+3`, `encap3+4` or `vlan+srcmac`. Defaults to `layer3+4` for `802.3ad` bonds.

* `lacp_rate`: The rate at which LACP control packets are requested from the peer, either `slow` or `fast`. Defaults to `fast` for `802.3ad` bonds.

* `mii_monitor_interval`: The interval at which the link state of the members is checked. Defaults to `100` unless ARP monitoring is configured.

* `up_delay` and `down_delay`: The delay before a member is enabled or disabled after a link state change. Only used with link state monitoring.

* `arp_interval`: The interval at which ARP requests are sent to check the members. Setting it replaces the link state monitoring with ARP monitoring.

* `arp_ip_targets`: A list of IP addresses to send the ARP requests to when ARP monitoring is used.

### VLAN tags

The bridge created on top of an interface or bond only lets through traffic without a VLAN tag and the VLANs defined on top of it. Additional VLAN IDs can be allowed by listing them in the `vlan_tags` option of the interface or bond, making them available to instances attached to the bridge.

### MTU

Interfaces, bonds, VLANs and WireGuard interfaces accept an `mtu` option of up to 16384. If not specified, it defaults to 1500, or 1280 for WireGuard. IncusOS lowers the value to what the hardware supports.

The physical devices and the bridge of an interface or bond run at the maximum MTU of the hardware, up to 9000. This lets instances on the bridge use jumbo frames. If the interface or bond has an `mtu` above 9000, that value replaces the 9000 limit. Use this for networks that carry encapsulated traffic, such as a VXLAN underlay, where the encapsulation adds 50 bytes or more to each frame.

A VLAN runs on top of its parent interface or bond, so its MTU cannot be higher than the `mtu` of the parent. For a VLAN with an `mtu` above 1500, also set at least that `mtu` on the parent.

### Strict hardware address filtering

Interfaces accept a `strict_hwaddr` option. If `true`, IncusOS only lets traffic using the interface's own hardware address go out through the physical device. This is useful on networks that don't tolerate additional hardware addresses on a port, but it prevents instances bridged to that interface from reaching the network.

### LLDP

Interfaces and bonds accept two LLDP options, applied to the physical interface or to each bond member:

* `lldp`: If `true`, IncusOS both listens for LLDP neighbors and announces itself on the link.

* `lldp_receive_only`: If `true`, IncusOS listens for LLDP neighbors but doesn't announce itself. This takes precedence over `lldp`.

When announcing itself, IncusOS sends its host name as the system name and the name of the interface or bond as the port description, so the switch shows which IncusOS interface a port connects to. Only enable announcements on trusted networks, as they identify the system to anything on the link.

The neighbors seen on each interface and bond member are listed under `lldp` in the network state (`incus admin os system network show`), with the neighbor's system name and description, chassis and port IDs, port description, capabilities and port VLAN ID. They are also shown on the console, which helps find out which switch port a server is cabled to.

### VRFs

A VRF is a separate routing table with its own set of interfaces. Each entry of `vrfs` consists of:

* `name`: The name of the VRF device.

* `table`: The routing table of the VRF. Tables 253, 254 and 255 are reserved, as are the tables used for WireGuard default routes (starting at 51820).

* `routes`: Zero or more routes in the table of the VRF that don't belong to a member (see [VRF routes](#vrf-routes)).

* `default_vrf_routes`: Zero or more destinations, such as `10.255.1.0/24`, that the default VRF routes into the VRF.

The name `default` is reserved for the default VRF.

Interfaces, bonds, VLANs, WireGuard interfaces and loopbacks are put into a VRF by setting their `vrf` option to the name of the VRF. Their addresses and routes then belong to the VRF and its table.
A VLAN doesn't have to be in the same VRF as its parent.

A loopback in a VRF gives the VRF stable addresses, for example to announce them with BGP in the VRF.
Each VRF has its own address space, so a loopback in a VRF can use the same addresses as a loopback in a different VRF.

A WireGuard interface in a VRF connects the VRF to the peers through the tunnel. Only the tunnel side is in the VRF.
The encrypted traffic to the peers, with the endpoints and the listen port, stays in the default VRF.

Traffic received in a VRF can't reach the default VRF. Each VRF table gets an unreachable default route with the highest metric, so a lookup in a VRF never continues with the main table.
While VRFs exist, IncusOS also looks up the local table right after the VRF tables (priority 1001 instead of 0), so the addresses of the default VRF aren't local to traffic in a VRF.

Interfaces with the `management`, `cluster` or `underlay` role can't be in a VRF, as the services of IncusOS itself and the VXLAN devices only run in the default VRF.
Interfaces in a VRF also aren't picked when IncusOS automatically assigns the `management` role.

Incus routed NICs can be put into a VRF with their `vrf` option. Unless `ipv4.host_tables` and `ipv6.host_tables` are set to the table of the VRF, Incus also adds the host routes of the NIC to the main table.
When a VRF is removed or its table changed, IncusOS recreates the VRF device and Incus NICs have to be restarted to join it again.

#### VRF routes

Each entry of `routes` consists of:

* `to`: The destination of the route, a network address with its prefix length, such as `10.20.0.0/16`.

* `type`: `blackhole`, `unreachable` or `prohibit`. The VRF drops the traffic to the destination. A `blackhole` route drops it silently, the other types send an ICMP error. Use such a route, for example, to give BGP an aggregate to announce from the VRF.

* `vrf`: The VRF in which the lookup of the destination continues, or `default` for the default VRF. This leaks the destination from that VRF into this VRF.

A route has either a `type` or a `vrf`.

A route leak only works in one direction. For the return traffic, add a route with the source addresses to the other VRF. For the default VRF, add the source addresses to `default_vrf_routes`.

In the table of the VRF, a route to the default VRF is a `throw` route. The lookup then continues as in the default VRF, with the main table. A more specific route of the VRF still has priority.
A route to another VRF goes through the device of the other VRF. The kernel then looks up the destination again in the table of the other VRF.

The firewall of IncusOS drops traffic routed from one IncusOS interface to another, also between VRFs. A route leak is thus for the traffic of IncusOS itself in a VRF, such as BGP, and for Incus instances, such as routed NICs in a VRF.

#### VRFs and OVN

OVN doesn't use the VRFs of IncusOS. It does its own routing in Open vSwitch. Keep these limits in mind:

* The bridge of an OVN uplink network works at layer 2. If its interface is in a VRF, only the addresses of IncusOS itself on that interface are in the VRF. OVN routers and instances on the bridge aren't affected.

* Keep the OVN tunnel address (`tunnel_address` of the OVN service) and the network that carries the tunnels in the default VRF. Open vSwitch selects the outgoing interface of the tunnels from the main routing table.

* The BGP server of Incus (`core.bgp_address`) runs in the default VRF. The BGP peers of an OVN uplink network must be reachable in the default VRF.

* OVN can also create VRFs itself for its dynamic routing. These VRFs aren't part of the IncusOS configuration. Don't use their routing tables for IncusOS VRFs.

### VXLANs

A VXLAN connects Incus instances on different hosts in the same layer 2 network over a routed network. IncusOS only
creates the devices. Which remote hosts and MAC addresses belong to a VXLAN network identifier (VNI) is left to a routing
daemon, such as BGP EVPN in the `bird` application.

Like on a Linux based switch, a single VXLAN device on one VLAN-aware bridge carries all VXLANs: each VXLAN is a VLAN of
that bridge, mapped to its VNI. `vtep` holds that local VXLAN tunnel endpoint (VTEP) and its bridge, so a VXLAN only
needs a name, a VNI and a VLAN:

```yaml
vtep:
  bridge: evpn
  local: 10.255.0.11
  mtu: 1450
  firewall_sources:
    - 10.255.0.0/24
vxlans:
  - name: blue
    vni: 10100
    vlan: 100
  - name: red
    vni: 10200
    vlan: 200
```

`vtep` consists of:

* `bridge`: The name of the VLAN-aware bridge that instances attach to.

* `local`: The local VTEP address. It must be a static address of the host outside of a VRF, usually the address of a
  loopback in the default VRF that the routing daemon announces.

* `port`: Optionally, the UDP port (defaults to 4789, the port switches use).

* `mtu`: Optionally, the MTU of the bridge and its VXLAN device. It must leave room for the 50 bytes of VXLAN
  encapsulation (70 bytes over IPv6) within the MTU of the routed network.

* `firewall_sources`: Optionally, addresses or subnets allowed to send VXLAN traffic, usually the VTEP addresses of the
  other hosts or the subnet they come from. They apply to interfaces with firewall rules, and to all interfaces when the
  host has underlay interfaces.

Each entry of `vxlans` consists of:

* `name`: The name of the VXLAN, which the routing daemon uses, for example in its protocol names.

* `vni`: The VXLAN network identifier, used once.

* `vlan`: The VLAN of the VXLAN on the bridge, between 1 and 4094 and used once.

* `firewall_sources`: Optionally, the sources allowed to send VXLAN traffic with this VNI, instead of the ones of
  `vtep`.

The bridge has VLAN filtering and no default VLAN, so only the VLANs of the VXLANs pass. Its VXLAN device `_x<bridge>`
has no fixed VNI and maps the VLANs to VNIs, with bridge learning on. The routing daemon sets these mappings: with BIRD,
the bridge gets a `bridge` protocol with VLAN filtering and each VXLAN an `evpn` protocol with a `vlan 0 { vid <vlan>;
vni <vni>; }` block, which is VLAN-based service (Ethernet tag 0), as switches use by default:

    protocol bridge { eth { table etab; }; bridge device "evpn"; vlan filtering yes; }
    protocol evpn blue {
      eth { table etab; }; evpn { table evpntab; };
      rd 10.255.0.11:10100; route target (rt, 65000, 10100);
      encapsulation vxlan { tunnel device "_xevpn"; router address 10.255.0.11; };
      vlan 0 { vid 100; vni 10100; };
    }

Incus instances are attached to the bridge with the VLAN of their VXLAN, for example
`incus config device add c1 eth1 nic nictype=bridged parent=evpn vlan=100`. The VLAN only exists on the host, the
network carries the VNI, so a VXLAN must have the same `vlan` on every host that instances move between. Otherwise an
instance lands in another VXLAN after a move, or in none.

A layer 3 VNI (a VXLAN in a VRF) isn't supported yet, as no EVPN protocol would map its VLAN.

When the address or port of `vtep` changes, IncusOS recreates the VXLAN device. The bridge is kept, so instances stay
attached.

#### Underlay

VXLAN has no authentication: a VXLAN device accepts any packet sent to its address and port. Giving one or more
interfaces the `underlay` role keeps VXLAN traffic on the network those interfaces are on. IncusOS then drops VXLAN
traffic that:

* arrives on any other interface, including Incus networks, so instances can't send VXLAN traffic to the host;
* comes from outside the `firewall_sources` of its VNI, when set;
* carries a VNI that no VXLAN uses;
* is fragmented over IPv6. The underlay must have room for the VXLAN encapsulation.

These rules apply before the interface firewall rules and don't depend on them. The `local` address of `vtep` must
then be on an underlay interface or a loopback in the default VRF. The rules have counters, which
`nft list chain inet incus-osd vxlan-underlay` shows.

### `required_for_online` values

Network interfaces, bonds, VLANs, and WireGuard interfaces can optionally be configured with the `required_for_online` option that IncusOS will use to determine when that network device is online. Valid values include `ipv4`, `ipv6`, `both`, `any`, and `no`. If not specified, defaults to `any`. For further details, refer to systemd's [`RequiredFamilyForOnline` networkctl configuration option](https://www.freedesktop.org/software/systemd/man/latest/systemd.network.html#RequiredFamilyForOnline=).

### Firewall

IncusOS supports a basic ingress firewall on its interfaces.
This is done by setting the `firewall_rules` option to a list of rules, each of which consists of:

* `action`: What to do with matching traffic, one of `accept`, `drop` or `reject`.

* `source`: Optional; the source IP address or subnet to match.

* `protocol`: Optional; the protocol to match, either `tcp` or `udp`. Must be set together with `port`.

* `port`: Optional; the destination port to match. Must be set together with `protocol`.

On top of the user provided rules, IncusOS will always allow a subset of basic rules (`icmp`, `icmpv6` and established connections),
as well as VXLAN traffic from the `firewall_sources` of each VXLAN.

### Routing

IncusOS never routes traffic between its own interfaces (interfaces, bonds, VLANs and WireGuard).
Routing to and from other interfaces remains possible, allowing IncusOS to act as a gateway for Incus managed networks as well as run VPN services like Tailscale or NetBird as an exit node or subnet router.

Incus turns on forwarding itself for the networks it manages, but not for `routed` NICs without a `parent`, whose traffic the system routes between its uplink interfaces and the instances.
For such a host, set `routing` to true. This turns on IPv4 and IPv6 forwarding, loose reverse path filtering, as ECMP over several uplink interfaces is asymmetric, and layer 4 (5-tuple) ECMP hashing.
Setting `routing` back to false takes effect after a reboot.

### Examples

#### Addressing

Configure two network interfaces, one with IPv4 and the other with IPv6:

```yaml
config:
  interfaces:
  - name: "ip4iface"
    hwaddr: "enp5s0"
    addresses:
    - "dhcp4"

  - name: "ip6iface"
    hwaddr: "enp6s0"
    addresses:
    - "slaac"
```

Configure a network interface with two static IP addresses. When specifying a static IP address, it must include a CIDR mask.

```yaml
config:
  interfaces:
  - name: "enp5s0"
    hwaddr: "enp5s0"

    addresses:
    - "10.234.136.100/24"
    - "fd42:3cfb:8972:3990::100/64"

    routes:
    - to: "0.0.0.0/0"
      via: "10.234.136.1"
    - to: "::/0"
      via: "fd42:3cfb:8972:3990::1"

  dns:
    nameservers:
    - "10.234.136.1"
```

When the gateway is outside the configured address prefix, set `onlink` to `true` to mark the gateway as directly reachable through the interface:

```yaml
config:
  interfaces:
  - name: "enp5s0"
    hwaddr: "enp5s0"
    addresses:
    - "203.0.113.10/32"
    routes:
    - to: "0.0.0.0/0"
      via: "198.51.100.1"
      onlink: true
```

This generates a `GatewayOnLink=yes` route for `systemd-networkd`.

#### Link-local addresses

Use `link-local4` and `link-local6` in `addresses` to configure only a link-local address on an interface, bond or VLAN.
`link-local6` gives an IPv6 link-local address (`fe80::/64`).
`link-local4` gives an IPv4 link-local address (`169.254.0.0/16`).
For example, unnumbered BGP sessions to the top of rack switches need no other address on the interfaces to the switches:

```yaml
config:
  interfaces:
  - name: "mgmt"
    hwaddr: "enp5s0"
    addresses:
    - "dhcp4"
    - "slaac"

  - name: "uplink0"
    hwaddr: "enp6s0"
    addresses:
    - "link-local6"

  - name: "uplink1"
    hwaddr: "enp7s0"
    addresses:
    - "link-local6"
```

Every interface, bond or VLAN with addresses also gets an IPv6 link-local address.
Add `link-local4` to also get an IPv4 link-local address.
An interface, bond or VLAN with only link-local addresses isn't required for the system to be online.
Link-local addresses don't count as configured IP addresses: at least one other address must be configured.

#### Loopback addresses

Configure stable addresses that don't belong to any uplink, for example to announce them with BGP:

```yaml
config:
  loopbacks:
  - name: "loopback"
    addresses:
    - "10.255.0.11/32"
    - "2001:db8:b00b::11/128"
  - name: "anycast"
    addresses:
    - "192.0.2.53/32"
```

Each loopback is a dummy interface with the given name. Its addresses are local to the system on every interface, as with `lo`.
They aren't put on `lo` itself, as `systemd-resolved` doesn't send DNS queries while the only routable addresses are on `lo`.
Loopback names share the namespace of interfaces, bonds, VLANs and WireGuard interfaces, and `lo` can't be used.

A loopback can also hold DNS settings. Unlike the name servers and search domains in `dns`, which IncusOS sets on each interface, these apply to the whole system:

```yaml
config:
  loopbacks:
  - name: "loopback"
    addresses:
    - "2001:db8:b00b::11/128"
    dns:
      nameservers:
      - "2001:db8:53::1"
      - "192.0.2.53"
      search_domains:
      - "example.org"
```

Use this when the interfaces that reach the name servers have no routable address, for example interfaces that only have IPv6 link-local addresses for BGP.
`systemd-resolved` doesn't use the name servers of such an interface.
The name servers must be IP addresses. When `dns_over_tls` is true in `dns`, it also applies to them.

Set the `vrf` option of a loopback to put it into a VRF.

To route traffic for instances with `routed` NICs on such a host, also set `routing: true`.

#### VRF

Keep a fabric uplink in the default VRF, and put a VLAN on it, a second uplink and a loopback into the `cust` VRF:

```yaml
config:
  vrfs:
  - name: "cust"
    table: 100

  loopbacks:
  - name: "cust-lo"
    vrf: "cust"
    addresses:
    - "10.255.1.11/32"
    - "2001:db8:c0::11/128"

  interfaces:
  - name: "uplink0"
    hwaddr: "enp5s0"
    addresses:
    - "10.1.0.1/31"
  - name: "uplink1"
    hwaddr: "enp6s0"
    addresses:
    - "10.1.1.1/31"
    vrf: "cust"

  vlans:
  - name: "c0"
    parent: "uplink0"
    id: 100
    addresses:
    - "10.1.2.1/31"
    vrf: "cust"
```

#### Routes in a VRF

Drop the unused part of an aggregate in the `cust` VRF, and let `cust` reach a DNS server in the default VRF. The default VRF routes the replies to the loopback of `cust`:

```yaml
config:
  vrfs:
  - name: "cust"
    table: 100
    routes:
    - to: "10.20.0.0/16"
      type: "blackhole"
    - to: "192.0.2.53/32"
      vrf: "default"
    default_vrf_routes:
    - "10.255.1.11/32"
```

#### Automatic roll back of network configuration

When applying a complex network configuration update, it can be useful to automatically roll back the changes if something goes wrong. IncusOS supports this via the `confirmation_timeout` configuration field.

For example, the following configuration will automatically roll back to the current network configuration after five minutes, unless a followup confirmation command is received:

```yaml
config:
  confirmation_timeout: 5m
  interfaces:
  - addresses:
    - dhcp4
    hwaddr: 10:66:6a:f1:49:aa
    name: enp5s0
    required_for_online: "ipv4"
  time:
    timezone: UTC
```

After applying the network configuration, if IncusOS remains reachable on the network as expected, run `incus admin os system network confirm` before five minutes elapses to confirm and save the new configuration. If something went wrong and IncusOS is no longer available on the network, simply wait the five minutes and IncusOS will re-configure itself with the prior configuration that had been working.

If we want a default confirmation timeout value without having to provide `confirmation_timeout` every single time, we can use the following configuration:

```yaml
config:
  default_confirmation_timeout: 5m
  interfaces:
  - addresses:
    - dhcp4
    hwaddr: 10:66:6a:f1:49:aa
    name: enp5s0
    required_for_online: "ipv4"
  time:
    timezone: UTC
```

Note that the `default_confirmation_timeout` will be effective *next time* you make changes to the network configuration and if there is `default_confirmation_timeout` set for the running configuration, the running state value will be honored and the `default_confirmation_timeout` will be honored next time.

Leaving this value out removes the `default_confirmation_timeout`.

#### VLANs

Configure a VLAN with ID 123 on top of an active-backup bond composed of two interfaces with MTU of 9000 and LLDP enabled:

```yaml
config:
  bonds:
  - name: "management"
    mode: "active-backup"
    mtu: 9000
    lldp: true

    members:
    - "enp5s0"
    - "enp6s0"

    roles:
    - "management"
    - "instances"

  vlans:
  - name: "uplink"
    parent: "management"
    id: 123

    addresses:
    - "dhcp4"
    - "slaac"
```

#### Ethernet link settings

Force a 10G SFP module to a fixed speed,
and restrict the next port to only advertise certain speeds and duplex modes:

```yaml
config:
  interfaces:
  - name: eno0
    hwaddr: eno0
    required_for_online: no
    addresses:
    - dhcp4

    ethernet:
      speed: 10000

  - name: eno1
    hwaddr: eno1
    addresses:
    - dhcp4

    ethernet:
      advertise:
      - 2500baset-full
      - 1000baset-full
```

The `speed` is in Mbps and disables autonegotiation.
It implies full duplex, unless `half_duplex` is set.

The `advertise` list keeps autonegotiation enabled, but restricted to the given modes,
so it cannot be combined with `speed`.

The `advertise` modes use systemd link mode names,
check out the [`Advertise=` option](https://www.freedesktop.org/software/systemd/man/latest/systemd.link.html#Advertise=).
When set on a bond, these settings apply to all its members.

#### WireGuard

Configure a WireGuard interface with two peers (providing a `private_key` is optional and will be created if empty). Each peer also accepts an optional base64-encoded `preshared_key`:

```yaml
config:
  wireguard:
  - name: "wg0"
    port: 51820
    private_key: "AE1SCwtkp8ruDYlUa9x9wsoTzEOePl3P9sMdFFa9PmI="

    addresses:
    - "10.234.234.100/24"
    - "fd42:3cfb:8972:abcd::100/64"

    routes:
    - to: "10.234.110.0/24"
      via: "10.234.234.110"

    peers:
    - allowed_ips:
      - "10.234.234.110/24"
      - "fd42:3cfb:8972:abcd::110/64"
      - "10.234.110.0/24"
      endpoint: "10.102.89.110:51820"
      public_key: "rJhRcAtHUldTAA/J+TPQPQpr6G9C2Arf5FiTVwjOYCE="

    - allowed_ips:
      - "10.234.234.120/24"
      - "fd42:3cfb:8972:abcd::120/64"
      persistent_keepalive: 30
      public_key: "qPYSgwaJe0VZb4M8smTPpd2rfKHz0X0ypq54ZY4ATVQ="
```

WireGuard interfaces default to an MTU of 1280, the lowest value supported by IPv6, as it works regardless of the network the tunnel runs over. For better performance, set `mtu` to the highest value supported by the network path to the peers, which depends on its MTU and on whether the peers are reached over IPv4 or IPv6:

| Network MTU            | Peers over IPv4 | Peers over IPv6 |
| :---                   | :---            | :---            |
| 1500 (Ethernet)        | 1440            | 1420            |
| 1492 (PPPoE)           | 1432            | 1412            |

For other networks, subtract 60 from the network MTU when peers are reached over IPv4 and 80 when they are reached over IPv6. If some peers may be reached over either, use the IPv6 value.

A default route (`0.0.0.0/0` or `::/0`) can be set on a WireGuard interface to send all traffic through the tunnel. IncusOS then uses policy routing to keep the tunnel's own traffic to its peers on the regular routes, and more specific routes on other interfaces remain in use.
In a VRF, the default route goes to the table of the VRF and policy routing isn't necessary, as the tunnel's own traffic stays in the default VRF.

#### DNS, NTP, Timezone

```{note}
Changing the system's timezone will take effect immediately, but won't be reflected in the IncusOS terminal UI until after a system reboot because of a [known issue](https://github.com/golang/go/issues/28020) in the Go `time` package.
```

```{note}
Please use name servers that support DNS over TLS when `dns_over_tls` is true
```

Configure custom DNS, NTP, and timezone for IncusOS:

```yaml
config:
  dns:
    hostname: "server01"
    domain: "example.com"

    search_domains:
    - "example.com"
    - "example.org"

    nameservers:
    - "ns1.example.com"
    - "ns2.example.com"
    dns_over_tls: false

  time:
    ntp_servers:
    - "ntp.example.com"

    timezone: "America/New_York"
```

To manually flush the DNS cache at any time, run:

```
incus admin os system network flush-dns
```

#### Link state

The device backing an interface or a bond member can be set down or up at runtime without touching the network configuration:

```
incus admin os system network link-state <name> down
incus admin os system network link-state <name> up
```

The `<name>` is either an interface name, or the MAC address or device name of an interface or bond member.

This state isn't persistent: it gets reset on reboot and when the network configuration is applied again.

To be used with caution: setting down the management link used to reach the system's API will cut off remote access to it.

This is useful, for example, to troubleshoot SFP modules that are tricky to get working,
or to temporarily disable a link without having to change the network configuration.

#### Proxy

Configure a simple anonymous HTTP(S) proxy for IncusOS:

```yaml
config:
  proxy:
    servers:
      example-proxy:
        host: "proxy.example.com:8080"
        auth: "anonymous"
```

Configure an authenticated HTTP(S) proxy with an exception for `*.example.com` and a total blocking of `*.bad-domain.hacker` for IncusOS:

```yaml
config:
  proxy:
    servers:
      example-proxy:
        host: "proxy.example.com:8080"
        use_tls: true
        auth: "basic"
        username: "myuser"
        password: "mypassword"

    rules:
    - destination: "*.example.com|example.com"
      target: "direct"

    - destination: "*.bad-domain.hacker|bad-domain.hacker"
      target: "none"

    - destination: "*"
      target: "example-proxy"
```

Configure an authenticated HTTP(S) proxy that relies on Kerberos authentication for IncusOS:

```yaml
config:
  proxy:
    servers:
      example-proxy:
        host: "proxy.example.com:8080"
        use_tls: true
        auth: "kerberos"
        realm: "auth.example.com"
        username: "myuser"
        password: "mypassword"
```
