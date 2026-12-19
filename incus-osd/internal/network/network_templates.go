package network

import (
	"net/netip"
	"slices"

	"github.com/lxc/incus-os/incus-osd/api"
)

type linkFileVariables struct {
	Hwaddr    string
	RandomMAC bool
	Name      string
	MTU       int
	Ethernet  *api.SystemNetworkEthernet
}

type netdevFileVariables struct {
	Type           string
	Name           string
	Hwaddr         string
	StrippedHwaddr string
	Bridge         *api.SystemNetworkBridge
	BondMode       string
	BondOptions    *api.SystemNetworkBondOptions
	VLANID         int
	WGPrivateKey   string
	WGPort         int
	WGFirewallMark int
	WGPeers        []api.SystemNetworkWireguardPeer
	VRFTable       int
	MTU            int
	NoVLANFilter   bool
	NoDefaultPVID  bool
	VXLANLocal     string
	VXLANPort      int
	VXLANVNI       int
}

type networkFileVariables struct {
	Type              string
	Name              string
	RequiredForOnline string
	MTU               int
	VLANs             []api.SystemNetworkVLAN
	DNS               *api.SystemNetworkDNS
	TimeConfig        *api.SystemNetworkTime
	Description       string
	LLDP              string
	EmitLLDP          string
	Bond              string
	Bridge            string
	Addresses         []string
	Routes            []api.SystemNetworkRoute
	DefaultRoutes     []api.SystemNetworkRoute
	RouteTable        int
	RulePriority      int
	VLANTags          []int
	VRF               string
}

// NextRulePriority returns the priority following RulePriority.
func (v networkFileVariables) NextRulePriority() int {
	return v.RulePriority + 1
}

// isLinkLocalAddress reports whether the address is one of the special link-local values.
func isLinkLocalAddress(address string) bool {
	return address == "link-local4" || address == "link-local6"
}

// hasRoutableAddress reports whether the addresses contain a value other than the link-local values.
func hasRoutableAddress(addresses []string) bool {
	return slices.ContainsFunc(addresses, func(address string) bool { return !isLinkLocalAddress(address) })
}

// countRoutableAddresses returns the number of addresses that are not link-local values.
func countRoutableAddresses(addresses []string) int {
	count := 0

	for _, address := range addresses {
		if !isLinkLocalAddress(address) {
			count++
		}
	}

	return count
}

// LinkLocalOnly reports whether the network only configures link-local addresses.
func (v networkFileVariables) LinkLocalOnly() bool {
	return len(v.Addresses) > 0 && !hasRoutableAddress(v.Addresses)
}

// LinkLocalAddressing returns the systemd-networkd LinkLocalAddressing value for the network.
// Any other address keeps the IPv6 link-local address, except on WireGuard where it must be requested.
func (v networkFileVariables) LinkLocalAddressing() string {
	ipv4 := slices.Contains(v.Addresses, "link-local4")
	ipv6 := slices.Contains(v.Addresses, "link-local6") || (hasRoutableAddress(v.Addresses) && v.Type != "wireguard")

	switch {
	case ipv4 && ipv6:
		return "yes"
	case ipv4:
		return "ipv4"
	case ipv6:
		return "ipv6"
	default:
		return "no"
	}
}

// HasIPv4 reports whether the network configures any IPv4 addressing.
func (v networkFileVariables) HasIPv4() bool {
	for _, address := range v.Addresses {
		if address == "dhcp4" || address == "link-local4" {
			return true
		}

		prefix, err := netip.ParsePrefix(address)
		if err == nil && prefix.Addr().Is4() {
			return true
		}
	}

	return false
}
