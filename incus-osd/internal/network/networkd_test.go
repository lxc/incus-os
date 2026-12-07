package network

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v4"

	"github.com/lxc/incus-os/incus-osd/api"
)

var networkdConfig1 = `
interfaces:
  - name: san1
    addresses:
      - 10.0.101.10/24
      - fd40:1234:1234:101::10/64
    required_for_online: both
    hwaddr: AA:BB:CC:DD:EE:01
    roles:
      - storage

  - name: san2
    addresses:
      - 10.0.102.10/24
      - fd40:1234:1234:102::10/64
    required_for_online: both
    hwaddr: AA:BB:CC:DD:EE:02
    vlan_tags:
      - 10
    roles:
      - storage

bonds:
  - name: management
    mode: 802.3ad
    mtu: 8750
    vlan_tags:
      - 100
    addresses:
      - 10.0.100.10/24
      - fd40:1234:1234:100::10/64
    routes:
      - to: 0.0.0.0/0
        via: 10.0.100.1
        onlink: true
      - to: ::/0
        via: fd40:1234:1234:100::1
        onlink: true
      - to: 192.0.2.0/24
        via: 10.0.100.2
    members:
      - AA:BB:CC:DD:EE:03
      - AA:BB:CC:DD:EE:04
    roles:
      - management
      - instances

vlans:
  - name: uplink
    parent: management
    id: 1234
    mtu: 1500
    addresses:
      - dhcp4
    required_for_online: ipv4
    routes:
      - to: 0.0.0.0/0
        via: dhcp4
    roles:
      - cluster

wireguard:
  - addresses:
    - 10.9.0.7/24
    - fd25:6c9a:6c19::7/64
    name: wg0
    peers:
    - allowed_ips:
      - 10.9.0.1/32
      - fd25:6c9a:6c19::1/128
      - 192.168.1.0/24
      endpoint: 10.102.89.87:51820
      public_key: rJhRcAtHUldTAA/J+TPQPQpr6G9C2Arf5FiTVwjOYCE=
    - allowed_ips:
      - 10.9.0.3/32
      - fd25:6c9a:6c19::3/128
      endpoint: 10.180.60.231:51820
      public_key: qPYSgwaJe0VZb4M8smTPpd2rfKHz0X0ypq54ZY4ATVQ=
    port: 51820
    private_key: AE1SCwtkp8ruDYlUa9x9wsoTzEOePl3P9sMdFFa9PmI=
    roles:
      - management
    routes:
      - to: 192.168.2.0/24
        via: 10.9.0.3
`

var networkdConfig2 = `
interfaces:
  - name: management
    mtu: 8500
    addresses:
      - dhcp4
      - slaac
    required_for_online: ipv6
    routes:
      - to: 0.0.0.0/0
        via: dhcp4
      - to: ::/0
        via: slaac
    hwaddr: AA:BB:CC:DD:EE:01
    roles:
      - management
      - instances

wireguard:
  - addresses:
    - 10.9.0.7/24
    - fd25:6c9a:6c19::7/64
    name: wg0
    mtu: 1420
    routes:
      - to: 0.0.0.0/0
        via: 10.9.0.1
`

var networkdConfig3 = `
dns:
  hostname: host
  domain: example.org
  search_domains:
    - example.org
  nameservers:
    - ns1.example.org
    - ns2.example.org
  dns_over_tls: true
time:
  ntp_servers:
    - pool.ntp.example.org
    - 10.10.10.10
proxy:
  servers:
    example:
      host: https://proxy.example.org
      auth: anonymous
interfaces:
  - name: enxffeeddccbbaa
    addresses:
      - dhcp4
    required_for_online: no
    hwaddr: FF:EE:DD:CC:BB:AA
`

var networkdConfig4 = `
bonds:
 - name: "uplink"
   mode: "802.3ad"
   hwaddr: "aa:bb:cc:dd:ee:e1"
   lldp: true
   mtu: 8250
   members:
    - "aa:bb:cc:dd:ee:e1"
    - "aa:bb:cc:dd:ee:e2"
   roles:
    - "instances"

vlans:
 - name: "management"
   id: 10
   parent: "uplink"
   mtu: 1500
   addresses:
    - "dhcp4"
    - "slaac"
   required_for_online: both
   roles:
    - "management"
`

var networkdConfig5 = `
interfaces:
  - name: no-hw-tso-gro-gso
    addresses:
      - 10.0.101.10/24
      - fd40:1234:1234:101::10/64
    required_for_online: both
    hwaddr: AA:BB:CC:DD:EE:01
    ethernet:
      disable_energy_efficient: true
      disable_ipv4_tso: true
      disable_ipv6_tso: true
      disable_gro: true
      disable_gso: true
      speed: 10000
      wakeonlan: true
      wakeonlan_modes:
      - magic
      - secureon
      wakeonlan_password: 11:22:33:44:55:66

bonds:
  - name: no-hw-tso
    mode: 802.3ad
    mtu: 8000
    vlan_tags:
      - 100
    addresses:
      - 10.0.100.10/24
      - fd40:1234:1234:100::10/64
    routes:
      - to: 0.0.0.0/0
        via: 10.0.100.1
      - to: ::/0
        via: fd40:1234:1234:100::1
    members:
      - AA:BB:CC:DD:EE:02
      - AA:BB:CC:DD:EE:03
    ethernet:
      advertise:
      - 2500baset-full
      - 1000baset-full
      - 100000baselr4-er4-full
      disable_energy_efficient: true
      disable_ipv4_tso: true
      disable_ipv6_tso: true
`

var networkdConfig6 = `
interfaces:
  - name: no-hw-tso-gro
    addresses:
      - 10.0.101.10/24
      - fd40:1234:1234:101::10/64
    required_for_online: both
    hwaddr: AA:BB:CC:DD:EE:01
    ethernet:
      disable_energy_efficient: true
      disable_ipv4_tso: true
      disable_ipv6_tso: true
      disable_gro: true
      wakeonlan: true
      wakeonlan_modes:
      - magic
      - secureon
      wakeonlan_password: 11:22:33:44:55:66
`

var badNetworkdConfig1 = `
interfaces:
  - name: myreallylongname
    addresses:
      - dhcp4
    hwaddr: eth0
`

var badNetworkdConfig2 = `
interfaces:
  - name: _reserved
    addresses:
      - dhcp4
    hwaddr: eth0
`

var badNetworkdConfig3 = `
interfaces:
  - name: iface
    addresses:
      - dhcp4
    hwaddr: eth0
  - name: iface
    addresses:
      - dhcp4
    hwaddr: eth0
`

var badNetworkdConfig4 = `
interfaces:
  - name: eth0
    addresses:
      - 192.168.0.100
    hwaddr: eth0
`

var badNetworkdConfig5 = `
wireguard:
  - name: wg0
    private_key: invalidkey
    addresses:
      - 192.168.0.100/24
`

var badNetworkdConfig6 = `
wireguard:
  - name: wg0
    port: 65536
    addresses:
      - 192.168.0.100/24
`

var badNetworkdConfig7 = `
interfaces:
  - name: nic1
    addresses:
    - dhcp4
    hwaddr: 10:66:6a:b0:5f:02
  - name: nic2
    addresses:
    - dhcp4
    hwaddr: 10:66:6a:b0:5f:02
`

var badNetworkdConfig8 = `
interfaces:
  - name: eth0
    addresses:
      - dhcp4
    hwaddr: eth0
    routes:
      - to: 0.0.0.0/0
        onlink: true
`

var badNetworkdConfig9 = `
interfaces:
  - name: eth0
    addresses:
      - dhcp4
    hwaddr: eth0
    routes:
      - to: 0.0.0.0/0
        via: dhcp4
        onlink: true
`

var badNetworkdConfig10 = `
interfaces:
  - name: eth0
    addresses:
      - dhcp4
    hwaddr: eth0
    routes:
      - to: 0.0.0.0/0
        via: dhcp6
        onlink: true
`

var badNetworkdConfig11 = `
interfaces:
  - name: eth0
    addresses:
      - dhcp4
    hwaddr: eth0
    routes:
      - to: 0.0.0.0/0
        via: slaac
        onlink: true
`

var badNetworkdConfig12 = `
default_confirmation_timeout: 34hsm
interfaces:
  - name: eth0
    addresses:
      - dhcp4
    hwaddr: eth0
`

var badNetworkdConfig13 = `
default_confirmation_timeout: -12m
interfaces:
  - name: eth0
    addresses:
      - dhcp4
    hwaddr: eth0
`

var badNetworkdConfig14 = `
interfaces:
  - name: eth0
    hwaddr: eth0
`

var badNetworkdConfig15 = `
interfaces:
  - name: eth0
    addresses:
      - dhcp4
    hwaddr: AA:BB:CC:DD:EE:01
    ethernet:
      advertise:
      - 2500baseT/Full
`

var badNetworkdConfig16 = `
interfaces:
  - name: eth0
    addresses:
      - dhcp4
    hwaddr: AA:BB:CC:DD:EE:01
    ethernet:
      speed: 1000
      advertise:
      - 1000baset-full
`

var badNetworkdConfig17 = `
interfaces:
  - name: eth0
    addresses:
      - dhcp4
    hwaddr: AA:BB:CC:DD:EE:01
    ethernet:
      speed: 1000
      half_duplex: true
`

func TestBadNetworkConfig(t *testing.T) {
	t.Parallel()

	{
		var cfg api.SystemNetworkConfig

		err := yaml.Load([]byte(badNetworkdConfig1), &cfg)
		require.NoError(t, err)

		err = ValidateNetworkConfiguration(context.TODO(), &cfg, false)
		require.EqualError(t, err, "interface 0 name 'myreallylongname' cannot be longer than 13 characters")
	}

	{
		var cfg api.SystemNetworkConfig

		err := yaml.Load([]byte(badNetworkdConfig2), &cfg)
		require.NoError(t, err)

		err = ValidateNetworkConfiguration(context.TODO(), &cfg, false)
		require.EqualError(t, err, "interface 0 name cannot begin with an underscore")
	}

	{
		var cfg api.SystemNetworkConfig

		err := yaml.Load([]byte(badNetworkdConfig3), &cfg)
		require.NoError(t, err)

		err = ValidateNetworkConfiguration(context.TODO(), &cfg, false)
		require.EqualError(t, err, "duplicate interface/bond/vlan/wireguard/loopback/vrf/vxlan name: iface")
	}

	{
		var cfg api.SystemNetworkConfig

		err := yaml.Load([]byte(badNetworkdConfig4), &cfg)
		require.NoError(t, err)

		err = ValidateNetworkConfiguration(context.TODO(), &cfg, false)
		require.EqualError(t, err, "interface 0 address 0 invalid IP address '192.168.0.100', must provide a CIDR mask")
	}

	{
		var cfg api.SystemNetworkConfig

		err := yaml.Load([]byte(badNetworkdConfig5), &cfg)
		require.NoError(t, err)

		err = ValidateNetworkConfiguration(context.TODO(), &cfg, false)
		require.EqualError(t, err, "wireguard 0 private key 'invalidkey' invalid")
	}

	{
		var cfg api.SystemNetworkConfig

		err := yaml.Load([]byte(badNetworkdConfig6), &cfg)
		require.NoError(t, err)

		err = ValidateNetworkConfiguration(context.TODO(), &cfg, false)
		require.EqualError(t, err, "wireguard 0 port '65536' out of range")
	}

	{
		var cfg api.SystemNetworkConfig

		err := yaml.Load([]byte(badNetworkdConfig7), &cfg)
		require.NoError(t, err)

		err = ValidateNetworkConfiguration(context.TODO(), &cfg, false)
		require.EqualError(t, err, "duplicate MAC address: 10:66:6a:b0:5f:02")
	}
	{
		var cfg api.SystemNetworkConfig

		err := yaml.Load([]byte(badNetworkdConfig8), &cfg)
		require.NoError(t, err)

		err = ValidateNetworkConfiguration(context.TODO(), &cfg, false)
		require.EqualError(t, err, "interface 0 route 0 'OnLink' requires 'Via'")
	}

	{
		var cfg api.SystemNetworkConfig

		err := yaml.Load([]byte(badNetworkdConfig9), &cfg)
		require.NoError(t, err)

		err = ValidateNetworkConfiguration(context.TODO(), &cfg, false)
		require.EqualError(t, err, "interface 0 route 0 'OnLink' cannot use dynamic gateway \"dhcp4\"")
	}
	{
		var cfg api.SystemNetworkConfig

		err := yaml.Load([]byte(badNetworkdConfig10), &cfg)
		require.NoError(t, err)

		err = ValidateNetworkConfiguration(context.TODO(), &cfg, false)
		require.EqualError(t, err, "interface 0 route 0 'OnLink' cannot use dynamic gateway \"dhcp6\"")
	}

	{
		var cfg api.SystemNetworkConfig

		err := yaml.Load([]byte(badNetworkdConfig11), &cfg)
		require.NoError(t, err)

		err = ValidateNetworkConfiguration(context.TODO(), &cfg, false)
		require.EqualError(t, err, "interface 0 route 0 'OnLink' cannot use dynamic gateway \"slaac\"")
	}

	{
		var cfg api.SystemNetworkConfig

		err := yaml.Load([]byte(badNetworkdConfig12), &cfg)
		require.NoError(t, err)

		err = ValidateNetworkConfiguration(context.TODO(), &cfg, false)
		require.EqualError(t, err, "invalid default confirmation timeout provided: time: unknown unit \"hsm\" in duration \"34hsm\"")
	}

	{
		var cfg api.SystemNetworkConfig

		err := yaml.Load([]byte(badNetworkdConfig13), &cfg)
		require.NoError(t, err)

		err = ValidateNetworkConfiguration(context.TODO(), &cfg, false)
		require.EqualError(t, err, "default confirmation timeout must be greater than zero")
	}

	{
		var cfg api.SystemNetworkConfig

		err := yaml.Load([]byte(badNetworkdConfig14), &cfg)
		require.NoError(t, err)

		err = ValidateNetworkConfiguration(context.TODO(), &cfg, false)
		require.EqualError(t, err, "zero IP addresses are configured")
	}

	{
		var cfg api.SystemNetworkConfig

		err := yaml.Load([]byte(badNetworkdConfig15), &cfg)
		require.NoError(t, err)

		err = ValidateNetworkConfiguration(context.TODO(), &cfg, false)
		require.EqualError(t, err, "interface 0 bad advertise mode \"2500baseT/Full\"")
	}

	{
		var cfg api.SystemNetworkConfig

		err := yaml.Load([]byte(badNetworkdConfig16), &cfg)
		require.NoError(t, err)

		err = ValidateNetworkConfiguration(context.TODO(), &cfg, false)
		require.EqualError(t, err, "interface 0 speed and advertise cannot be used together")
	}

	{
		var cfg api.SystemNetworkConfig

		err := yaml.Load([]byte(badNetworkdConfig17), &cfg)
		require.NoError(t, err)

		err = ValidateNetworkConfiguration(context.TODO(), &cfg, false)
		require.EqualError(t, err, "interface 0 half_duplex requires a speed of 10 or 100")
	}
}

func TestNetworkConfigMarshalling(t *testing.T) {
	t.Parallel()

	{
		var cfg, cfgAgain api.SystemNetworkConfig

		// Test unmarshalling of the first test config.
		err := yaml.Load([]byte(networkdConfig1), &cfg)
		require.NoError(t, err)

		err = ValidateNetworkConfiguration(context.TODO(), &cfg, true)
		require.NoError(t, err)

		// Verify values were parsed correctly.
		require.Len(t, cfg.Interfaces, 2)
		require.Equal(t, "san1", cfg.Interfaces[0].Name)
		require.Len(t, cfg.Interfaces[0].Addresses, 2)
		require.Equal(t, "fd40:1234:1234:101::10/64", cfg.Interfaces[0].Addresses[1])
		require.Len(t, cfg.Interfaces[1].Addresses, 2)
		require.Equal(t, "10.0.102.10/24", cfg.Interfaces[1].Addresses[0])
		require.Equal(t, "AA:BB:CC:DD:EE:02", cfg.Interfaces[1].Hwaddr)
		require.Len(t, cfg.Interfaces[1].Roles, 1)
		require.Equal(t, "storage", cfg.Interfaces[1].Roles[0])
		require.Len(t, cfg.Bonds, 1)
		require.Equal(t, "management", cfg.Bonds[0].Name)
		require.Equal(t, 8750, cfg.Bonds[0].MTU)
		require.Empty(t, cfg.Bonds[0].Hwaddr)
		require.Len(t, cfg.Bonds[0].Routes, 3)
		require.True(t, cfg.Bonds[0].Routes[0].OnLink)
		require.False(t, cfg.Bonds[0].Routes[2].OnLink)
		require.Len(t, cfg.Bonds[0].Members, 2)
		require.Equal(t, "AA:BB:CC:DD:EE:03", cfg.Bonds[0].Members[0])
		require.Len(t, cfg.VLANs, 1)
		require.Equal(t, "uplink", cfg.VLANs[0].Name)
		require.Equal(t, 1234, cfg.VLANs[0].ID)
		require.Len(t, cfg.VLANs[0].Addresses, 1)
		require.Equal(t, "dhcp4", cfg.VLANs[0].Addresses[0])
		require.Len(t, cfg.VLANs[0].Routes, 1)
		require.Equal(t, "0.0.0.0/0", cfg.VLANs[0].Routes[0].To)
		require.Equal(t, "dhcp4", cfg.VLANs[0].Routes[0].Via)
		require.Len(t, cfg.VLANs[0].Roles, 1)
		require.Equal(t, "cluster", cfg.VLANs[0].Roles[0])
		require.Len(t, cfg.Wireguard, 1)
		require.Equal(t, "wg0", cfg.Wireguard[0].Name)
		require.Len(t, cfg.Wireguard[0].Addresses, 2)
		require.Equal(t, "fd25:6c9a:6c19::7/64", cfg.Wireguard[0].Addresses[1])
		require.Equal(t, "AE1SCwtkp8ruDYlUa9x9wsoTzEOePl3P9sMdFFa9PmI=", cfg.Wireguard[0].PrivateKey)
		require.Equal(t, 51820, cfg.Wireguard[0].Port)
		require.Equal(t, "management", cfg.Wireguard[0].Roles[0])
		require.Len(t, cfg.Wireguard[0].Peers, 2)
		require.Len(t, cfg.Wireguard[0].Peers[0].AllowedIPs, 3)
		require.Equal(t, "fd25:6c9a:6c19::1/128", cfg.Wireguard[0].Peers[0].AllowedIPs[1])
		require.Len(t, cfg.Wireguard[0].Peers[1].AllowedIPs, 2)
		require.Equal(t, "10.180.60.231:51820", cfg.Wireguard[0].Peers[1].Endpoint)
		require.Equal(t, "qPYSgwaJe0VZb4M8smTPpd2rfKHz0X0ypq54ZY4ATVQ=", cfg.Wireguard[0].Peers[1].PublicKey)

		// Verify we can marshal and unmarshal the test config and don't loose any information.
		content, err := yaml.Dump(&cfg, yaml.WithV2Defaults())
		require.NoError(t, err)

		err = yaml.Load(content, &cfgAgain)
		require.NoError(t, err)
		require.Equal(t, cfg, cfgAgain)
	}

	{
		var cfg, cfgAgain api.SystemNetworkConfig

		// Test unmarshalling of the second test config.
		err := yaml.Load([]byte(networkdConfig2), &cfg)
		require.NoError(t, err)

		err = ValidateNetworkConfiguration(context.TODO(), &cfg, true)
		require.NoError(t, err)

		// Verify values were parsed correctly.
		require.Len(t, cfg.Interfaces, 1)
		require.Equal(t, "management", cfg.Interfaces[0].Name)
		require.Len(t, cfg.Interfaces[0].Addresses, 2)
		require.Equal(t, "slaac", cfg.Interfaces[0].Addresses[1])
		require.Equal(t, "AA:BB:CC:DD:EE:01", cfg.Interfaces[0].Hwaddr)
		require.Len(t, cfg.Interfaces[0].Routes, 2)
		require.Equal(t, "0.0.0.0/0", cfg.Interfaces[0].Routes[0].To)
		require.Equal(t, "dhcp4", cfg.Interfaces[0].Routes[0].Via)
		require.Len(t, cfg.Wireguard, 1)
		require.Equal(t, "wg0", cfg.Wireguard[0].Name)
		require.Equal(t, 1420, cfg.Wireguard[0].MTU)
		// key is empty as test doesn't call ApplyNetworkConfiguration
		require.Empty(t, cfg.Wireguard[0].PrivateKey)

		// Verify we can marshal and unmarshal the test config and don't loose any information.
		content, err := yaml.Dump(&cfg, yaml.WithV2Defaults())
		require.NoError(t, err)

		err = yaml.Load(content, &cfgAgain)
		require.NoError(t, err)
		require.Equal(t, cfg, cfgAgain)
	}

	{
		var cfg, cfgAgain api.SystemNetworkConfig

		// Test unmarshalling of the third test config.
		err := yaml.Load([]byte(networkdConfig3), &cfg)
		require.NoError(t, err)

		err = ValidateNetworkConfiguration(context.TODO(), &cfg, true)
		require.NoError(t, err)

		// Verify values were parsed correctly.
		require.Equal(t, "host", cfg.DNS.Hostname)
		require.Equal(t, "example.org", cfg.DNS.Domain)
		require.Len(t, cfg.DNS.SearchDomains, 1)
		require.Equal(t, "example.org", cfg.DNS.SearchDomains[0])
		require.Len(t, cfg.DNS.Nameservers, 2)
		require.Equal(t, "ns1.example.org", cfg.DNS.Nameservers[0])
		require.Equal(t, "ns2.example.org", cfg.DNS.Nameservers[1])
		require.True(t, cfg.DNS.DNSOverTLS)
		require.Len(t, cfg.Time.NTPServers, 2)
		require.Equal(t, "pool.ntp.example.org", cfg.Time.NTPServers[0])
		require.Equal(t, "10.10.10.10", cfg.Time.NTPServers[1])
		require.Len(t, cfg.Proxy.Servers, 1)
		require.Equal(t, "https://proxy.example.org", cfg.Proxy.Servers["example"].Host)
		require.Equal(t, "anonymous", cfg.Proxy.Servers["example"].Auth)

		// Verify we can marshal and unmarshal the test config and don't loose any information.
		content, err := yaml.Dump(&cfg, yaml.WithV2Defaults())
		require.NoError(t, err)

		err = yaml.Load(content, &cfgAgain)
		require.NoError(t, err)
		require.Equal(t, cfg, cfgAgain)
	}

	{
		var cfg, cfgAgain api.SystemNetworkConfig

		// Test unmarshalling of the fourth test config.
		err := yaml.Load([]byte(networkdConfig4), &cfg)
		require.NoError(t, err)

		err = ValidateNetworkConfiguration(context.TODO(), &cfg, true)
		require.NoError(t, err)

		// Verify values were parsed correctly.
		require.Empty(t, cfg.Interfaces)
		require.Len(t, cfg.Bonds, 1)
		require.Equal(t, "uplink", cfg.Bonds[0].Name)
		require.Equal(t, "802.3ad", cfg.Bonds[0].Mode)
		require.Equal(t, "aa:bb:cc:dd:ee:e1", cfg.Bonds[0].Hwaddr)
		require.True(t, cfg.Bonds[0].LLDP)
		require.Equal(t, 8250, cfg.Bonds[0].MTU)
		require.Len(t, cfg.Bonds[0].Members, 2)
		require.Equal(t, "aa:bb:cc:dd:ee:e1", cfg.Bonds[0].Members[0])
		require.Equal(t, "aa:bb:cc:dd:ee:e2", cfg.Bonds[0].Members[1])
		require.Len(t, cfg.Bonds[0].Roles, 1)
		require.Equal(t, "instances", cfg.Bonds[0].Roles[0])
		require.Len(t, cfg.VLANs, 1)
		require.Equal(t, "management", cfg.VLANs[0].Name)
		require.Equal(t, 10, cfg.VLANs[0].ID)
		require.Equal(t, "uplink", cfg.VLANs[0].Parent)
		require.Equal(t, 1500, cfg.VLANs[0].MTU)
		require.Len(t, cfg.VLANs[0].Addresses, 2)
		require.Equal(t, "dhcp4", cfg.VLANs[0].Addresses[0])
		require.Equal(t, "slaac", cfg.VLANs[0].Addresses[1])
		require.Len(t, cfg.VLANs[0].Roles, 1)
		require.Equal(t, "management", cfg.VLANs[0].Roles[0])

		// Verify we can marshal and unmarshal the test config and don't loose any information.
		content, err := yaml.Dump(&cfg, yaml.WithV2Defaults())
		require.NoError(t, err)

		err = yaml.Load(content, &cfgAgain)
		require.NoError(t, err)
		require.Equal(t, cfg, cfgAgain)
	}
}

func TestLinkFileGeneration(t *testing.T) {
	t.Parallel()

	var networkCfg api.SystemNetworkConfig

	// Test first config .link file generation.
	err := yaml.Load([]byte(networkdConfig1), &networkCfg)
	require.NoError(t, err)

	cfgs, err := generateLinkFileContents(context.TODO(), networkCfg)
	require.NoError(t, err)
	require.Len(t, cfgs, 4)
	require.Equal(t, "00-_paabbccddee01.link", cfgs[0].Name)
	require.Equal(t, "[Match]\nPermanentMACAddress=AA:BB:CC:DD:EE:01\n\n[Link]\nMACAddressPolicy=random\nNamePolicy=\nName=_paabbccddee01\nMTUBytes=9009\n", cfgs[0].Contents)
	require.Equal(t, "00-_paabbccddee02.link", cfgs[1].Name)
	require.Equal(t, "[Match]\nPermanentMACAddress=AA:BB:CC:DD:EE:02\n\n[Link]\nMACAddressPolicy=random\nNamePolicy=\nName=_paabbccddee02\nMTUBytes=9009\n", cfgs[1].Contents)
	require.Equal(t, "01-_paabbccddee03.link", cfgs[2].Name)
	require.Equal(t, "[Match]\nPermanentMACAddress=AA:BB:CC:DD:EE:03\n\n[Link]\nNamePolicy=\nName=_paabbccddee03\nMTUBytes=9009\n", cfgs[2].Contents)
	require.Equal(t, "01-_paabbccddee04.link", cfgs[3].Name)
	require.Equal(t, "[Match]\nPermanentMACAddress=AA:BB:CC:DD:EE:04\n\n[Link]\nNamePolicy=\nName=_paabbccddee04\nMTUBytes=9009\n", cfgs[3].Contents)

	// Test second config .link file generation.
	networkCfg = api.SystemNetworkConfig{}
	err = yaml.Load([]byte(networkdConfig2), &networkCfg)
	require.NoError(t, err)

	cfgs, err = generateLinkFileContents(context.TODO(), networkCfg)
	require.NoError(t, err)
	require.Len(t, cfgs, 1)
	require.Equal(t, "00-_paabbccddee01.link", cfgs[0].Name)
	require.Equal(t, "[Match]\nPermanentMACAddress=AA:BB:CC:DD:EE:01\n\n[Link]\nMACAddressPolicy=random\nNamePolicy=\nName=_paabbccddee01\nMTUBytes=9009\n", cfgs[0].Contents)

	// Test third config .link file generation.
	networkCfg = api.SystemNetworkConfig{}
	err = yaml.Load([]byte(networkdConfig3), &networkCfg)
	require.NoError(t, err)

	cfgs, err = generateLinkFileContents(context.TODO(), networkCfg)
	require.NoError(t, err)
	require.Len(t, cfgs, 1)
	require.Equal(t, "00-_pffeeddccbbaa.link", cfgs[0].Name)
	require.Equal(t, "[Match]\nPermanentMACAddress=FF:EE:DD:CC:BB:AA\n\n[Link]\nMACAddressPolicy=random\nNamePolicy=\nName=_pffeeddccbbaa\nMTUBytes=9009\n", cfgs[0].Contents)

	// Test fourth config .link file generation.
	networkCfg = api.SystemNetworkConfig{}
	err = yaml.Load([]byte(networkdConfig4), &networkCfg)
	require.NoError(t, err)

	cfgs, err = generateLinkFileContents(context.TODO(), networkCfg)
	require.NoError(t, err)
	require.Len(t, cfgs, 2)
	require.Equal(t, "01-_paabbccddeee1.link", cfgs[0].Name)
	require.Equal(t, "[Match]\nPermanentMACAddress=aa:bb:cc:dd:ee:e1\n\n[Link]\nNamePolicy=\nName=_paabbccddeee1\nMTUBytes=9009\n", cfgs[0].Contents)
	require.Equal(t, "01-_paabbccddeee2.link", cfgs[1].Name)
	require.Equal(t, "[Match]\nPermanentMACAddress=aa:bb:cc:dd:ee:e2\n\n[Link]\nNamePolicy=\nName=_paabbccddeee2\nMTUBytes=9009\n", cfgs[1].Contents)

	// Test fifth config .link file generation.
	networkCfg = api.SystemNetworkConfig{}
	err = yaml.Load([]byte(networkdConfig5), &networkCfg)
	require.NoError(t, err)

	cfgs, err = generateLinkFileContents(context.TODO(), networkCfg)
	require.NoError(t, err)
	require.Len(t, cfgs, 3)
	require.Equal(t, "00-_paabbccddee01.link", cfgs[0].Name)
	require.Equal(t, "[Match]\nPermanentMACAddress=AA:BB:CC:DD:EE:01\n\n[Link]\nMACAddressPolicy=random\nNamePolicy=\nName=_paabbccddee01\nMTUBytes=9009\nBitsPerSecond=10000M\nDuplex=full\nGenericReceiveOffload=false\nGenericReceiveOffloadHardware=false\nGenericSegmentationOffload=false\nTCPSegmentationOffload=false\nTCP6SegmentationOffload=false\nWakeOnLan=magic\nWakeOnLan=secureon\nWakeOnLanPassword=11:22:33:44:55:66\n\n[EnergyEfficientEthernet]\nEnable=false\n", cfgs[0].Contents)
	require.Equal(t, "01-_paabbccddee02.link", cfgs[1].Name)
	require.Equal(t, "[Match]\nPermanentMACAddress=AA:BB:CC:DD:EE:02\n\n[Link]\nNamePolicy=\nName=_paabbccddee02\nMTUBytes=9009\nAdvertise=2500baset-full\nAdvertise=1000baset-full\nAdvertise=100000baselr4-er4-full\nTCPSegmentationOffload=false\nTCP6SegmentationOffload=false\n\n[EnergyEfficientEthernet]\nEnable=false\n", cfgs[1].Contents)
	require.Equal(t, "01-_paabbccddee03.link", cfgs[2].Name)
	require.Equal(t, "[Match]\nPermanentMACAddress=AA:BB:CC:DD:EE:03\n\n[Link]\nNamePolicy=\nName=_paabbccddee03\nMTUBytes=9009\nAdvertise=2500baset-full\nAdvertise=1000baset-full\nAdvertise=100000baselr4-er4-full\nTCPSegmentationOffload=false\nTCP6SegmentationOffload=false\n\n[EnergyEfficientEthernet]\nEnable=false\n", cfgs[2].Contents)

	// Test sixth config .link file generation.
	networkCfg = api.SystemNetworkConfig{}
	err = yaml.Load([]byte(networkdConfig6), &networkCfg)
	require.NoError(t, err)

	cfgs, err = generateLinkFileContents(context.TODO(), networkCfg)
	require.NoError(t, err)
	require.Len(t, cfgs, 1)
	require.Equal(t, "00-_paabbccddee01.link", cfgs[0].Name)
	require.Equal(t, "[Match]\nPermanentMACAddress=AA:BB:CC:DD:EE:01\n\n[Link]\nMACAddressPolicy=random\nNamePolicy=\nName=_paabbccddee01\nMTUBytes=9009\nGenericReceiveOffload=false\nGenericReceiveOffloadHardware=false\nTCPSegmentationOffload=false\nTCP6SegmentationOffload=false\nWakeOnLan=magic\nWakeOnLan=secureon\nWakeOnLanPassword=11:22:33:44:55:66\n\n[EnergyEfficientEthernet]\nEnable=false\n", cfgs[0].Contents)
}

func TestNetdevFileGeneration(t *testing.T) {
	t.Parallel()

	var networkCfg api.SystemNetworkConfig

	// Test first config .netdev file generation.
	err := yaml.Load([]byte(networkdConfig1), &networkCfg)
	require.NoError(t, err)

	cfgs, err := generateNetdevFileContents(networkCfg)
	require.NoError(t, err)
	require.Len(t, cfgs, 9)
	require.Equal(t, "10-san1.netdev", cfgs[0].Name)
	require.Equal(t, "[NetDev]\nName=san1\nKind=bridge\n\n[Bridge]\nVLANFiltering=true\n", cfgs[0].Contents)
	require.Equal(t, "10-_vsan1.netdev", cfgs[1].Name)
	require.Equal(t, "[NetDev]\nName=_vsan1\nKind=veth\nMACAddress=AA:BB:CC:DD:EE:01\n\n[Peer]\nName=_iaabbccddee01\n", cfgs[1].Contents)
	require.Equal(t, "10-san2.netdev", cfgs[2].Name)
	require.Equal(t, "[NetDev]\nName=san2\nKind=bridge\n\n[Bridge]\nVLANFiltering=true\n", cfgs[2].Contents)
	require.Equal(t, "10-_vsan2.netdev", cfgs[3].Name)
	require.Equal(t, "[NetDev]\nName=_vsan2\nKind=veth\nMACAddress=AA:BB:CC:DD:EE:02\n\n[Peer]\nName=_iaabbccddee02\n", cfgs[3].Contents)
	require.Equal(t, "11-_bmanagement.netdev", cfgs[4].Name)
	require.Equal(t, "[NetDev]\nName=_bmanagement\nKind=bond\n\n[Bond]\nMode=802.3ad\nTransmitHashPolicy=layer3+4\nLACPTransmitRate=fast\nMIIMonitorSec=100ms\n", cfgs[4].Contents)
	require.Equal(t, "11-management.netdev", cfgs[5].Name)
	require.Equal(t, "[NetDev]\nName=management\nKind=bridge\n\n[Bridge]\nVLANFiltering=true\n", cfgs[5].Contents)
	require.Equal(t, "11-_vmanagement.netdev", cfgs[6].Name)
	require.Equal(t, "[NetDev]\nName=_vmanagement\nKind=veth\nMACAddress=AA:BB:CC:DD:EE:03\n\n[Peer]\nName=_iaabbccddee03\n", cfgs[6].Contents)
	require.Equal(t, "12-uplink.netdev", cfgs[7].Name)
	require.Equal(t, "[NetDev]\nName=uplink\nKind=vlan\n\n[VLAN]\nId=1234\n", cfgs[7].Contents)
	require.Equal(t, "13-wg0.netdev", cfgs[8].Name)
	require.Equal(t, "[NetDev]\nName=wg0\nKind=wireguard\n\n[WireGuard]\nPrivateKey=AE1SCwtkp8ruDYlUa9x9wsoTzEOePl3P9sMdFFa9PmI=\nListenPort=51820\n\n[WireGuardPeer]\nPublicKey=rJhRcAtHUldTAA/J+TPQPQpr6G9C2Arf5FiTVwjOYCE=\nAllowedIPs=10.9.0.1/32\nAllowedIPs=fd25:6c9a:6c19::1/128\nAllowedIPs=192.168.1.0/24\nEndpoint=10.102.89.87:51820\n\n[WireGuardPeer]\nPublicKey=qPYSgwaJe0VZb4M8smTPpd2rfKHz0X0ypq54ZY4ATVQ=\nAllowedIPs=10.9.0.3/32\nAllowedIPs=fd25:6c9a:6c19::3/128\nEndpoint=10.180.60.231:51820\n\n", cfgs[8].Contents)

	// Test second config .netdev file generation.
	networkCfg = api.SystemNetworkConfig{}
	err = yaml.Load([]byte(networkdConfig2), &networkCfg)
	require.NoError(t, err)

	cfgs, err = generateNetdevFileContents(networkCfg)
	require.NoError(t, err)
	require.Len(t, cfgs, 3)
	require.Equal(t, "10-management.netdev", cfgs[0].Name)
	require.Equal(t, "[NetDev]\nName=management\nKind=bridge\n\n[Bridge]\nVLANFiltering=true\n", cfgs[0].Contents)
	require.Equal(t, "10-_vmanagement.netdev", cfgs[1].Name)
	require.Equal(t, "[NetDev]\nName=_vmanagement\nKind=veth\nMACAddress=AA:BB:CC:DD:EE:01\n\n[Peer]\nName=_iaabbccddee01\n", cfgs[1].Contents)
	require.Equal(t, "13-wg0.netdev", cfgs[2].Name)
	require.Equal(t, "[NetDev]\nName=wg0\nKind=wireguard\n\n[WireGuard]\nPrivateKey=\nFirewallMark=51820\n\n", cfgs[2].Contents)

	// Test third config .netdev file generation.
	networkCfg = api.SystemNetworkConfig{}
	err = yaml.Load([]byte(networkdConfig3), &networkCfg)
	require.NoError(t, err)

	// The third test case contains a mock USB NIC name, and we must first validate the config
	// to properly correct that name.
	err = ValidateNetworkConfiguration(context.TODO(), &networkCfg, true)
	require.NoError(t, err)

	cfgs, err = generateNetdevFileContents(networkCfg)
	require.NoError(t, err)
	require.Len(t, cfgs, 2)
	require.Equal(t, "10-ffeeddccbbaa.netdev", cfgs[0].Name)
	require.Equal(t, "[NetDev]\nName=ffeeddccbbaa\nKind=bridge\n\n[Bridge]\nVLANFiltering=true\n", cfgs[0].Contents)
	require.Equal(t, "10-_vffeeddccbbaa.netdev", cfgs[1].Name)
	require.Equal(t, "[NetDev]\nName=_vffeeddccbbaa\nKind=veth\nMACAddress=FF:EE:DD:CC:BB:AA\n\n[Peer]\nName=_iffeeddccbbaa\n", cfgs[1].Contents)

	// Test fourth config .netdev file generation.
	networkCfg = api.SystemNetworkConfig{}
	err = yaml.Load([]byte(networkdConfig4), &networkCfg)
	require.NoError(t, err)

	cfgs, err = generateNetdevFileContents(networkCfg)
	require.NoError(t, err)
	require.Len(t, cfgs, 4)
	require.Equal(t, "11-_buplink.netdev", cfgs[0].Name)
	require.Equal(t, "[NetDev]\nName=_buplink\nKind=bond\n\n[Bond]\nMode=802.3ad\nTransmitHashPolicy=layer3+4\nLACPTransmitRate=fast\nMIIMonitorSec=100ms\n", cfgs[0].Contents)
	require.Equal(t, "11-uplink.netdev", cfgs[1].Name)
	require.Equal(t, "[NetDev]\nName=uplink\nKind=bridge\n\n[Bridge]\nVLANFiltering=true\n", cfgs[1].Contents)
	require.Equal(t, "11-_vuplink.netdev", cfgs[2].Name)
	require.Equal(t, "[NetDev]\nName=_vuplink\nKind=veth\nMACAddress=aa:bb:cc:dd:ee:e1\n\n[Peer]\nName=_iaabbccddeee1\n", cfgs[2].Contents)
	require.Equal(t, "12-management.netdev", cfgs[3].Name)
	require.Equal(t, "[NetDev]\nName=management\nKind=vlan\n\n[VLAN]\nId=10\n", cfgs[3].Contents)
}

func TestNetworkFileGeneration(t *testing.T) {
	t.Parallel()

	var networkCfg api.SystemNetworkConfig

	// Test first config .network file generation.
	err := yaml.Load([]byte(networkdConfig1), &networkCfg)
	require.NoError(t, err)

	cfgs, err := generateNetworkFileContents(context.TODO(), networkCfg)
	require.NoError(t, err)
	require.Len(t, cfgs, 16)
	require.Equal(t, "20-_vsan1.network", cfgs[0].Name)
	require.Equal(t, "[Match]\nName=_vsan1\n\n[Link]\nRequiredForOnline=yes\nRequiredFamilyForOnline=both\nMTUBytes=1500\n\n[DHCP]\nClientIdentifier=mac\nRouteMetric=100\nUseMTU=true\n\n[DHCPv6]\nWithoutRA=solicit\n\n[Network]\nLinkLocalAddressing=ipv6\nAddress=10.0.101.10/24\nAddress=fd40:1234:1234:101::10/64\nIPv6AcceptRA=false\n", cfgs[0].Contents)
	require.Equal(t, "20-_iaabbccddee01.network", cfgs[1].Name)
	require.Equal(t, "[Match]\nName=_iaabbccddee01\n\n[Link]\nMTUBytes=9009\n\n[Network]\nBridge=san1\n", cfgs[1].Contents)
	require.Equal(t, "20-_paabbccddee01.network", cfgs[2].Name)
	require.Equal(t, "[Match]\nName=_paabbccddee01\n\n[Link]\nMTUBytes=9009\n\n[Network]\nDescription=san1\nLLDP=false\nEmitLLDP=false\nBridge=san1\n", cfgs[2].Contents)
	require.Equal(t, "20-san1.network", cfgs[3].Name)
	require.Equal(t, "[Match]\nName=san1\n\n[Link]\nMTUBytes=9009\n\n[Network]\nLinkLocalAddressing=no\nConfigureWithoutCarrier=yes\nIPv4ReversePathFilter=no\n", cfgs[3].Contents)
	require.Equal(t, "20-_vsan2.network", cfgs[4].Name)
	require.Equal(t, "[Match]\nName=_vsan2\n\n[Link]\nRequiredForOnline=yes\nRequiredFamilyForOnline=both\nMTUBytes=1500\n\n[DHCP]\nClientIdentifier=mac\nRouteMetric=100\nUseMTU=true\n\n[DHCPv6]\nWithoutRA=solicit\n\n[Network]\nLinkLocalAddressing=ipv6\nAddress=10.0.102.10/24\nAddress=fd40:1234:1234:102::10/64\nIPv6AcceptRA=false\n", cfgs[4].Contents)
	require.Equal(t, "20-_iaabbccddee02.network", cfgs[5].Name)
	require.Equal(t, "[Match]\nName=_iaabbccddee02\n\n[Link]\nMTUBytes=9009\n\n[Network]\nBridge=san2\n\n[BridgeVLAN]\nVLAN=10\n", cfgs[5].Contents)
	require.Equal(t, "20-_paabbccddee02.network", cfgs[6].Name)
	require.Equal(t, "[Match]\nName=_paabbccddee02\n\n[Link]\nMTUBytes=9009\n\n[Network]\nDescription=san2\nLLDP=false\nEmitLLDP=false\nBridge=san2\n\n[BridgeVLAN]\nVLAN=10\n", cfgs[6].Contents)
	require.Equal(t, "20-san2.network", cfgs[7].Name)
	require.Equal(t, "[Match]\nName=san2\n\n[Link]\nMTUBytes=9009\n\n[Network]\nLinkLocalAddressing=no\nConfigureWithoutCarrier=yes\nIPv4ReversePathFilter=no\n", cfgs[7].Contents)
	require.Equal(t, "21-_bmanagement-dev0.network", cfgs[8].Name)
	require.Equal(t, "[Match]\nName=_paabbccddee03\n\n[Link]\nMTUBytes=9009\n\n[Network]\nDescription=management\nLLDP=false\nEmitLLDP=false\nBond=_bmanagement\n", cfgs[8].Contents)
	require.Equal(t, "21-_bmanagement-dev1.network", cfgs[9].Name)
	require.Equal(t, "[Match]\nName=_paabbccddee04\n\n[Link]\nMTUBytes=9009\n\n[Network]\nDescription=management\nLLDP=false\nEmitLLDP=false\nBond=_bmanagement\n", cfgs[9].Contents)
	require.Equal(t, "21-_vmanagement.network", cfgs[10].Name)
	require.Equal(t, "[Match]\nName=_vmanagement\n\n[Link]\nRequiredForOnline=yes\nRequiredFamilyForOnline=any\nMTUBytes=8750\n\n[DHCP]\nClientIdentifier=mac\nRouteMetric=100\nUseMTU=true\n\n[DHCPv6]\nWithoutRA=solicit\n\n[Network]\nVLAN=uplink\nLinkLocalAddressing=ipv6\nAddress=10.0.100.10/24\nAddress=fd40:1234:1234:100::10/64\nIPv6AcceptRA=false\n[Route]\nGateway=10.0.100.1\nGatewayOnLink=yes\nDestination=0.0.0.0/0\n\n[Route]\nGateway=fd40:1234:1234:100::1\nGatewayOnLink=yes\nDestination=::/0\n\n[Route]\nGateway=10.0.100.2\nDestination=192.0.2.0/24\n\n", cfgs[10].Contents)
	require.Equal(t, "21-_iaabbccddee03.network", cfgs[11].Name)
	require.Equal(t, "[Match]\nName=_iaabbccddee03\n\n[Link]\nMTUBytes=9000\n\n[Network]\nBridge=management\n\n[BridgeVLAN]\nVLAN=100\n\n[BridgeVLAN]\nVLAN=1234\n", cfgs[11].Contents)
	require.Equal(t, "21-_bmanagement.network", cfgs[12].Name)
	require.Equal(t, "[Match]\nName=_bmanagement\n\n[Link]\nMTUBytes=9000\n\n[Network]\nLinkLocalAddressing=no\nConfigureWithoutCarrier=yes\nBridge=management\n\n[BridgeVLAN]\nVLAN=100\n\n[BridgeVLAN]\nVLAN=1234\n", cfgs[12].Contents)
	require.Equal(t, "21-management.network", cfgs[13].Name)
	require.Equal(t, "[Match]\nName=management\n\n[Link]\nMTUBytes=9000\n\n[Network]\nLinkLocalAddressing=no\nConfigureWithoutCarrier=yes\nIPv4ReversePathFilter=no\n", cfgs[13].Contents)
	require.Equal(t, "22-uplink.network", cfgs[14].Name)
	require.Equal(t, "[Match]\nName=uplink\n\n[Link]\nRequiredForOnline=yes\nRequiredFamilyForOnline=ipv4\nMTUBytes=1500\n\n[DHCP]\nClientIdentifier=mac\nRouteMetric=100\nUseMTU=true\n\n[DHCPv6]\nWithoutRA=solicit\n\n[Network]\nLinkLocalAddressing=ipv6\nIPv6AcceptRA=false\nDHCP=ipv4\n[Route]\nGateway=_dhcp4\nDestination=0.0.0.0/0\n\n", cfgs[14].Contents)
	require.Equal(t, "23-wg0.network", cfgs[15].Name)
	require.Equal(t, "[Match]\nName=wg0\n\n[Link]\nMTUBytes=1280\n\n[Network]\nLinkLocalAddressing=ipv6\nAddress=10.9.0.7/24\nAddress=fd25:6c9a:6c19::7/64\nIPv6AcceptRA=false\n[Route]\nGateway=10.9.0.3\nDestination=192.168.2.0/24\n\n", cfgs[15].Contents)

	// Test second config .network file generation.
	networkCfg = api.SystemNetworkConfig{}
	err = yaml.Load([]byte(networkdConfig2), &networkCfg)
	require.NoError(t, err)

	cfgs, err = generateNetworkFileContents(context.TODO(), networkCfg)
	require.NoError(t, err)
	require.Len(t, cfgs, 5)
	require.Equal(t, "20-_vmanagement.network", cfgs[0].Name)
	require.Equal(t, "[Match]\nName=_vmanagement\n\n[Link]\nRequiredForOnline=yes\nRequiredFamilyForOnline=ipv6\nMTUBytes=8500\n\n[DHCP]\nClientIdentifier=mac\nRouteMetric=100\nUseMTU=true\n\n[DHCPv6]\nWithoutRA=solicit\n\n[Network]\nLinkLocalAddressing=ipv6\nIPv6AcceptRA=true\nDHCP=ipv4\n[Route]\nGateway=_dhcp4\nDestination=0.0.0.0/0\n\n[Route]\nGateway=_ipv6ra\nDestination=::/0\n\n", cfgs[0].Contents)
	require.Equal(t, "20-_iaabbccddee01.network", cfgs[1].Name)
	require.Equal(t, "[Match]\nName=_iaabbccddee01\n\n[Link]\nMTUBytes=9009\n\n[Network]\nBridge=management\n", cfgs[1].Contents)
	require.Equal(t, "20-_paabbccddee01.network", cfgs[2].Name)
	require.Equal(t, "[Match]\nName=_paabbccddee01\n\n[Link]\nMTUBytes=9009\n\n[Network]\nDescription=management\nLLDP=false\nEmitLLDP=false\nBridge=management\n", cfgs[2].Contents)
	require.Equal(t, "20-management.network", cfgs[3].Name)
	require.Equal(t, "[Match]\nName=management\n\n[Link]\nMTUBytes=9009\n\n[Network]\nLinkLocalAddressing=no\nConfigureWithoutCarrier=yes\nIPv4ReversePathFilter=no\n", cfgs[3].Contents)
	require.Equal(t, "23-wg0.network", cfgs[4].Name)
	require.Equal(t, "[Match]\nName=wg0\n\n[Link]\nMTUBytes=1420\n\n[Network]\nLinkLocalAddressing=ipv6\nAddress=10.9.0.7/24\nAddress=fd25:6c9a:6c19::7/64\nIPv6AcceptRA=false\n[Route]\nGateway=10.9.0.1\nDestination=0.0.0.0/0\nTable=51820\n\n[RoutingPolicyRule]\nFamily=both\nSuppressPrefixLength=0\nTable=main\nPriority=30000\n\n[RoutingPolicyRule]\nFamily=both\nFirewallMark=51820\nInvertRule=true\nTable=51820\nPriority=30001\n\n", cfgs[4].Contents)

	// Test third config .network file generation.
	networkCfg = api.SystemNetworkConfig{}
	err = yaml.Load([]byte(networkdConfig3), &networkCfg)
	require.NoError(t, err)

	// The third test case contains a mock USB NIC name, and we must first validate the config
	// to properly correct that name.
	err = ValidateNetworkConfiguration(context.TODO(), &networkCfg, true)
	require.NoError(t, err)

	cfgs, err = generateNetworkFileContents(context.TODO(), networkCfg)
	require.NoError(t, err)
	require.Len(t, cfgs, 4)
	require.Equal(t, "20-_vffeeddccbbaa.network", cfgs[0].Name)
	require.Equal(t, "[Match]\nName=_vffeeddccbbaa\n\n[Link]\nRequiredForOnline=no\nMTUBytes=1500\n\n[DHCP]\nClientIdentifier=mac\nRouteMetric=100\nUseMTU=true\n\n[DHCPv6]\nWithoutRA=solicit\n\n[Network]\nDomains=example.org \nDNS=ns1.example.org\nDNS=ns2.example.org\nDNSOverTLS=yes\nNTP=pool.ntp.example.org\nNTP=10.10.10.10\nLinkLocalAddressing=ipv6\nIPv6AcceptRA=false\nDHCP=ipv4\n", cfgs[0].Contents)
	require.Equal(t, "20-_iffeeddccbbaa.network", cfgs[1].Name)
	require.Equal(t, "[Match]\nName=_iffeeddccbbaa\n\n[Link]\nMTUBytes=9009\n\n[Network]\nBridge=ffeeddccbbaa\n", cfgs[1].Contents)
	require.Equal(t, "20-_pffeeddccbbaa.network", cfgs[2].Name)
	require.Equal(t, "[Match]\nName=_pffeeddccbbaa\n\n[Link]\nMTUBytes=9009\n\n[Network]\nDescription=ffeeddccbbaa\nLLDP=false\nEmitLLDP=false\nBridge=ffeeddccbbaa\n", cfgs[2].Contents)
	require.Equal(t, "20-ffeeddccbbaa.network", cfgs[3].Name)
	require.Equal(t, "[Match]\nName=ffeeddccbbaa\n\n[Link]\nMTUBytes=9009\n\n[Network]\nLinkLocalAddressing=no\nConfigureWithoutCarrier=yes\nIPv4ReversePathFilter=no\n", cfgs[3].Contents)

	// Test fourth config .network file generation.
	networkCfg = api.SystemNetworkConfig{}
	err = yaml.Load([]byte(networkdConfig4), &networkCfg)
	require.NoError(t, err)

	cfgs, err = generateNetworkFileContents(context.TODO(), networkCfg)
	require.NoError(t, err)
	require.Len(t, cfgs, 7)
	require.Equal(t, "21-_buplink-dev0.network", cfgs[0].Name)
	require.Equal(t, "[Match]\nName=_paabbccddeee1\n\n[Link]\nMTUBytes=9009\n\n[Network]\nDescription=uplink\nLLDP=true\nEmitLLDP=true\nBond=_buplink\n", cfgs[0].Contents)
	require.Equal(t, "21-_buplink-dev1.network", cfgs[1].Name)
	require.Equal(t, "[Match]\nName=_paabbccddeee2\n\n[Link]\nMTUBytes=9009\n\n[Network]\nDescription=uplink\nLLDP=true\nEmitLLDP=true\nBond=_buplink\n", cfgs[1].Contents)
	require.Equal(t, "21-_vuplink.network", cfgs[2].Name)
	require.Equal(t, "[Match]\nName=_vuplink\n\n[Link]\nRequiredForOnline=no\nMTUBytes=8250\n\n[DHCP]\nClientIdentifier=mac\nRouteMetric=100\nUseMTU=true\n\n[DHCPv6]\nWithoutRA=solicit\n\n[Network]\nVLAN=management\nLinkLocalAddressing=no\nConfigureWithoutCarrier=yes\nIPv4ReversePathFilter=no\nIPv6AcceptRA=false\n", cfgs[2].Contents)
	require.Equal(t, "21-_iaabbccddeee1.network", cfgs[3].Name)
	require.Equal(t, "[Match]\nName=_iaabbccddeee1\n\n[Link]\nMTUBytes=9000\n\n[Network]\nBridge=uplink\n\n[BridgeVLAN]\nVLAN=10\n", cfgs[3].Contents)
	require.Equal(t, "21-_buplink.network", cfgs[4].Name)
	require.Equal(t, "[Match]\nName=_buplink\n\n[Link]\nMTUBytes=9000\n\n[Network]\nLinkLocalAddressing=no\nConfigureWithoutCarrier=yes\nBridge=uplink\n\n[BridgeVLAN]\nVLAN=10\n", cfgs[4].Contents)
	require.Equal(t, "21-uplink.network", cfgs[5].Name)
	require.Equal(t, "[Match]\nName=uplink\n\n[Link]\nMTUBytes=9000\n\n[Network]\nLinkLocalAddressing=no\nConfigureWithoutCarrier=yes\nIPv4ReversePathFilter=no\n", cfgs[5].Contents)
	require.Equal(t, "22-management.network", cfgs[6].Name)
	require.Equal(t, "[Match]\nName=management\n\n[Link]\nRequiredForOnline=yes\nRequiredFamilyForOnline=both\nMTUBytes=1500\n\n[DHCP]\nClientIdentifier=mac\nRouteMetric=100\nUseMTU=true\n\n[DHCPv6]\nWithoutRA=solicit\n\n[Network]\nLinkLocalAddressing=ipv6\nIPv6AcceptRA=true\nDHCP=ipv4\n", cfgs[6].Contents)
}

func TestVLANTags(t *testing.T) {
	t.Parallel()

	vlans := []api.SystemNetworkVLAN{
		{Name: "vlan20", Parent: "uplink", ID: 20},
		{Name: "vlan30", Parent: "storage", ID: 30},
		{Name: "vlan10", Parent: "uplink", ID: 10},
	}

	require.Equal(t, []int{10, 20, 100}, getVLANTags("uplink", []int{100, 20}, vlans))
}

func TestValidateAdvertiseModes(t *testing.T) {
	t.Parallel()

	someValidModes := [...]string{
		"10baset-half", "10baset-full", "100baset-half", "100baset-full", "1000baset-full", "1000basex-full",
		"2500baset-full", "2500basex-full", "5000baset-full", "10000baset-full", "10000basesr-full", "10000baselr-full",
		"10000basecr-full", "25000basesr-full", "25000basecr-full", "40000basesr4-full", "100000basesr4-full",
		"100000baselr4-er4-full", "50000baselr-er-fr-full", "100000baselr2-er2-fr2-full", "200000baselr4-er4-fr4-full",
		"400000baselr8-er8-fr8-full", "100000baselr-er-fr-full", "200000baselr2-er2-fr2-full", "400000baselr4-er4-fr4-full",
		"800000basedr8-2-full", "10baset1s-p2mp-half", "200000basedr-2-full", "400000basedr2-2-full", "800000basedr4-2-full",
		"1600000basedr8-2-full", "pause", "asym-pause", "autonegotiation", "fec-none", "fec-rs", "fec-baser", "fec-llrs",
	}

	for _, mode := range someValidModes {
		require.NoError(t, validateEthernet(&api.SystemNetworkEthernet{Advertise: []string{mode}}), mode)
	}

	someInvalidModes := [...]string{"2500baseT/Full", "1000baseT-Full", "1000baset", "10g", "full", ""}

	for _, mode := range someInvalidModes {
		require.Error(t, validateEthernet(&api.SystemNetworkEthernet{Advertise: []string{mode}}), mode)
	}
}

func TestLLDPReceiveOnly(t *testing.T) {
	t.Parallel()

	networkCfg := api.SystemNetworkConfig{
		Interfaces: []api.SystemNetworkInterface{
			{
				Name:            "eno1",
				Hwaddr:          "aa:bb:cc:dd:ee:01",
				LLDPReceiveOnly: true,
			},
		},
		Bonds: []api.SystemNetworkBond{
			{
				Name:            "uplink",
				Mode:            "802.3ad",
				Members:         []string{"aa:bb:cc:dd:ee:02"},
				LLDP:            true,
				LLDPReceiveOnly: true,
			},
		},
	}

	cfgs, err := generateNetworkFileContents(context.TODO(), networkCfg)
	require.NoError(t, err)

	contents := map[string]string{}
	for _, cfg := range cfgs {
		contents[cfg.Name] = cfg.Contents
	}

	require.Equal(t, "[Match]\nName=_paabbccddee01\n\n[Link]\nMTUBytes=9009\n\n[Network]\nDescription=eno1\nLLDP=true\nEmitLLDP=false\nBridge=eno1\n", contents["20-_paabbccddee01.network"])
	require.Equal(t, "[Match]\nName=_paabbccddee02\n\n[Link]\nMTUBytes=9009\n\n[Network]\nDescription=uplink\nLLDP=true\nEmitLLDP=false\nBond=_buplink\n", contents["21-_buplink-dev0.network"])
}

func TestParseLLDPInfo(t *testing.T) {
	t.Parallel()

	// Shaped like "networkctl lldp --json=short" output (systemd v258 field names).
	output := `{"Neighbors":[{"InterfaceIndex":3,"InterfaceName":"_paabbccddee01","Neighbors":[{"ChassisID":"50:00:00:cb:38:c2","RawChassisID":[4,80,0,0,203,56,194],"PortID":"Ethernet1","RawPortID":[5,69,116,104,101,114,110,101,116,49],"PortDescription":"hv1 eno1","SystemName":"leaf1","SystemDescription":"Arista Networks EOS version 4.33.1F","EnabledCapabilities":20,"VlanID":10}]}]}`

	lldp, err := parseLLDPInfo(output)
	require.NoError(t, err)
	require.Equal(t, []api.SystemNetworkLLDPState{
		{
			Name:         "leaf1",
			Description:  "Arista Networks EOS version 4.33.1F",
			ChassisID:    "50:00:00:cb:38:c2",
			PortID:       "Ethernet1",
			Port:         "hv1 eno1",
			Capabilities: []string{"bridge", "router"},
			VLAN:         10,
		},
	}, lldp)

	// No neighbors.
	lldp, err = parseLLDPInfo(`{"Neighbors":[{"InterfaceIndex":3,"InterfaceName":"_paabbccddee01","Neighbors":[]}]}`)
	require.NoError(t, err)
	require.Empty(t, lldp)

	lldp, err = parseLLDPInfo(`{"Neighbors":[]}`)
	require.NoError(t, err)
	require.Empty(t, lldp)
}

func TestDecodeLLDPCapabilities(t *testing.T) {
	t.Parallel()

	require.Equal(t, []string{}, decodeLLDPCapabilities(0))
	require.Equal(t, []string{"other", "station"}, decodeLLDPCapabilities(0x81))
	require.Equal(t, []string{"bridge", "router", "c-vlan", "tpmr"}, decodeLLDPCapabilities(0x514))
}

func TestCapMTU(t *testing.T) {
	t.Parallel()

	// Without a higher configured MTU, the device MTU stays at 9000 or below.
	require.Equal(t, 9000, capMTU(9216, 0))
	require.Equal(t, 9000, capMTU(9216, 1500))
	require.Equal(t, 1500, capMTU(1500, 0))

	// A configured MTU above 9000 raises the limit, up to the device maximum.
	require.Equal(t, 9100, capMTU(9216, 9100))
	require.Equal(t, 9216, capMTU(9216, 9600))
}

func TestMTUAbove9000(t *testing.T) {
	t.Parallel()

	require.NoError(t, validateMTU(9216))
	require.NoError(t, validateMTU(16384))
	require.Error(t, validateMTU(16385))

	networkCfg := api.SystemNetworkConfig{
		Interfaces: []api.SystemNetworkInterface{
			{
				Name:   "eno1",
				Hwaddr: "aa:bb:cc:dd:ee:01",
				MTU:    9100,
			},
		},
		Bonds: []api.SystemNetworkBond{
			{
				Name:    "uplink",
				Mode:    "802.3ad",
				Members: []string{"aa:bb:cc:dd:ee:02"},
				MTU:     9200,
			},
		},
		VLANs: []api.SystemNetworkVLAN{
			{
				Name:   "underlay",
				Parent: "uplink",
				ID:     10,
				MTU:    9200,
			},
		},
	}

	links, err := generateLinkFileContents(context.TODO(), networkCfg)
	require.NoError(t, err)
	require.Len(t, links, 2)
	require.Contains(t, links[0].Contents, "\nMTUBytes=9100\n")
	require.Contains(t, links[1].Contents, "\nMTUBytes=9200\n")

	cfgs, err := generateNetworkFileContents(context.TODO(), networkCfg)
	require.NoError(t, err)

	contents := map[string]string{}
	for _, cfg := range cfgs {
		contents[cfg.Name] = cfg.Contents
	}

	// The interface, its bridge and the physical device all use the configured MTU.
	require.Contains(t, contents["20-_veno1.network"], "\nMTUBytes=9100\n")
	require.Contains(t, contents["20-_paabbccddee01.network"], "\nMTUBytes=9100\n")
	require.Contains(t, contents["20-eno1.network"], "\nMTUBytes=9100\n")

	// The bond, its devices and the VLAN on top of it use the configured MTU.
	require.Contains(t, contents["21-_vuplink.network"], "\nMTUBytes=9200\n")
	require.Contains(t, contents["21-_buplink-dev0.network"], "\nMTUBytes=9200\n")
	require.Contains(t, contents["21-_buplink.network"], "\nMTUBytes=9200\n")
	require.Contains(t, contents["21-uplink.network"], "\nMTUBytes=9200\n")
	require.Contains(t, contents["22-underlay.network"], "\nMTUBytes=9200\n")
}

func TestLinkLocalAddresses(t *testing.T) {
	t.Parallel()

	require.NoError(t, validateInterfaceAddress("link-local4"))
	require.NoError(t, validateInterfaceAddress("link-local6"))
	require.EqualError(t, validateInterfaceAddress("link-local"), "invalid IP address 'link-local', must provide a CIDR mask")

	// Only link-local addresses don't count as configured IP addresses.
	linkLocalOnlyCfg := api.SystemNetworkConfig{
		Interfaces: []api.SystemNetworkInterface{
			{
				Name:      "uplink0",
				Hwaddr:    "aa:bb:cc:dd:ee:01",
				Addresses: []string{"link-local4", "link-local6"},
			},
		},
	}

	err := ValidateNetworkConfiguration(context.TODO(), &linkLocalOnlyCfg, false)
	require.EqualError(t, err, "zero IP addresses are configured")

	networkCfg := api.SystemNetworkConfig{
		Interfaces: []api.SystemNetworkInterface{
			{
				Name:      "mgmt",
				Hwaddr:    "aa:bb:cc:dd:ee:01",
				Addresses: []string{"10.0.0.10/24", "link-local4"},
			},
		},
		VLANs: []api.SystemNetworkVLAN{
			{
				Name:      "fabric6",
				Parent:    "mgmt",
				ID:        10,
				Addresses: []string{"link-local6"},
			},
			{
				Name:      "fabric4",
				Parent:    "mgmt",
				ID:        11,
				Addresses: []string{"link-local4"},
			},
			{
				Name:      "fabric",
				Parent:    "mgmt",
				ID:        12,
				Addresses: []string{"link-local4", "link-local6"},
			},
		},
	}

	err = ValidateNetworkConfiguration(context.TODO(), &networkCfg, false)
	require.NoError(t, err)

	cfgs, err := generateNetworkFileContents(context.TODO(), networkCfg)
	require.NoError(t, err)

	contents := map[string]string{}
	for _, cfg := range cfgs {
		contents[cfg.Name] = cfg.Contents
	}

	// A static address and link-local4 give both link-local families.
	require.Contains(t, contents["20-_vmgmt.network"], "\nLinkLocalAddressing=yes\n")
	require.Contains(t, contents["20-_vmgmt.network"], "\nAddress=10.0.0.10/24\n")
	require.NotContains(t, contents["20-_vmgmt.network"], "Address=link-local")

	require.Equal(t, "[Match]\nName=fabric6\n\n[Link]\nRequiredForOnline=no\nMTUBytes=1500\n\n[DHCP]\nClientIdentifier=mac\nRouteMetric=100\nUseMTU=true\n\n[DHCPv6]\nWithoutRA=solicit\n\n[Network]\nLinkLocalAddressing=ipv6\nIPv4ReversePathFilter=no\nIPv6AcceptRA=false\n", contents["22-fabric6.network"])
	require.Equal(t, "[Match]\nName=fabric4\n\n[Link]\nRequiredForOnline=no\nMTUBytes=1500\n\n[DHCP]\nClientIdentifier=mac\nRouteMetric=100\nUseMTU=true\n\n[DHCPv6]\nWithoutRA=solicit\n\n[Network]\nLinkLocalAddressing=ipv4\nIPv6AcceptRA=false\n", contents["22-fabric4.network"])
	require.Contains(t, contents["22-fabric.network"], "\nRequiredForOnline=no\n")
	require.Contains(t, contents["22-fabric.network"], "\nLinkLocalAddressing=yes\n")
}

func TestLoopbackConfig(t *testing.T) {
	t.Parallel()

	cfg := api.SystemNetworkConfig{Loopbacks: []api.SystemNetworkLoopback{
		{Name: "loopback", Addresses: []string{"10.255.0.11/32", "2001:db8::11/128"}},
		{Name: "anycast", Addresses: []string{"192.0.2.53/32"}},
	}}

	err := ValidateNetworkConfiguration(context.TODO(), &cfg, true)
	require.NoError(t, err)

	cfgs, err := generateNetdevFileContents(cfg)
	require.NoError(t, err)
	require.Len(t, cfgs, 2)
	require.Equal(t, "08-loopback.netdev", cfgs[0].Name)
	require.Equal(t, "[NetDev]\nName=loopback\nKind=dummy\n", cfgs[0].Contents)
	require.Equal(t, "08-anycast.netdev", cfgs[1].Name)
	require.Equal(t, "[NetDev]\nName=anycast\nKind=dummy\n", cfgs[1].Contents)

	cfgs, err = generateNetworkFileContents(context.TODO(), cfg)
	require.NoError(t, err)
	require.Len(t, cfgs, 2)
	require.Equal(t, "24-loopback.network", cfgs[0].Name)
	require.Equal(t, "[Match]\nName=loopback\n\n[Link]\nRequiredForOnline=no\n\n[Network]\nLinkLocalAddressing=no\nConfigureWithoutCarrier=yes\nAddress=10.255.0.11/32\nAddress=2001:db8::11/128\n", cfgs[0].Contents)
	require.Equal(t, "24-anycast.network", cfgs[1].Name)
	require.Equal(t, "[Match]\nName=anycast\n\n[Link]\nRequiredForOnline=no\n\n[Network]\nLinkLocalAddressing=no\nConfigureWithoutCarrier=yes\nAddress=192.0.2.53/32\n", cfgs[1].Contents)
}

func TestLoopbackValidation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		loopback api.SystemNetworkLoopback
		err      string
	}{
		{api.SystemNetworkLoopback{Name: "loopback", Addresses: []string{"10.255.0.0/24"}}, "loopback 0 address 0 '10.255.0.0/24' must be a /32 or /128"},
		{api.SystemNetworkLoopback{Name: "loopback", Addresses: []string{"127.0.0.2/32"}}, "loopback 0 address 0 '127.0.0.2/32' is reserved"},
		{api.SystemNetworkLoopback{Name: "loopback", Addresses: []string{"fe80::1/128"}}, "loopback 0 address 0 'fe80::1/128' is reserved"},
		{api.SystemNetworkLoopback{Name: "loopback", Addresses: []string{"10.255.0.1/32", "10.255.0.1/32"}}, "loopback 0 address 1 '10.255.0.1/32' is a duplicate"},
		{api.SystemNetworkLoopback{Name: "loopback", Addresses: []string{"10.255.0.1"}}, "loopback 0 address 0 invalid IP address '10.255.0.1', must provide a CIDR mask"},
		{api.SystemNetworkLoopback{Name: "loopback"}, "loopback 0 has no addresses"},
		{api.SystemNetworkLoopback{Addresses: []string{"10.255.0.1/32"}}, "loopback 0 has no name"},
		{api.SystemNetworkLoopback{Name: "lo", Addresses: []string{"10.255.0.1/32"}}, "loopback 0 name 'lo' is reserved for the loopback interface"},
		{api.SystemNetworkLoopback{Name: "loopback", Addresses: []string{"10.255.0.1/32"}, DNS: &api.SystemNetworkLoopbackDNS{Nameservers: []string{"ns1.example.org"}}}, "loopback 0 nameserver 0 'ns1.example.org' isn't an IP address"},
		{api.SystemNetworkLoopback{Name: "loopback", Addresses: []string{"10.255.0.1/32"}, DNS: &api.SystemNetworkLoopbackDNS{SearchDomains: []string{"example.org", ""}}}, "loopback 0 search domain 1 '' is invalid"},
		{api.SystemNetworkLoopback{Name: "loopback", Addresses: []string{"10.255.0.1/32"}, DNS: &api.SystemNetworkLoopbackDNS{SearchDomains: []string{"a b"}}}, "loopback 0 search domain 0 'a b' is invalid"},
	}

	for _, tt := range tests {
		cfg := api.SystemNetworkConfig{
			Interfaces: []api.SystemNetworkInterface{{Name: "uplink", Hwaddr: "AA:BB:CC:DD:EE:FF", Addresses: []string{"dhcp4"}}},
			Loopbacks:  []api.SystemNetworkLoopback{tt.loopback},
		}

		require.EqualError(t, ValidateNetworkConfiguration(context.TODO(), &cfg, false), tt.err)
	}

	// Loopback names share the namespace of the other interfaces.
	cfg := api.SystemNetworkConfig{
		Interfaces: []api.SystemNetworkInterface{{Name: "uplink", Hwaddr: "AA:BB:CC:DD:EE:FF", Addresses: []string{"dhcp4"}}},
		Loopbacks:  []api.SystemNetworkLoopback{{Name: "uplink", Addresses: []string{"10.255.0.1/32"}}},
	}

	require.EqualError(t, ValidateNetworkConfiguration(context.TODO(), &cfg, false), "duplicate interface/bond/vlan/wireguard/loopback/vrf/vxlan name: uplink")

	// An address can only be on one loopback.
	cfg = api.SystemNetworkConfig{
		Interfaces: []api.SystemNetworkInterface{{Name: "uplink", Hwaddr: "AA:BB:CC:DD:EE:FF", Addresses: []string{"dhcp4"}}},
		Loopbacks: []api.SystemNetworkLoopback{
			{Name: "loopback", Addresses: []string{"2001:db8::1/128"}},
			{Name: "anycast", Addresses: []string{"2001:DB8:0::1/128"}},
		},
	}

	require.EqualError(t, ValidateNetworkConfiguration(context.TODO(), &cfg, false), "loopback 1 address 0 '2001:DB8:0::1/128' is a duplicate")
}

func TestLoopbackDNS(t *testing.T) {
	t.Parallel()

	// Without DNS settings on a loopback, there is no systemd-resolved configuration.
	cfg := api.SystemNetworkConfig{
		DNS:       &api.SystemNetworkDNS{Nameservers: []string{"192.0.2.1"}, DNSOverTLS: true},
		Loopbacks: []api.SystemNetworkLoopback{{Name: "loopback", Addresses: []string{"10.255.0.11/32"}}},
	}

	require.Empty(t, generateResolvedConfiguration(cfg))

	// The DNS settings of all loopbacks apply globally, with DNS over TLS from the system DNS settings.
	cfg.Loopbacks = []api.SystemNetworkLoopback{
		{
			Name:      "loopback",
			Addresses: []string{"10.255.0.11/32"},
			DNS: &api.SystemNetworkLoopbackDNS{
				Nameservers:   []string{"2001:db8::53", "192.0.2.53"},
				SearchDomains: []string{"example.org"},
			},
		},
		{
			Name:      "anycast",
			Addresses: []string{"192.0.2.10/32"},
			DNS:       &api.SystemNetworkLoopbackDNS{SearchDomains: []string{"example.com"}},
		},
	}

	err := ValidateNetworkConfiguration(context.TODO(), &cfg, true)
	require.NoError(t, err)
	require.Equal(t, "[Resolve]\nDNS=2001:db8::53 192.0.2.53\nDomains=example.org example.com\nDNSOverTLS=yes\n", generateResolvedConfiguration(cfg))

	cfg.DNS = nil
	require.Equal(t, "[Resolve]\nDNS=2001:db8::53 192.0.2.53\nDomains=example.org example.com\n", generateResolvedConfiguration(cfg))

	// The loopback's own network file has no DNS settings.
	cfgs, err := generateNetworkFileContents(context.TODO(), cfg)
	require.NoError(t, err)
	require.Len(t, cfgs, 2)
	require.NotContains(t, cfgs[0].Contents, "DNS")
	require.NotContains(t, cfgs[0].Contents, "Domains")
}

func TestVRFConfig(t *testing.T) {
	t.Parallel()

	newCfg := func() api.SystemNetworkConfig {
		return api.SystemNetworkConfig{
			Interfaces: []api.SystemNetworkInterface{
				{Name: "mgmt", Hwaddr: "AA:BB:CC:DD:EE:01", Addresses: []string{"10.0.0.10/24"}, Roles: []string{"management", "cluster"}},
				{Name: "uplink0", Hwaddr: "AA:BB:CC:DD:EE:02", Addresses: []string{"10.1.0.0/31"}, VRF: "cust"},
			},
			VLANs: []api.SystemNetworkVLAN{{Name: "uplink1", Parent: "mgmt", ID: 10, Addresses: []string{"10.1.1.0/31"}, VRF: "cust"}},
			Loopbacks: []api.SystemNetworkLoopback{
				{Name: "loopback", Addresses: []string{"10.255.0.11/32"}},
				{Name: "cust-lo", Addresses: []string{"10.255.1.11/32", "2001:db8:c0::11/128"}, VRF: "cust"},
			},
			VRFs: []api.SystemNetworkVRF{{Name: "cust", Table: 100}},
		}
	}

	cfg := newCfg()
	require.NoError(t, ValidateNetworkConfiguration(context.TODO(), &cfg, false))

	netdevs, err := generateNetdevFileContents(cfg)
	require.NoError(t, err)

	netdevContents := map[string]string{}
	for _, netdev := range netdevs {
		netdevContents[netdev.Name] = netdev.Contents
	}

	require.Equal(t, "[NetDev]\nName=cust\nKind=vrf\n\n[VRF]\nTable=100\n", netdevContents["09-cust.netdev"])

	networks, err := generateNetworkFileContents(context.TODO(), cfg)
	require.NoError(t, err)

	contents := map[string]string{}
	for _, network := range networks {
		contents[network.Name] = network.Contents
	}

	require.Contains(t, contents["20-_vuplink0.network"], "[Network]\nVRF=cust\n")
	require.NotContains(t, contents["20-_vmgmt.network"], "VRF=")
	require.Contains(t, contents["22-uplink1.network"], "[Network]\nVRF=cust\n")
	require.NotContains(t, contents["24-loopback.network"], "VRF=")
	require.NotContains(t, contents["24-loopback.network"], "AddPrefixRoute=")
	require.Equal(t, "[Match]\nName=cust-lo\n\n[Link]\nRequiredForOnline=no\n\n[Network]\nLinkLocalAddressing=no\nConfigureWithoutCarrier=yes\nVRF=cust\n\n[Address]\nAddress=10.255.1.11/32\nAddPrefixRoute=no\n\n[Address]\nAddress=2001:db8:c0::11/128\nAddPrefixRoute=no\n", contents["24-cust-lo.network"])
	require.Equal(t, "[Match]\nName=cust\n\n[Link]\nRequiredForOnline=no\n\n[Network]\nLinkLocalAddressing=no\nConfigureWithoutCarrier=yes\n\n[Route]\nType=unreachable\nDestination=0.0.0.0/0\nTable=100\nMetric=4278198272\n\n[Route]\nType=unreachable\nDestination=::/0\nTable=100\nMetric=4278198272\n", contents["25-cust.network"])

	// Each VRF gets the unreachable routes in its own table.
	cfg.VRFs = append(cfg.VRFs, api.SystemNetworkVRF{Name: "other", Table: 200})
	require.NoError(t, ValidateNetworkConfiguration(context.TODO(), &cfg, false))

	networks, err = generateNetworkFileContents(context.TODO(), cfg)
	require.NoError(t, err)

	for _, network := range networks {
		if network.Name == "25-other.network" {
			require.Contains(t, network.Contents, "[Route]\nType=unreachable\nDestination=::/0\nTable=200\nMetric=4278198272\n")
		}
	}

	// A VRF is a separate address space, so a loopback in it can use an address of the default VRF.
	cfg = newCfg()
	cfg.Loopbacks[1].Addresses = []string{"10.255.0.11/32"}
	require.NoError(t, ValidateNetworkConfiguration(context.TODO(), &cfg, false))

	// Bad configurations.
	cfg = newCfg()
	cfg.Interfaces[1].VRF = "missing"
	require.EqualError(t, ValidateNetworkConfiguration(context.TODO(), &cfg, false), "interface 'uplink0' vrf 'missing' doesn't exist")

	cfg = newCfg()
	cfg.Loopbacks[1].VRF = "missing"
	require.EqualError(t, ValidateNetworkConfiguration(context.TODO(), &cfg, false), "loopback 'cust-lo' vrf 'missing' doesn't exist")

	cfg = newCfg()
	cfg.Interfaces[0].VRF = "cust"
	require.EqualError(t, ValidateNetworkConfiguration(context.TODO(), &cfg, false), "interface 'mgmt' with role 'management' cannot be in a vrf")

	cfg = newCfg()
	cfg.VRFs[0].Table = 254
	require.EqualError(t, ValidateNetworkConfiguration(context.TODO(), &cfg, false), "vrf 0 table 254 is reserved")

	cfg = newCfg()
	cfg.VRFs[0].Table = 0
	require.EqualError(t, ValidateNetworkConfiguration(context.TODO(), &cfg, false), "vrf 0 table 0 must be between 1 and 4294967295")

	cfg = newCfg()
	cfg.VRFs = append(cfg.VRFs, api.SystemNetworkVRF{Name: "other", Table: 100})
	require.EqualError(t, ValidateNetworkConfiguration(context.TODO(), &cfg, false), "vrf 1 table 100 is already used by another vrf")

	cfg = newCfg()
	cfg.VRFs[0].Name = "uplink0"
	require.EqualError(t, ValidateNetworkConfiguration(context.TODO(), &cfg, false), "duplicate interface/bond/vlan/wireguard/loopback/vrf/vxlan name: uplink0")

	cfg = newCfg()
	cfg.Loopbacks = append(cfg.Loopbacks, api.SystemNetworkLoopback{Name: "cust-lo2", Addresses: []string{"10.255.1.11/32"}, VRF: "cust"})
	require.EqualError(t, ValidateNetworkConfiguration(context.TODO(), &cfg, false), "loopback 2 address 0 '10.255.1.11/32' is a duplicate")
}

func TestVRFMembers(t *testing.T) {
	t.Parallel()

	newCfg := func() api.SystemNetworkConfig {
		return api.SystemNetworkConfig{
			Interfaces: []api.SystemNetworkInterface{
				{Name: "mgmt", Hwaddr: "AA:BB:CC:DD:EE:01", Addresses: []string{"10.0.0.10/24"}, Roles: []string{"management", "cluster"}},
			},
			Bonds: []api.SystemNetworkBond{{
				Name: "bond0", Mode: "active-backup", Members: []string{"AA:BB:CC:DD:EE:02", "AA:BB:CC:DD:EE:03"},
				Addresses: []string{"10.2.0.2/24"}, Roles: []string{"instances"}, VRF: "cust",
			}},
			VLANs: []api.SystemNetworkVLAN{{Name: "c100", Parent: "bond0", ID: 100, Addresses: []string{"10.2.1.2/24"}, VRF: "cust"}},
			Wireguard: []api.SystemNetworkWireguard{{
				Name: "wg0", PrivateKey: "aGVsbG8gd29ybGQgaGVsbG8gd29ybGQgaGVsbG8gd28=", Port: 51820, Addresses: []string{"10.3.0.2/24"}, VRF: "cust",
				Peers:  []api.SystemNetworkWireguardPeer{{PublicKey: "aGVsbG8gd29ybGQgaGVsbG8gd29ybGQgaGVsbG8gd28=", AllowedIPs: []string{"0.0.0.0/0"}, Endpoint: "10.0.0.1:51820"}},
				Routes: []api.SystemNetworkRoute{{To: "0.0.0.0/0", Via: "10.3.0.1"}, {To: "10.4.0.0/16", Via: "10.3.0.1"}},
			}},
			VRFs: []api.SystemNetworkVRF{{Name: "cust", Table: 100}},
		}
	}

	cfg := newCfg()
	require.NoError(t, ValidateNetworkConfiguration(context.TODO(), &cfg, false))

	netdevs, err := generateNetdevFileContents(cfg)
	require.NoError(t, err)

	netdevContents := map[string]string{}
	for _, netdev := range netdevs {
		netdevContents[netdev.Name] = netdev.Contents
	}

	// In a VRF, a WireGuard default route doesn't need the firewall mark.
	require.NotContains(t, netdevContents["13-wg0.netdev"], "FirewallMark=")

	networks, err := generateNetworkFileContents(context.TODO(), cfg)
	require.NoError(t, err)

	contents := map[string]string{}
	for _, network := range networks {
		contents[network.Name] = network.Contents
	}

	// The layer 3 device of the bond is in the VRF, the bond and its bridge aren't.
	require.Contains(t, contents["21-_vbond0.network"], "[Network]\nVRF=cust\n")
	require.NotContains(t, contents["21-bond0.network"], "VRF=")
	require.NotContains(t, contents["21-_bbond0.network"], "VRF=")
	require.Contains(t, contents["22-c100.network"], "[Network]\nVRF=cust\n")
	require.Contains(t, contents["21-_vbond0.network"], "VLAN=c100\n")

	// In a VRF, WireGuard routes go to the table of the VRF, without policy rules.
	require.Contains(t, contents["23-wg0.network"], "[Network]\nVRF=cust\n")
	require.Contains(t, contents["23-wg0.network"], "[Route]\nGateway=10.3.0.1\nDestination=0.0.0.0/0\n\n")
	require.Contains(t, contents["23-wg0.network"], "[Route]\nGateway=10.3.0.1\nDestination=10.4.0.0/16\n")
	require.NotContains(t, contents["23-wg0.network"], "Table=")
	require.NotContains(t, contents["23-wg0.network"], "[RoutingPolicyRule]")

	// Outside of a VRF, a WireGuard default route uses its own table and the firewall mark.
	cfg.Wireguard[0].VRF = ""
	require.NoError(t, ValidateNetworkConfiguration(context.TODO(), &cfg, false))

	netdevs, err = generateNetdevFileContents(cfg)
	require.NoError(t, err)

	for _, netdev := range netdevs {
		if netdev.Name == "13-wg0.netdev" {
			require.Contains(t, netdev.Contents, "FirewallMark=51820")
		}
	}

	networks, err = generateNetworkFileContents(context.TODO(), cfg)
	require.NoError(t, err)

	for _, network := range networks {
		if network.Name == "23-wg0.network" {
			require.NotContains(t, network.Contents, "VRF=")
			require.Contains(t, network.Contents, "Table=51820\n")
			require.Contains(t, network.Contents, "[RoutingPolicyRule]")
		}
	}

	// Bad configurations.
	cfg = newCfg()
	cfg.Bonds[0].Roles = []string{"management"}
	require.EqualError(t, ValidateNetworkConfiguration(context.TODO(), &cfg, false), "bond 'bond0' with role 'management' cannot be in a vrf")

	cfg = newCfg()
	cfg.Bonds[0].VRF = "missing"
	require.EqualError(t, ValidateNetworkConfiguration(context.TODO(), &cfg, false), "bond 'bond0' vrf 'missing' doesn't exist")

	cfg = newCfg()
	cfg.Wireguard[0].VRF = "missing"
	require.EqualError(t, ValidateNetworkConfiguration(context.TODO(), &cfg, false), "wireguard 'wg0' vrf 'missing' doesn't exist")

	cfg = newCfg()
	cfg.Wireguard[0].Roles = []string{"cluster"}
	require.EqualError(t, ValidateNetworkConfiguration(context.TODO(), &cfg, false), "wireguard 'wg0' with role 'cluster' cannot be in a vrf")
}

func TestVXLANConfig(t *testing.T) {
	t.Parallel()

	newCfg := func() api.SystemNetworkConfig {
		return api.SystemNetworkConfig{
			Interfaces: []api.SystemNetworkInterface{
				{Name: "mgmt", Hwaddr: "AA:BB:CC:DD:EE:01", Addresses: []string{"10.0.0.10/24"}, Roles: []string{"management", "cluster"}},
				{Name: "uplink0", Hwaddr: "AA:BB:CC:DD:EE:02", Addresses: []string{"10.1.1.1/31"}, VRF: "cust"},
			},
			Loopbacks: []api.SystemNetworkLoopback{
				{Name: "lo0", Addresses: []string{"10.255.0.11/32"}},
				{Name: "cust-lo", Addresses: []string{"10.255.1.11/32"}, VRF: "cust"},
			},
			VRFs: []api.SystemNetworkVRF{{Name: "cust", Table: 100}},
			VTEP: &api.SystemNetworkVTEP{Bridge: "evpn", Local: "10.255.0.11", MTU: 1450, FirewallSources: []string{"10.255.0.0/24"}},
			VXLANs: []api.SystemNetworkVXLAN{
				{Name: "blue", VNI: 10100, VLAN: 100},
				{Name: "red", VNI: 20200, VLAN: 200, FirewallSources: []string{"10.255.0.12"}},
			},
		}
	}

	cfg := newCfg()
	require.NoError(t, ValidateNetworkConfiguration(context.TODO(), &cfg, false))
	require.Equal(t, "evpn", cfg.VXLANBridge())
	require.Equal(t, 4789, cfg.VXLANPort())

	// Only VXLANs without their own firewall sources take the VTEP's.
	vxlans := cfg.EffectiveVXLANs()
	require.Equal(t, []string{"10.255.0.0/24"}, vxlans[0].FirewallSources)
	require.Equal(t, []string{"10.255.0.12"}, vxlans[1].FirewallSources)
	require.Empty(t, cfg.VXLANs[0].FirewallSources)

	netdevs, err := generateNetdevFileContents(cfg)
	require.NoError(t, err)

	contents := map[string]string{}
	for _, netdev := range netdevs {
		contents[netdev.Name] = netdev.Contents
	}

	// One VLAN-aware bridge without a default PVID and one VXLAN device without a fixed VNI, none per VXLAN.
	require.Equal(t, "[NetDev]\nName=evpn\nKind=bridge\nMTUBytes=1450\n\n[Bridge]\nVLANFiltering=true\nDefaultPVID=none\n", contents["12-evpn.netdev"])
	require.Equal(t, "[NetDev]\nName=_xevpn\nKind=vxlan\nMTUBytes=1450\n\n[VXLAN]\nLocal=10.255.0.11\nDestinationPort=4789\nExternal=yes\nIndependent=yes\nMacLearning=no\n", contents["12-_xevpn.netdev"])
	require.NotContains(t, contents, "12-blue.netdev")
	require.NotContains(t, contents, "12-_xblue.netdev")
	require.Contains(t, contents["10-mgmt.netdev"], "VLANFiltering=true")

	networks, err := generateNetworkFileContents(context.TODO(), cfg)
	require.NoError(t, err)

	contents = map[string]string{}
	for _, network := range networks {
		contents[network.Name] = network.Contents
	}

	require.Equal(t, "[Match]\nName=evpn\n\n[Link]\nRequiredForOnline=no\n\n[Network]\nLinkLocalAddressing=no\nConfigureWithoutCarrier=yes\n", contents["26-evpn.network"])
	require.Equal(t, "[Match]\nName=_xevpn\n\n[Link]\nRequiredForOnline=no\n\n[Network]\nBridge=evpn\nLinkLocalAddressing=no\nConfigureWithoutCarrier=yes\n\n[Bridge]\nLearning=yes\nVLANTunnel=yes\n", contents["26-_xevpn.network"])
	require.NotContains(t, contents, "26-blue.network")

	// Another port.
	cfg = newCfg()
	cfg.VTEP.Port = 4790
	netdevs, err = generateNetdevFileContents(cfg)
	require.NoError(t, err)

	portContents := ""

	for _, netdev := range netdevs {
		if netdev.Name == "12-_xevpn.netdev" {
			portContents = netdev.Contents
		}
	}

	require.Contains(t, portContents, "\nDestinationPort=4790\n")

	// A VTEP without VXLANs creates nothing.
	cfg = newCfg()
	cfg.VXLANs = nil
	require.NoError(t, ValidateNetworkConfiguration(context.TODO(), &cfg, false))
	require.Empty(t, cfg.VXLANBridge())

	// Bad configurations.
	tests := []struct {
		change func(*api.SystemNetworkConfig)
		err    string
	}{
		{func(c *api.SystemNetworkConfig) { c.VTEP = nil }, "vxlans need a vtep with a local address"},
		{func(c *api.SystemNetworkConfig) { c.VTEP.Local = "" }, "vxlans need a vtep with a local address"},
		{func(c *api.SystemNetworkConfig) { c.VTEP.Bridge = "" }, "vxlans need a vtep with a bridge"},
		{func(c *api.SystemNetworkConfig) { c.VTEP.Local = "10.255.1.11" }, "vtep local address '10.255.1.11' isn't a static address of the host outside of a vrf"},
		{func(c *api.SystemNetworkConfig) { c.VTEP.Port = 70000 }, "vtep port 70000 out of range"},
		{func(c *api.SystemNetworkConfig) { c.VTEP.FirewallSources = []string{"10.255.0.0/33"} }, "vtep invalid firewall source '10.255.0.0/33'"},
		{func(c *api.SystemNetworkConfig) { c.VTEP.Bridge = "mgmt" }, "duplicate interface/bond/vlan/wireguard/loopback/vrf/vxlan name: mgmt"},
		{func(c *api.SystemNetworkConfig) { c.VTEP.Bridge = "blue" }, "duplicate interface/bond/vlan/wireguard/loopback/vrf/vxlan name: blue"},
		{func(c *api.SystemNetworkConfig) { c.VXLANs[0].VNI = 0 }, "vxlan 0 vni 0 must be between 1 and 16777215"},
		{func(c *api.SystemNetworkConfig) { c.VXLANs[0].VNI = 16777216 }, "vxlan 0 vni 16777216 must be between 1 and 16777215"},
		{func(c *api.SystemNetworkConfig) { c.VXLANs[1].VNI = 10100 }, "vxlan 1 vni 10100 is already used by another vxlan"},
		{func(c *api.SystemNetworkConfig) { c.VXLANs[1].VLAN = 0 }, "vxlan 1 vlan 0 must be between 1 and 4094"},
		{func(c *api.SystemNetworkConfig) { c.VXLANs[1].VLAN = 4095 }, "vxlan 1 vlan 4095 must be between 1 and 4094"},
		{func(c *api.SystemNetworkConfig) { c.VXLANs[1].VLAN = 100 }, "vxlan 1 vlan 100 is already used by another vxlan"},
		{func(c *api.SystemNetworkConfig) { c.VXLANs[0].Name = "mgmt" }, "duplicate interface/bond/vlan/wireguard/loopback/vrf/vxlan name: mgmt"},
		{func(c *api.SystemNetworkConfig) { c.VXLANs[0].FirewallSources = []string{"10.255.0.0/33"} }, "vxlan 0 invalid firewall source '10.255.0.0/33'"},
	}

	for _, test := range tests {
		cfg := newCfg()
		test.change(&cfg)
		require.EqualError(t, ValidateNetworkConfiguration(context.TODO(), &cfg, false), test.err)
	}
}

func TestVXLANUnderlayConfig(t *testing.T) {
	t.Parallel()

	newCfg := func() api.SystemNetworkConfig {
		return api.SystemNetworkConfig{
			Interfaces: []api.SystemNetworkInterface{
				{Name: "mgmt", Hwaddr: "AA:BB:CC:DD:EE:01", Addresses: []string{"10.0.0.10/24"}, Roles: []string{"management", "cluster"}},
				{Name: "uplink0", Hwaddr: "AA:BB:CC:DD:EE:02", Addresses: []string{"10.1.0.10/24"}, Roles: []string{"underlay"}},
			},
			Loopbacks: []api.SystemNetworkLoopback{{Name: "lo0", Addresses: []string{"10.255.0.11/32"}}},
			VRFs:      []api.SystemNetworkVRF{{Name: "cust", Table: 100}},
			VTEP:      &api.SystemNetworkVTEP{Bridge: "evpn", Local: "10.255.0.11"},
			VXLANs:    []api.SystemNetworkVXLAN{{Name: "blue", VNI: 10100, VLAN: 100}},
		}
	}

	cfg := newCfg()
	require.NoError(t, ValidateNetworkConfiguration(context.TODO(), &cfg, false))

	cfg = newCfg()
	cfg.VTEP.Local = "10.1.0.10"
	require.NoError(t, ValidateNetworkConfiguration(context.TODO(), &cfg, false))

	// Without underlay interfaces, any static address outside of a VRF can be used.
	cfg = newCfg()
	cfg.Interfaces[1].Roles = nil
	cfg.VTEP.Local = "10.0.0.10"
	require.NoError(t, ValidateNetworkConfiguration(context.TODO(), &cfg, false))

	// Bad configurations.
	cfg = newCfg()
	cfg.VTEP.Local = "10.0.0.10"
	require.EqualError(t, ValidateNetworkConfiguration(context.TODO(), &cfg, false), "vtep local address '10.0.0.10' isn't on an underlay interface or the loopback")

	cfg = newCfg()
	cfg.Interfaces[1].VRF = "cust"
	require.EqualError(t, ValidateNetworkConfiguration(context.TODO(), &cfg, false), "interface 'uplink0' with role 'underlay' cannot be in a vrf")
}

func TestNetworkdConfigGeneration(t *testing.T) {
	t.Parallel()

	require.Empty(t, generateNetworkdConfiguration(&api.SystemNetworkConfig{}))
	require.Equal(t, "[Network]\nIPv4Forwarding=yes\nIPv6Forwarding=yes\n", generateNetworkdConfiguration(&api.SystemNetworkConfig{Routing: true}))
}
