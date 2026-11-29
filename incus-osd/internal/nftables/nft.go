package nftables

import (
	"context"
	"fmt"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/lxc/incus/v7/shared/subprocess"

	"github.com/lxc/incus-os/incus-osd/api"
)

// SetupChains creates the initial system-wide chains.
func SetupChains(ctx context.Context) error {
	// Ensure we have an inet table.
	_, err := subprocess.RunCommandContext(ctx, "nft", "add", "table", "inet", "incus-osd")
	if err != nil {
		return err
	}

	// Ensure we have an input filtering chain.
	_, err = subprocess.RunCommandContext(ctx, "nft", "add", "chain", "inet", "incus-osd", "input", "{ type filter hook input priority 0 ; policy accept ; }")
	if err != nil {
		return err
	}

	// Ensure we have a forward filtering chain.
	_, err = subprocess.RunCommandContext(ctx, "nft", "add", "chain", "inet", "incus-osd", "forward", "{ type filter hook forward priority 0 ; policy accept ; }")
	if err != nil {
		return err
	}

	// Ensure we have a bridge table.
	_, err = subprocess.RunCommandContext(ctx, "nft", "add", "table", "bridge", "incus-osd")
	if err != nil {
		return err
	}

	// Ensure we have a MAC filtering chain.
	_, err = subprocess.RunCommandContext(ctx, "nft", "add", "chain", "bridge", "incus-osd", "mac-filters", "{ type filter hook postrouting priority 0 ; policy accept ; }")
	if err != nil {
		return err
	}

	// Ensure we have a conntrack bypass chain (hooked ahead of nf_conntrack_bridge at -200).
	_, err = subprocess.RunCommandContext(ctx, "nft", "add", "chain", "bridge", "incus-osd", "conntrack-bypass", "{ type filter hook prerouting priority -300 ; policy accept ; }")
	if err != nil {
		return err
	}

	return nil
}

// ApplyNotrackFilters excludes traffic entering the managed bridges from bridge conntrack.
// When nf_conntrack_bridge is active (loaded by Incus for bridge NIC ACLs), traffic already tracked and
// NATed at the IP layer would otherwise be re-tracked with its post-NAT tuple on entering the bridge
// through the host-side veth, then dropped on conntrack insertion clash at bridge postrouting.
// Similarly, inbound traffic entering through the physical port would get confirmed at bridge
// postrouting with its pre-NAT tuple, preventing the IP layer from ever applying DNAT (forwards).
func ApplyNotrackFilters(ctx context.Context, networkCfg *api.SystemNetworkConfig) error {
	// Make sure we have the expected chains.
	err := SetupChains(ctx)
	if err != nil {
		return err
	}

	// Empty the chain.
	_, err = subprocess.RunCommandContext(ctx, "nft", "flush", "chain", "bridge", "incus-osd", "conntrack-bypass")
	if err != nil {
		return err
	}

	// Get the list of bridge ports (bridge-side veth and outside-facing device) for the managed bridges.
	ifaces := []string{}

	for _, iface := range networkCfg.Interfaces {
		if iface.Hwaddr == "" {
			continue
		}

		strippedHwaddr := strings.ToLower(strings.ReplaceAll(iface.Hwaddr, ":", ""))
		ifaces = append(ifaces, "_i"+strippedHwaddr, "_p"+strippedHwaddr)
	}

	for _, iface := range networkCfg.Bonds {
		hwaddr := iface.Hwaddr
		if hwaddr == "" && len(iface.Members) > 0 {
			hwaddr = iface.Members[0]
		}

		if hwaddr == "" {
			continue
		}

		ifaces = append(ifaces, "_i"+strings.ToLower(strings.ReplaceAll(hwaddr, ":", "")), "_b"+iface.Name)
	}

	if len(ifaces) == 0 {
		return nil
	}

	// Disable connection tracking for traffic entering the bridge.
	set := "{" + strings.Join(ifaces, ",") + "}"

	_, err = subprocess.RunCommandContext(ctx, "nft", "add", "rule", "bridge", "incus-osd", "conntrack-bypass", "iifname", set, "notrack")
	if err != nil {
		return err
	}

	return nil
}

// ApplyHwaddrFilters ensures that all interfaces with the StrictHwaddr flag set get a suitable MAC filter in place.
func ApplyHwaddrFilters(ctx context.Context, networkCfg *api.SystemNetworkConfig) error {
	// Make sure we have the expected chains.
	err := SetupChains(ctx)
	if err != nil {
		return err
	}

	// Empty the chain.
	_, err = subprocess.RunCommandContext(ctx, "nft", "flush", "chain", "bridge", "incus-osd", "mac-filters")
	if err != nil {
		return err
	}

	// Apply the filters.
	for _, iface := range networkCfg.Interfaces {
		if !iface.StrictHwaddr {
			continue
		}

		underlyingDevice := "_p" + strings.ToLower(strings.ReplaceAll(iface.Hwaddr, ":", ""))

		_, err = subprocess.RunCommandContext(ctx, "nft", "add", "rule", "bridge", "incus-osd", "mac-filters", "oifname", underlyingDevice, "ether", "saddr", "!=", iface.Hwaddr, "drop")
		if err != nil {
			return err
		}
	}

	return nil
}

// ApplyForwardFilters blocks routing between IncusOS-managed interfaces.
// Forwarding involving other interfaces (Incus managed networks, Tailscale, Netbird, ...) is unaffected.
func ApplyForwardFilters(ctx context.Context, networkCfg *api.SystemNetworkConfig) error {
	// Make sure we have the expected chains.
	err := SetupChains(ctx)
	if err != nil {
		return err
	}

	// Empty the chain.
	_, err = subprocess.RunCommandContext(ctx, "nft", "flush", "chain", "inet", "incus-osd", "forward")
	if err != nil {
		return err
	}

	for _, rule := range forwardRules(networkCfg) {
		_, err = subprocess.RunCommandContext(ctx, "nft", append([]string{"add", "rule", "inet", "incus-osd", "forward"}, rule...)...)
		if err != nil {
			return err
		}
	}

	return nil
}

// forwardRules returns the rules of the forward chain.
func forwardRules(networkCfg *api.SystemNetworkConfig) [][]string {
	// Get the list of layer 3 interfaces managed by IncusOS.
	ifaces := make([]string, 0, len(networkCfg.Interfaces)+len(networkCfg.Bonds)+len(networkCfg.VLANs)+len(networkCfg.Wireguard))

	for _, iface := range networkCfg.Interfaces {
		ifaces = append(ifaces, "_v"+iface.Name)
	}

	for _, iface := range networkCfg.Bonds {
		ifaces = append(ifaces, "_v"+iface.Name)
	}

	for _, iface := range networkCfg.VLANs {
		ifaces = append(ifaces, iface.Name)
	}

	for _, iface := range networkCfg.Wireguard {
		ifaces = append(ifaces, iface.Name)
	}

	if len(ifaces) == 0 {
		return nil
	}

	// Drop any traffic being routed from one IncusOS-managed interface to another.
	set := "{" + strings.Join(ifaces, ",") + "}"
	rules := [][]string{{"iifname", set, "oifname", set, "drop"}}

	// Traffic received in a VRF has the VRF device as its input interface, the member being the slave input interface.
	if len(networkCfg.VRFs) > 0 {
		rules = append(rules, []string{"meta", "sdifname", set, "oifname", set, "drop"})
	}

	return rules
}

// ApplyInputFilters applies the input firewall rules.
func ApplyInputFilters(ctx context.Context, networkCfg *api.SystemNetworkConfig) error {
	// Make sure we have the expected chains.
	err := SetupChains(ctx)
	if err != nil {
		return err
	}

	// Empty the chain.
	_, err = subprocess.RunCommandContext(ctx, "nft", "flush", "chain", "inet", "incus-osd", "input")
	if err != nil {
		return err
	}

	// Allow BGP and BFD when the BIRD application is present.
	_, birdErr := os.Stat("/usr/sbin/bird")

	rules, err := inputRules(networkCfg, birdErr == nil)
	if err != nil {
		return err
	}

	for _, rule := range rules {
		_, err = subprocess.RunCommandContext(ctx, "nft", append([]string{"add", "rule", "inet", "incus-osd", "input"}, rule...)...)
		if err != nil {
			return err
		}
	}

	return nil
}

// inputRules returns the rules of the input chain for the interfaces with firewall rules. With bird,
// the rules also accept BGP and BFD.
func inputRules(networkCfg *api.SystemNetworkConfig, bird bool) ([][]string, error) {
	ret := [][]string{}

	applyFirewall := func(iface string, vrf string, firewallRules []api.SystemNetworkFirewallRule) error {
		// Baseline rules.
		rules := [][]string{
			{"ct", "state", "established,related", "accept"},
			{"ct", "state", "invalid", "drop"},
			{"ip", "protocol", "icmp", "accept"},
			{"icmp", "type", "{echo-request,destination-unreachable,time-exceeded,parameter-problem}", "accept"},
			{"icmpv6", "type", "{echo-request,nd-neighbor-solicit,nd-neighbor-advert,nd-router-solicit,nd-router-advert,mld-listener-query}", "accept"},
		}

		if bird {
			rules = append(rules,
				[]string{"tcp", "dport", "179", "accept"},
				[]string{"udp", "dport", "{3784,3785}", "accept"},
			)
		}

		// Add the user rules.
		for _, firewallRule := range firewallRules {
			rule := []string{}

			if firewallRule.Source != "" {
				var ip net.IP

				if strings.Contains(firewallRule.Source, "/") {
					var err error

					ip, _, err = net.ParseCIDR(firewallRule.Source)
					if err != nil {
						return err
					}
				} else {
					ip = net.ParseIP(firewallRule.Source)
				}

				if ip == nil {
					return fmt.Errorf("bad source %q", firewallRule.Source)
				}

				if ip.To4() == nil {
					rule = append(rule, "ip6", "saddr", firewallRule.Source)
				} else {
					rule = append(rule, "ip", "saddr", firewallRule.Source)
				}
			}

			if firewallRule.Protocol != "" {
				rule = append(rule, firewallRule.Protocol, "dport", strconv.Itoa(firewallRule.Port))
			}

			rule = append(rule, firewallRule.Action)
			rules = append(rules, rule)
		}

		// Add the interface rules.
		matches := [][]string{{"iifname", iface}}

		// Traffic to the host received on a VRF member has the VRF device as its input interface,
		// except for neighbor discovery.
		if vrf != "" {
			matches = append(matches, []string{"iifname", vrf, "meta", "sdifname", iface})
		}

		for _, match := range matches {
			for _, rule := range rules {
				ret = append(ret, append(slices.Clone(match), rule...))
			}
		}

		return nil
	}

	for _, iface := range networkCfg.Interfaces {
		if len(iface.FirewallRules) == 0 {
			continue
		}

		err := applyFirewall("_v"+iface.Name, iface.VRF, iface.FirewallRules)
		if err != nil {
			return nil, err
		}
	}

	for _, iface := range networkCfg.Bonds {
		if len(iface.FirewallRules) == 0 {
			continue
		}

		err := applyFirewall("_v"+iface.Name, iface.VRF, iface.FirewallRules)
		if err != nil {
			return nil, err
		}
	}

	for _, iface := range networkCfg.VLANs {
		if len(iface.FirewallRules) == 0 {
			continue
		}

		err := applyFirewall(iface.Name, iface.VRF, iface.FirewallRules)
		if err != nil {
			return nil, err
		}
	}

	for _, iface := range networkCfg.Wireguard {
		if len(iface.FirewallRules) == 0 {
			continue
		}

		err := applyFirewall(iface.Name, iface.VRF, iface.FirewallRules)
		if err != nil {
			return nil, err
		}
	}

	return ret, nil
}
