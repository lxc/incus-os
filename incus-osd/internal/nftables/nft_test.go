package nftables

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lxc/incus-os/incus-osd/api"
)

func TestVRFRules(t *testing.T) {
	t.Parallel()

	firewallRules := []api.SystemNetworkFirewallRule{{Action: "accept", Protocol: "tcp", Port: 22}, {Action: "drop"}}
	cfg := &api.SystemNetworkConfig{
		Interfaces: []api.SystemNetworkInterface{
			{Name: "mgmt", FirewallRules: firewallRules},
			{Name: "uplink0", VRF: "cust", FirewallRules: firewallRules},
		},
		Bonds:     []api.SystemNetworkBond{{Name: "bond0", VRF: "cust", FirewallRules: firewallRules}},
		VLANs:     []api.SystemNetworkVLAN{{Name: "c100", Parent: "bond0", VRF: "cust"}},
		Wireguard: []api.SystemNetworkWireguard{{Name: "wg0", VRF: "cust", FirewallRules: firewallRules}},
		VRFs:      []api.SystemNetworkVRF{{Name: "cust", Table: 100}},
	}

	// Traffic routed between two members is dropped by their input interface, and in a VRF by their slave
	// input interface.
	require.Equal(t, [][]string{
		{"iifname", "{_vmgmt,_vuplink0,_vbond0,c100,wg0}", "oifname", "{_vmgmt,_vuplink0,_vbond0,c100,wg0}", "drop"},
		{"meta", "sdifname", "{_vmgmt,_vuplink0,_vbond0,c100,wg0}", "oifname", "{_vmgmt,_vuplink0,_vbond0,c100,wg0}", "drop"},
	}, forwardRules(cfg))

	rules, err := inputRules(cfg, false)
	require.NoError(t, err)

	// The rules of a VRF member also match on the VRF device as the input interface.
	matches := map[string]int{}

	for _, rule := range rules {
		require.Contains(t, []string{"accept", "drop"}, rule[len(rule)-1])

		if rule[0] == "iifname" && rule[2] == "meta" {
			require.Equal(t, "cust", rule[1])
			matches["cust/"+rule[4]]++
		} else {
			matches[rule[1]]++
		}
	}

	// 5 baseline rules and 2 user rules per match.
	require.Equal(t, map[string]int{
		"_vmgmt": 7, "_vuplink0": 7, "cust/_vuplink0": 7, "_vbond0": 7, "cust/_vbond0": 7, "wg0": 7, "cust/wg0": 7,
	}, matches)

	require.Contains(t, rules, []string{"iifname", "cust", "meta", "sdifname", "_vbond0", "tcp", "dport", "22", "accept"})
	require.Contains(t, rules, []string{"iifname", "cust", "meta", "sdifname", "wg0", "drop"})
	require.Contains(t, rules, []string{"iifname", "_vmgmt", "drop"})
	require.NotContains(t, rules, []string{"iifname", "cust", "meta", "sdifname", "_vmgmt", "drop"})

	// Without VRFs, there is no rule for the slave input interface.
	cfg = &api.SystemNetworkConfig{Interfaces: []api.SystemNetworkInterface{{Name: "mgmt"}}}
	require.Equal(t, [][]string{{"iifname", "{_vmgmt}", "oifname", "{_vmgmt}", "drop"}}, forwardRules(cfg))

	rules, err = inputRules(cfg, false)
	require.NoError(t, err)
	require.Empty(t, rules)
}

func TestBIRDRules(t *testing.T) {
	t.Parallel()

	cfg := &api.SystemNetworkConfig{
		Interfaces: []api.SystemNetworkInterface{{Name: "mgmt", FirewallRules: []api.SystemNetworkFirewallRule{{Action: "drop"}}}},
	}

	// Without BIRD, BGP isn't accepted.
	rules, err := inputRules(cfg, false)
	require.NoError(t, err)
	require.Len(t, rules, 6)
	require.NotContains(t, rules, []string{"iifname", "_vmgmt", "tcp", "dport", "179", "accept"})

	// With BIRD, BGP and BFD are accepted before the user rules.
	rules, err = inputRules(cfg, true)
	require.NoError(t, err)
	require.Len(t, rules, 8)
	require.Equal(t, []string{"iifname", "_vmgmt", "tcp", "dport", "179", "accept"}, rules[5])
	require.Equal(t, []string{"iifname", "_vmgmt", "drop"}, rules[7])
}

func TestVXLANRules(t *testing.T) {
	t.Parallel()

	cfg := &api.SystemNetworkConfig{
		Interfaces: []api.SystemNetworkInterface{
			{Name: "mgmt", Roles: []string{"management"}},
			{Name: "uplink0", Roles: []string{"underlay"}},
		},
		VLANs: []api.SystemNetworkVLAN{{Name: "ul100", Roles: []string{"underlay", "storage"}}},
		VTEP:  &api.SystemNetworkVTEP{Bridge: "evpn", Local: "10.255.0.11", Port: 4790, FirewallSources: []string{"10.255.0.0/24", "10.255.0.12", "fd00::1"}},
		VXLANs: []api.SystemNetworkVXLAN{
			{Name: "blue", VNI: 10500, VLAN: 100},
			{Name: "red", VNI: 10600, VLAN: 200, FirewallSources: []string{"10.255.0.12"}},
			{Name: "v6only", VNI: 10700, VLAN: 300, FirewallSources: []string{"fd00::1"}},
		},
	}

	// All VNIs share the VTEP's address and port; a VXLAN without a source of the VTEP's family accepts nothing.
	require.Equal(t, [][]string{
		{"udp", "dport", "4790", "iifname", "!=", "{_vuplink0,ul100}", "counter", "drop"},
		{"meta", "nfproto", "ipv6", "exthdr", "frag", "exists", "udp", "dport", "4790", "counter", "drop"},
		{"ip", "daddr", "10.255.0.11", "udp", "dport", "4790", "@th,96,24", "10500", "ip", "saddr", "!=", "{10.255.0.0/24}", "counter", "drop"},
		{"ip", "daddr", "10.255.0.11", "udp", "dport", "4790", "@th,96,24", "10600", "ip", "saddr", "!=", "{10.255.0.12/32}", "counter", "drop"},
		{"ip", "daddr", "10.255.0.11", "udp", "dport", "4790", "@th,96,24", "10700", "counter", "drop"},
		{"ip", "daddr", "10.255.0.11", "udp", "dport", "4790", "@th,96,24", "!=", "{10500,10600,10700}", "counter", "drop"},
	}, vxlanRules(cfg))

	// The default port.
	cfg.VTEP.Port = 0
	require.Equal(t, []string{"udp", "dport", "4789", "iifname", "!=", "{_vuplink0,ul100}", "counter", "drop"}, vxlanRules(cfg)[0])

	// Without underlay interfaces, there are no rules.
	cfg.Interfaces[1].Roles = nil
	cfg.VLANs[0].Roles = nil
	require.Nil(t, vxlanRules(cfg))
}

func TestSourcePrefixes(t *testing.T) {
	t.Parallel()

	require.Equal(t, []string{"10.0.0.0/16", "192.0.2.1/32"}, sourcePrefixes([]string{"10.0.1.0/24", "10.0.0.0/16", "192.0.2.1", "192.0.2.1/32", "fd00::/64"}, false))
	require.Equal(t, []string{"fd00::/64"}, sourcePrefixes([]string{"10.0.1.0/24", "fd00::/64", "fd00::5"}, true))
}

func TestVXLANRulesIncus(t *testing.T) {
	t.Parallel()

	// VXLANs managed by Incus: the VTEP's port and sources, no VNI list.
	cfg := &api.SystemNetworkConfig{
		Interfaces: []api.SystemNetworkInterface{{Name: "uplink0", Roles: []string{"underlay"}}},
		VTEP:       &api.SystemNetworkVTEP{Local: "10.255.0.11", FirewallSources: []string{"10.255.0.0/24"}},
	}

	require.Equal(t, [][]string{
		{"udp", "dport", "4789", "iifname", "!=", "{_vuplink0}", "counter", "drop"},
		{"meta", "nfproto", "ipv6", "exthdr", "frag", "exists", "udp", "dport", "4789", "counter", "drop"},
		{"ip", "daddr", "10.255.0.11", "udp", "dport", "4789", "ip", "saddr", "!=", "{10.255.0.0/24}", "counter", "drop"},
	}, vxlanRules(cfg))

	// Without a VTEP address, no rules.
	cfg.VTEP.Local = ""
	require.Nil(t, vxlanRules(cfg))
}
