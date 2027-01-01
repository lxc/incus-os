# Accelerating OVN networking with SR-IOV

Network cards with an embedded switch can forward the traffic of OVN networks in hardware, including the tunnels between servers. Instances then get a virtual function of the card rather than a virtual network interface, with the server only handling the first packet of each connection.

This tutorial assumes an existing [OVN cluster](network-create-ovn-cluster.md) and, on each server, a network card supporting the `switchdev` mode with one port dedicated to the OVN tunnels. In the examples, that port has a PCI address of `0000:01:00.0` and a MAC address of `b8:ce:f6:09:fa:30`.

The changes need to be applied on each server. Instances using the port should be stopped first.

## Enable the virtual functions

Create the virtual functions and switch the card to `switchdev` mode by running `incus admin os system kernel edit` and adding an `sriov` entry:

```
config:
  pci:
    sriov:
    - pci_address: "0000:01:00.0"
      vf_count: 8
      switchdev: true
```

## Configure the tunnel interface

The OVN tunnels must go through the same port as the virtual functions, otherwise the card can only accelerate the traffic between instances of a same server.

Add the port to the network configuration by running `incus admin os system network edit`, giving it an address on a subnet shared by all servers:

```
config:
  interfaces:
  - addresses:
    - 10.0.100.11/24
    bridge:
      disable_multicast_snooping: true
    hwaddr: b8:ce:f6:09:fa:30
    mtu: 9000
    name: tunnel
    required_for_online: "no"
```

Multicast snooping must be disabled as the card otherwise filters out the multicast traffic needed for IPv6 neighbor discovery.

The MTU must be large enough to fit the MTU of the OVN networks on top of the tunnel overhead, which is up to 78 bytes when the tunnels use IPv6. The switch ports must be configured accordingly.

## Configure OVN

Run `incus admin os service edit ovn` to use the new address for the tunnels and to enable hardware offloading:

```
config:
  enabled: true
  hardware_offload: true
  tunnel_address: 10.0.100.11
```

## Use the acceleration

Once all servers are configured, instances can be connected to an OVN network with hardware acceleration:

```
incus create images:debian/13 debian --network my-ovn-network
incus config device set debian eth0 acceleration=sriov
incus start debian
```
