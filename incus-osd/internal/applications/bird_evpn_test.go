package applications

import (
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lxc/incus-os/incus-osd/api"
)

func birdEVPNTestConfig() (*api.SystemNetworkConfig, *api.ApplicationBirdEVPN) {
	netCfg := &api.SystemNetworkConfig{
		VTEP: &api.SystemNetworkVTEP{Bridge: "evpn", Local: "10.214.214.15", FirewallSources: []string{"10.214.214.16", "10.255.21.0/24"}},
		VXLANs: []api.SystemNetworkVXLAN{
			{Name: "blue", VNI: 10100, VLAN: 100},
			{Name: "red", VNI: 20200, VLAN: 200},
			{Name: "blue5", VNI: 10500, VLAN: 105},
		},
	}

	evpn := &api.ApplicationBirdEVPN{
		ASN:            4200000105,
		RouteTargetASN: 65000,
		Peers: []api.ApplicationBirdEVPNPeer{
			{Name: "hv6", Address: "10.214.214.16", ASN: 4200000106},
			{Name: "aeos-1", Address: "10.214.214.21", ASN: 65021},
		},
		RouteTargets: []api.ApplicationBirdEVPNRouteTarget{
			{VXLAN: "red", RouteTarget: "65001:200"},
		},
		BFD:          true,
		ReceiveLimit: 20000,
	}

	return netCfg, evpn
}

func TestBirdEVPNConfig(t *testing.T) {
	t.Parallel()

	netCfg, evpn := birdEVPNTestConfig()

	prelude, cfg, err := birdEVPNConfig(netCfg, evpn)
	require.NoError(t, err)

	// Keep a copy for "bird -p" when asked to.
	path := os.Getenv("BIRD_EVPN_DUMP")
	if path != "" {
		full, err := birdFullConfig("", netCfg, evpn)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(path, []byte(full), 0o600))
	}

	// The prelude has what the raw configuration may use: the table, the import filter and the channel template.
	require.Regexp(t, `^# ---- BGP EVPN templates.*\nevpn table incusos_evpn;\n`, prelude)
	require.True(t, strings.HasSuffix(prelude, birdEVPNPreludeEnd))
	require.Contains(t, prelude, "filter incusos_evpn_in {\n")
	require.Contains(t, prelude, `template bgp incusos_evpn_channel {
  evpn {
    table incusos_evpn;
    import filter incusos_evpn_in;
    receive limit 20000 action block;
`)
	require.Contains(t, prelude, "    next hop address 10.214.214.15;\n")
	require.Contains(t, prelude, "    gateway recursive;\n")
	require.NotContains(t, prelude, "\nprotocol ")
	require.NotContains(t, cfg, "evpn table")

	// One bridge protocol with VLAN filtering for the VTEP's bridge, none per VXLAN.
	require.Contains(t, cfg, "eth table incusos_eth_evpn;\nprotocol bridge incusos_br_evpn {\n")
	require.Contains(t, cfg, `    import filter { if ifname = "_xevpn" then reject; accept; };`)
	require.Contains(t, cfg, "  bridge device \"evpn\";\n  vlan filtering yes;\n}\n")
	require.NotContains(t, cfg, "incusos_br_blue")
	require.NotContains(t, cfg, "incusos_eth_blue")

	// An EVPN instance per VXLAN on the shared table and VXLAN device, its VLAN mapped to its VNI, with automatic and
	// set route targets.
	require.Contains(t, cfg, `protocol evpn incusos_evpn_blue {
  eth { table incusos_eth_evpn; };
  evpn { table incusos_evpn; };
  rd 10.214.214.15:10100;
  route target (rt, 65000, 10100);
  encapsulation vxlan { tunnel device "_xevpn"; router address 10.214.214.15; };
  vlan 0 { vid 100; vni 10100; };
}
`)
	require.Contains(t, cfg, "  rd 10.214.214.15:20200;\n  route target (rt, 65001, 200);\n")
	require.Contains(t, cfg, "  vlan 0 { vid 200; vni 20200; };\n")
	require.Contains(t, cfg, "  vlan 0 { vid 105; vni 10500; };\n")
	require.NotContains(t, cfg, "\n  vni ")

	// The tunnel endpoints are the firewall sources.
	require.Contains(t, prelude, "  return a ~ 10.214.214.16/32 || a ~ 10.255.21.0/24;\n")
	require.Contains(t, prelude, "  if !incusos_is_vtep(bgp_next_hop) then reject;\n")

	// The multihop sessions of the peers get their EVPN channel from the channel template.
	require.Contains(t, cfg, "template bgp incusos_evpn_peer from incusos_evpn_channel {\n  local 10.214.214.15 as 4200000105;\n  multihop;\n  bfd on;\n}\n")
	require.Contains(t, cfg, "protocol bgp incusos_evpn_hv6 from incusos_evpn_peer { neighbor 10.214.214.16 as 4200000106; }\n")
	require.Contains(t, cfg, "protocol bgp incusos_evpn_aeos_1 from incusos_evpn_peer { neighbor 10.214.214.21 as 65021; }\n")

	// Without peers, EVPN only runs on the sessions of the raw configuration.
	evpn.Peers = nil
	_, cfg, err = birdEVPNConfig(netCfg, evpn)
	require.NoError(t, err)
	require.Contains(t, cfg, "template bgp incusos_evpn_peer from incusos_evpn_channel {\n")
	require.NotContains(t, cfg, "protocol bgp")

	// Without evpn settings, nothing is generated.
	prelude, cfg, err = birdEVPNConfig(netCfg, nil)
	require.NoError(t, err)
	require.Empty(t, prelude)
	require.Empty(t, cfg)
}

func TestBirdFullConfig(t *testing.T) {
	t.Parallel()

	netCfg, evpn := birdEVPNTestConfig()

	// The prelude comes first, then the raw configuration, which can use it, then the rest of the generated part.
	raw := "router id 10.0.0.1;\nprotocol device { }\ntemplate bgp fabric from incusos_evpn_channel { ipv4; ipv6; }\n"
	full, err := birdFullConfig(raw, netCfg, evpn)
	require.NoError(t, err)
	require.Regexp(t, `^# ---- BGP EVPN templates`, full)
	require.Contains(t, full, birdEVPNPreludeEnd+"\nrouter id 10.0.0.1;\nprotocol device { }\n")
	require.Regexp(t, `template bgp fabric from incusos_evpn_channel \{ ipv4; ipv6; \}\n\n# ---- BGP EVPN, generated`, full)
	require.Equal(t, raw, birdRawConfig(birdGenerators, full))

	// Without a raw configuration, a minimal one carries the EVPN part.
	full, err = birdFullConfig("", netCfg, evpn)
	require.NoError(t, err)
	require.Contains(t, full, "router id 10.214.214.15;\nprotocol device { }\n")
	require.Empty(t, birdRawConfig(birdGenerators, full))

	// Without EVPN, the raw configuration is used as is.
	full, err = birdFullConfig("router id 10.0.0.1;\n", netCfg, nil)
	require.NoError(t, err)
	require.Equal(t, "router id 10.0.0.1;\n", full)
}

func TestBirdEVPNConfigErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		change func(*api.SystemNetworkConfig, *api.ApplicationBirdEVPN)
		err    string
	}{
		{"no asn", func(_ *api.SystemNetworkConfig, e *api.ApplicationBirdEVPN) { e.ASN = 0 }, "evpn needs an asn"},
		{"no vxlans", func(n *api.SystemNetworkConfig, _ *api.ApplicationBirdEVPN) { n.VXLANs = nil }, "evpn needs vxlans in the network configuration"},
		{"no vtep", func(n *api.SystemNetworkConfig, _ *api.ApplicationBirdEVPN) { n.VTEP = nil }, "evpn needs a vtep with a local address and a bridge"},
		{"no vtep bridge", func(n *api.SystemNetworkConfig, _ *api.ApplicationBirdEVPN) { n.VTEP.Bridge = "" }, "evpn needs a vtep with a local address and a bridge"},
		{"ipv6 vtep", func(n *api.SystemNetworkConfig, _ *api.ApplicationBirdEVPN) { n.VTEP.Local = "fd00::15" }, `evpn needs an IPv4 vtep address, not "fd00::15"`},
		{"route target for unknown vxlan", func(_ *api.SystemNetworkConfig, e *api.ApplicationBirdEVPN) { e.RouteTargets[0].VXLAN = "nope" }, `evpn route target for vxlan "nope": the vxlan doesn't exist`},
		{"route target set twice", func(_ *api.SystemNetworkConfig, e *api.ApplicationBirdEVPN) {
			e.RouteTargets = append(e.RouteTargets, api.ApplicationBirdEVPNRouteTarget{VXLAN: "red", RouteTarget: "65001:201"})
		}, `evpn route target for vxlan "red": set more than once`},
		{"vni used twice", func(n *api.SystemNetworkConfig, _ *api.ApplicationBirdEVPN) {
			n.VXLANs[1].VNI = 10100
		}, "vxlan red: vni 10100 is already used by vxlan blue"},
		{"vni too large for the rd", func(n *api.SystemNetworkConfig, _ *api.ApplicationBirdEVPN) { n.VXLANs[1].VNI = 70000 }, "vxlan red: vni 70000 doesn't fit the route distinguisher <vtep>:<vni>, use a vni up to 65535"},
		{"number too large for a 4 byte rt asn", func(_ *api.SystemNetworkConfig, e *api.ApplicationBirdEVPN) {
			e.RouteTargets[0].RouteTarget = "4200000000:70000"
		}, `evpn route target for vxlan "red": route target "4200000000:70000" has an invalid number`},
		{"bad route target", func(_ *api.SystemNetworkConfig, e *api.ApplicationBirdEVPN) { e.RouteTargets[0].RouteTarget = "65001" }, `evpn route target for vxlan "red": route target "65001" isn't <asn>:<number>`},
		{"peer without name", func(_ *api.SystemNetworkConfig, e *api.ApplicationBirdEVPN) { e.Peers[0].Name = "" }, "evpn peer without a name"},
		{"peer name twice", func(_ *api.SystemNetworkConfig, e *api.ApplicationBirdEVPN) { e.Peers[1].Name = "hv6" }, `evpn peer "hv6": the name is already used`},
		{"peer address", func(_ *api.SystemNetworkConfig, e *api.ApplicationBirdEVPN) { e.Peers[0].Address = "hv6" }, `evpn peer "hv6": invalid address "hv6"`},
		{"peer asn", func(_ *api.SystemNetworkConfig, e *api.ApplicationBirdEVPN) { e.Peers[0].ASN = 0 }, `evpn peer "hv6" needs an asn`},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			netCfg, evpn := birdEVPNTestConfig()
			test.change(netCfg, evpn)

			_, _, err := birdEVPNConfig(netCfg, evpn)
			require.EqualError(t, err, test.err)
		})
	}
}

func TestChangedBirdEVPNProtocols(t *testing.T) {
	t.Parallel()

	netCfg, evpn := birdEVPNTestConfig()

	oldCfg, err := birdFullConfig("router id 10.0.0.1;\n", netCfg, evpn)
	require.NoError(t, err)

	require.Equal(t, []string{"incusos_evpn_blue", "incusos_evpn_blue5", "incusos_evpn_red"}, slices.Sorted(maps.Keys(birdEVPNProtocols(oldCfg))))
	require.Empty(t, changedBirdEVPNProtocols(oldCfg, oldCfg))

	// A new route target on red, a new VXLAN green and a new peer: only red changed.
	evpn.RouteTargets = nil
	evpn.Peers = append(evpn.Peers, api.ApplicationBirdEVPNPeer{Name: "hv7", Address: "10.214.214.17", ASN: 4200000107})
	netCfg.VXLANs = append(netCfg.VXLANs, api.SystemNetworkVXLAN{Name: "green", VNI: 10300})

	newCfg, err := birdFullConfig("router id 10.0.0.1;\n", netCfg, evpn)
	require.NoError(t, err)
	require.Equal(t, []string{"incusos_evpn_red"}, changedBirdEVPNProtocols(oldCfg, newCfg))

	// Nothing to restart without an earlier generated configuration.
	require.Empty(t, changedBirdEVPNProtocols("", newCfg))
}
