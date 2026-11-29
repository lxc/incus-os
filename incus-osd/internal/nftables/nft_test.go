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
