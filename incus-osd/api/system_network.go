package api

import (
	"net"
	"slices"
)

const (
	// SystemNetworkInterfaceRoleManagement represents the "management" role.
	SystemNetworkInterfaceRoleManagement = "management"

	// SystemNetworkInterfaceRoleCluster represents the "cluster" role.
	SystemNetworkInterfaceRoleCluster = "cluster"

	// SystemNetworkInterfaceRoleInstances represents the "instances" role.
	SystemNetworkInterfaceRoleInstances = "instances"

	// SystemNetworkInterfaceRoleStorage represents the "storage" role.
	SystemNetworkInterfaceRoleStorage = "storage"

	// SystemNetworkInterfaceRoleUnderlay represents the "underlay" role, for the network that carries VXLAN traffic.
	SystemNetworkInterfaceRoleUnderlay = "underlay"
)

// SystemNetwork defines a struct to hold the three types of supported network configuration.
//
// swagger:model
type SystemNetwork struct {
	Config *SystemNetworkConfig `json:"config" yaml:"config"`

	State SystemNetworkState `incusos:"-" json:"state" yaml:"state"`
}

// SystemNetworkConfig represents the user modifiable network configuration.
type SystemNetworkConfig struct {
	// If defined, automatically roll back the new network changes after the
	// specified timeout has elapsed unless those changes are confirmed before then.
	ConfirmationTimeout string `json:"confirmation_timeout,omitempty" yaml:"confirmation_timeout,omitempty"`

	// If defined and no confirmation timeout provided, automatically roll
	// back the new network changes after the specified timeout has elapsed unless those
	// changes are confirmed before then.
	DefaultConfirmationTimeout string `json:"default_confirmation_timeout,omitempty" yaml:"default_confirmation_timeout,omitempty"`

	// If true, when bringing up the network don't wait for DNS and NTP to be configured and
	// available before continuing. Most systems shouldn't need to set this, and when enabled
	// initial update checks may fail due to being unable to resolve hostnames.
	IgnoreServiceChecks bool `json:"ignore_service_checks,omitempty" yaml:"ignore_service_checks,omitempty"`

	// If true, the host routes traffic for its instances, as when it announces routed
	// instance addresses with BGP. This turns on IPv4 and IPv6 forwarding, loose reverse
	// path filtering and layer 4 ECMP hashing. Turning it off again requires a reboot.
	Routing bool `json:"routing,omitempty" yaml:"routing,omitempty"`

	DNS   *SystemNetworkDNS   `json:"dns,omitempty"   yaml:"dns,omitempty"`
	Time  *SystemNetworkTime  `json:"time,omitempty"  yaml:"time,omitempty"`
	Proxy *SystemNetworkProxy `json:"proxy,omitempty" yaml:"proxy,omitempty"`

	Interfaces []SystemNetworkInterface `json:"interfaces,omitempty" yaml:"interfaces,omitempty"`
	Bonds      []SystemNetworkBond      `json:"bonds,omitempty"      yaml:"bonds,omitempty"`
	VLANs      []SystemNetworkVLAN      `json:"vlans,omitempty"      yaml:"vlans,omitempty"`
	Wireguard  []SystemNetworkWireguard `json:"wireguard,omitempty"  yaml:"wireguard,omitempty"`
	Loopbacks  []SystemNetworkLoopback  `json:"loopbacks,omitempty"  yaml:"loopbacks,omitempty"`
	VRFs       []SystemNetworkVRF       `json:"vrfs,omitempty"       yaml:"vrfs,omitempty"`
	VTEP       *SystemNetworkVTEP       `json:"vtep,omitempty"       yaml:"vtep,omitempty"`
	VXLANs     []SystemNetworkVXLAN     `json:"vxlans,omitempty"     yaml:"vxlans,omitempty"`
}

// SystemNetworkVTEP contains the local VXLAN tunnel endpoint (VTEP): one VLAN-aware bridge with a single VXLAN
// device that carries all VXLANs, each as a VLAN mapped to its VNI.
type SystemNetworkVTEP struct {
	// Name of the VLAN-aware bridge that instances attach to, with the VLAN of their VXLAN.
	Bridge string `json:"bridge" yaml:"bridge"`

	// Addresses or subnets allowed to send VXLAN traffic, for VXLANs without their own.
	FirewallSources []string `json:"firewall_sources,omitempty" yaml:"firewall_sources,omitempty"`

	// Local VTEP address, one of the host's static addresses.
	Local string `json:"local" yaml:"local"`

	// MTU of the bridge and its VXLAN device.
	MTU int `json:"mtu,omitempty" yaml:"mtu,omitempty"`

	// UDP port, 4789 if not set.
	Port int `json:"port,omitempty" yaml:"port,omitempty"`
}

// SystemNetworkVXLAN contains a VXLAN: a VLAN of the VTEP's bridge mapped to a VNI, whose forwarding entries are
// managed by a routing daemon, such as BIRD with BGP EVPN.
type SystemNetworkVXLAN struct {
	// Addresses or subnets allowed to send VXLAN traffic with this VNI. When the host has underlay interfaces, the
	// VXLAN only accepts traffic from them. Defaults to the ones of the VTEP.
	FirewallSources []string `json:"firewall_sources,omitempty" yaml:"firewall_sources,omitempty"`

	Name string `json:"name" yaml:"name"`

	// VLAN of the VXLAN on the VTEP's bridge. Instances attach to that bridge with this VLAN, so it must be the same
	// on all hosts they move between.
	VLAN int `json:"vlan" yaml:"vlan"`

	// VXLAN network identifier.
	VNI int `json:"vni" yaml:"vni"`
}

// SystemNetworkLoopback contains information about a loopback interface, a dummy interface whose
// addresses are local to the system on every interface.
type SystemNetworkLoopback struct {
	Addresses []string                  `json:"addresses,omitempty" yaml:"addresses,omitempty"`
	DNS       *SystemNetworkLoopbackDNS `json:"dns,omitempty"       yaml:"dns,omitempty"`
	Name      string                    `json:"name"                yaml:"name"`
	VRF       string                    `json:"vrf,omitempty"       yaml:"vrf,omitempty"`
}

// SystemNetworkLoopbackDNS contains the DNS configuration of a loopback interface. It applies to
// the whole system, as a loopback interface is always up.
type SystemNetworkLoopbackDNS struct {
	Nameservers   []string `json:"nameservers,omitempty"    yaml:"nameservers,omitempty"`
	SearchDomains []string `json:"search_domains,omitempty" yaml:"search_domains,omitempty"`
}

// SystemNetworkVRF contains information about a VRF (virtual routing and forwarding) device.
type SystemNetworkVRF struct {
	Name string `json:"name" yaml:"name"`

	// Routing table used by the VRF.
	Table int `json:"table" yaml:"table"`

	// Routes in the table of the VRF that don't belong to a member, such as blackhole routes or route leaks.
	Routes []SystemNetworkVRFRoute `json:"routes,omitempty" yaml:"routes,omitempty"`

	// Destinations in the VRF that the default VRF routes into the VRF.
	DefaultVRFRoutes []string `json:"default_vrf_routes,omitempty" yaml:"default_vrf_routes,omitempty"`
}

// SystemNetworkVRFDefault is the name that VRF routes use for the default VRF.
const SystemNetworkVRFDefault = "default"

// SystemNetworkVRFRoute contains information about a route in the table of a VRF.
type SystemNetworkVRFRoute struct {
	// Destination of the route.
	To string `json:"to" yaml:"to"`

	// Type of the route: "blackhole", "unreachable" or "prohibit". Can't be used together with VRF.
	Type string `json:"type,omitempty" yaml:"type,omitempty"`

	// VRF in which the lookup of the destination continues, or "default" for the default VRF. Can't be
	// used together with Type.
	VRF string `json:"vrf,omitempty" yaml:"vrf,omitempty"`
}

// SystemNetworkInterface contains information about a network interface.
type SystemNetworkInterface struct {
	Addresses         []string                    `json:"addresses,omitempty"           yaml:"addresses,omitempty"`
	Bridge            *SystemNetworkBridge        `json:"bridge,omitempty"              yaml:"bridge,omitempty"`
	Ethernet          *SystemNetworkEthernet      `json:"ethernet,omitempty"            yaml:"ethernet,omitempty"`
	FirewallRules     []SystemNetworkFirewallRule `json:"firewall_rules,omitempty"      yaml:"firewall_rules,omitempty"`
	Hwaddr            string                      `json:"hwaddr"                        yaml:"hwaddr"`
	LLDP              bool                        `json:"lldp,omitempty"                yaml:"lldp,omitempty"`
	LLDPReceiveOnly   bool                        `json:"lldp_receive_only,omitempty"   yaml:"lldp_receive_only,omitempty"`
	MTU               int                         `json:"mtu,omitempty"                 yaml:"mtu,omitempty"`
	Name              string                      `json:"name"                          yaml:"name"`
	RequiredForOnline string                      `json:"required_for_online,omitempty" yaml:"required_for_online,omitempty"`
	Roles             []string                    `json:"roles,omitempty"               yaml:"roles,omitempty"`
	Routes            []SystemNetworkRoute        `json:"routes,omitempty"              yaml:"routes,omitempty"`
	StrictHwaddr      bool                        `json:"strict_hwaddr,omitempty"       yaml:"strict_hwaddr,omitempty"`
	VLANTags          []int                       `json:"vlan_tags,omitempty"           yaml:"vlan_tags,omitempty"`
	VRF               string                      `json:"vrf,omitempty"                 yaml:"vrf,omitempty"`
}

// SystemNetworkBond contains information about a network bond.
type SystemNetworkBond struct {
	Addresses         []string                    `json:"addresses,omitempty"           yaml:"addresses,omitempty"`
	Bridge            *SystemNetworkBridge        `json:"bridge,omitempty"              yaml:"bridge,omitempty"`
	Ethernet          *SystemNetworkEthernet      `json:"ethernet,omitempty"            yaml:"ethernet,omitempty"`
	FirewallRules     []SystemNetworkFirewallRule `json:"firewall_rules,omitempty"      yaml:"firewall_rules,omitempty"`
	Hwaddr            string                      `json:"hwaddr,omitempty"              yaml:"hwaddr,omitempty"`
	LLDP              bool                        `json:"lldp,omitempty"                yaml:"lldp,omitempty"`
	LLDPReceiveOnly   bool                        `json:"lldp_receive_only,omitempty"   yaml:"lldp_receive_only,omitempty"`
	Members           []string                    `json:"members,omitempty"             yaml:"members,omitempty"`
	Mode              string                      `json:"mode"                          yaml:"mode"`
	MTU               int                         `json:"mtu,omitempty"                 yaml:"mtu,omitempty"`
	Name              string                      `json:"name"                          yaml:"name"`
	Options           *SystemNetworkBondOptions   `json:"options,omitempty"             yaml:"options,omitempty"`
	RequiredForOnline string                      `json:"required_for_online,omitempty" yaml:"required_for_online,omitempty"`
	Roles             []string                    `json:"roles,omitempty"               yaml:"roles,omitempty"`
	Routes            []SystemNetworkRoute        `json:"routes,omitempty"              yaml:"routes,omitempty"`
	VLANTags          []int                       `json:"vlan_tags,omitempty"           yaml:"vlan_tags,omitempty"`
	VRF               string                      `json:"vrf,omitempty"                 yaml:"vrf,omitempty"`
}

// SystemNetworkBondOptions contains link monitoring and tuning options for a network bond.
type SystemNetworkBondOptions struct {
	ARPInterval        int      `json:"arp_interval,omitempty"         yaml:"arp_interval,omitempty"`
	ARPIPTargets       []string `json:"arp_ip_targets,omitempty"       yaml:"arp_ip_targets,omitempty"`
	DownDelay          int      `json:"down_delay,omitempty"           yaml:"down_delay,omitempty"`
	LACPRate           string   `json:"lacp_rate,omitempty"            yaml:"lacp_rate,omitempty"`
	MIIMonitorInterval int      `json:"mii_monitor_interval,omitempty" yaml:"mii_monitor_interval,omitempty"`
	TransmitHashPolicy string   `json:"transmit_hash_policy,omitempty" yaml:"transmit_hash_policy,omitempty"`
	UpDelay            int      `json:"up_delay,omitempty"             yaml:"up_delay,omitempty"`
}

// SystemNetworkVLAN contains information about a network vlan.
type SystemNetworkVLAN struct {
	Addresses         []string                    `json:"addresses,omitempty"           yaml:"addresses,omitempty"`
	FirewallRules     []SystemNetworkFirewallRule `json:"firewall_rules,omitempty"      yaml:"firewall_rules,omitempty"`
	ID                int                         `json:"id"                            yaml:"id"`
	MTU               int                         `json:"mtu,omitempty"                 yaml:"mtu,omitempty"`
	Name              string                      `json:"name"                          yaml:"name"`
	Parent            string                      `json:"parent"                        yaml:"parent"`
	RequiredForOnline string                      `json:"required_for_online,omitempty" yaml:"required_for_online,omitempty"`
	Roles             []string                    `json:"roles,omitempty"               yaml:"roles,omitempty"`
	Routes            []SystemNetworkRoute        `json:"routes,omitempty"              yaml:"routes,omitempty"`
	VRF               string                      `json:"vrf,omitempty"                 yaml:"vrf,omitempty"`
}

// SystemNetworkBridge contains configuration for the bridge that is automatically created on top of an interface or bond.
type SystemNetworkBridge struct {
	DisableMulticastSnooping bool `json:"disable_multicast_snooping,omitempty" yaml:"disable_multicast_snooping,omitempty"`
	STP                      bool `json:"stp,omitempty"                        yaml:"stp,omitempty"`
}

// SystemNetworkEthernet contains Ethernet-specific configuration details (offloading and other features).
type SystemNetworkEthernet struct {
	Advertise              []string `json:"advertise,omitempty"                yaml:"advertise,omitempty"`
	DisableEnergyEfficient bool     `json:"disable_energy_efficient,omitempty" yaml:"disable_energy_efficient,omitempty"`
	DisableGRO             bool     `json:"disable_gro,omitempty"              yaml:"disable_gro,omitempty"`
	DisableGSO             bool     `json:"disable_gso,omitempty"              yaml:"disable_gso,omitempty"`
	DisableIPv4TSO         bool     `json:"disable_ipv4_tso,omitempty"         yaml:"disable_ipv4_tso,omitempty"`
	DisableIPv6TSO         bool     `json:"disable_ipv6_tso,omitempty"         yaml:"disable_ipv6_tso,omitempty"`
	HalfDuplex             bool     `json:"half_duplex,omitempty"              yaml:"half_duplex,omitempty"`
	RxBufferSize           string   `json:"rx_buffer_size,omitempty"           yaml:"rx_buffer_size,omitempty"`
	RxCoalesce             string   `json:"rx_coalesce,omitempty"              yaml:"rx_coalesce,omitempty"`
	RxJumboBufferSize      string   `json:"rx_jumbo_buffer_size,omitempty"     yaml:"rx_jumbo_buffer_size,omitempty"`
	RxMiniBufferSize       string   `json:"rx_mini_buffer_size,omitempty"      yaml:"rx_mini_buffer_size,omitempty"`
	Speed                  int      `json:"speed,omitempty"                    yaml:"speed,omitempty"`
	TxBufferSize           string   `json:"tx_buffer_size,omitempty"           yaml:"tx_buffer_size,omitempty"`
	TxCoalesce             string   `json:"tx_coalesce,omitempty"              yaml:"tx_coalesce,omitempty"`
	WakeOnLAN              bool     `json:"wakeonlan,omitempty"                yaml:"wakeonlan,omitempty"`
	WakeOnLANModes         []string `json:"wakeonlan_modes,omitempty"          yaml:"wakeonlan_modes,omitempty"`
	WakeOnLANPassword      string   `json:"wakeonlan_password,omitempty"       yaml:"wakeonlan_password,omitempty"`
}

// SystemNetworkFirewallRule defines a firewall rule.
type SystemNetworkFirewallRule struct {
	Action   string `json:"action"             yaml:"action"`
	Source   string `json:"source,omitempty"   yaml:"source,omitempty"`
	Protocol string `json:"protocol,omitempty" yaml:"protocol,omitempty"`
	Port     int    `json:"port,omitempty"     yaml:"port,omitempty"`
}

// SystemNetworkWireguard contains information about a wireguard interface.
type SystemNetworkWireguard struct {
	Addresses         []string                     `json:"addresses,omitempty"           yaml:"addresses,omitempty"`
	FirewallRules     []SystemNetworkFirewallRule  `json:"firewall_rules,omitempty"      yaml:"firewall_rules,omitempty"`
	MTU               int                          `json:"mtu,omitempty"                 yaml:"mtu,omitempty"`
	Name              string                       `json:"name"                          yaml:"name"`
	Peers             []SystemNetworkWireguardPeer `json:"peers,omitempty"               yaml:"peers,omitempty"`
	Port              int                          `json:"port,omitempty"                yaml:"port,omitempty"`
	PrivateKey        string                       `json:"private_key,omitempty"         yaml:"private_key,omitempty"`
	RequiredForOnline string                       `json:"required_for_online,omitempty" yaml:"required_for_online,omitempty"`
	Roles             []string                     `json:"roles,omitempty"               yaml:"roles,omitempty"`
	Routes            []SystemNetworkRoute         `json:"routes,omitempty"              yaml:"routes,omitempty"`
	VRF               string                       `json:"vrf,omitempty"                 yaml:"vrf,omitempty"`
}

// SystemNetworkWireguardPeer defines wireguard peer.
type SystemNetworkWireguardPeer struct {
	AllowedIPs          []string `json:"allowed_ips"                    yaml:"allowed_ips"`
	Endpoint            string   `json:"endpoint,omitempty"             yaml:"endpoint,omitempty"`
	PersistentKeepalive int      `json:"persistent_keepalive,omitempty" yaml:"persistent_keepalive,omitempty"`
	PresharedKey        string   `json:"preshared_key,omitempty"        yaml:"preshared_key,omitempty"`
	PublicKey           string   `json:"public_key"                     yaml:"public_key"`
}

// SystemNetworkRoute defines a route.
type SystemNetworkRoute struct {
	To     string `json:"to"               yaml:"to"`
	Via    string `json:"via"              yaml:"via"`
	OnLink bool   `json:"onlink,omitempty" yaml:"onlink,omitempty"`
}

// SystemNetworkDNS defines DNS configuration options.
type SystemNetworkDNS struct {
	Domain        string   `json:"domain"                   yaml:"domain"`
	Hostname      string   `json:"hostname"                 yaml:"hostname"`
	Nameservers   []string `json:"nameservers,omitempty"    yaml:"nameservers,omitempty"`
	SearchDomains []string `json:"search_domains,omitempty" yaml:"search_domains,omitempty"`
	DNSOverTLS    bool     `json:"dns_over_tls,omitempty"   yaml:"dns_over_tls,omitempty"`
}

// SystemNetworkTime defines various time related configuration options (NTP servers, timezone, etc).
type SystemNetworkTime struct {
	NTPServers []string `json:"ntp_servers,omitempty" yaml:"ntp_servers,omitempty"`
	Timezone   string   `json:"timezone,omitempty"    yaml:"timezone,omitempty"`
}

// SystemNetworkProxy defines proxy configuration.
type SystemNetworkProxy struct {
	Rules   []SystemNetworkProxyRule            `json:"rules,omitempty"   yaml:"rules,omitempty"`
	Servers map[string]SystemNetworkProxyServer `json:"servers,omitempty" yaml:"servers,omitempty"`
}

// SystemNetworkProxyServer defines a proxy server configuration.
type SystemNetworkProxyServer struct {
	Auth     string `json:"auth"               yaml:"auth"`
	Host     string `json:"host"               yaml:"host"`
	Password string `json:"password,omitempty" yaml:"password,omitempty"`
	Realm    string `json:"realm,omitempty"    yaml:"realm,omitempty"`
	Username string `json:"username,omitempty" yaml:"username,omitempty"`
	UseTLS   bool   `json:"use_tls"            yaml:"use_tls"`
}

// SystemNetworkProxyRule defines a proxy rule.
type SystemNetworkProxyRule struct {
	Destination string `json:"destination" yaml:"destination"`
	Target      string `json:"target"      yaml:"target"`
}

// SystemNetworkLink defines a struct with information on which link to set up or down.
//
// swagger:model
type SystemNetworkLink struct {
	// Interface name, or MAC address or device name of an interface or bond member
	Name string `json:"name" yaml:"name"`

	// Either "up" or "down"
	State string `json:"state" yaml:"state"`
}

// SystemNetworkState holds information about the current network state.
type SystemNetworkState struct {
	Interfaces             map[string]SystemNetworkInterfaceState `json:"interfaces"               yaml:"interfaces"`
	ConfigurationInProcess bool                                   `json:"configuration_in_process" yaml:"configuration_in_process"`
}

// GetInterfaceNamesByRole returns a slice of interface names that have the given role applied to them.
func (n *SystemNetworkState) GetInterfaceNamesByRole(role string) []string {
	names := []string{}

	for name, iState := range n.Interfaces {
		if slices.Contains(iState.Roles, role) {
			names = append(names, name)
		}
	}

	return names
}

// GetInterfaceAddressByRole returns the preferred IP address from an interface with the provided role.
// A nil value is returned if none could be found.
func (n *SystemNetworkState) GetInterfaceAddressByRole(role string) net.IP {
	if len(n.Interfaces) == 0 {
		return nil
	}

	var (
		ipv4Address net.IP
		ipv6Address net.IP
	)

	for _, iface := range n.Interfaces {
		// Skip if missing role.
		if !slices.Contains(iface.Roles, role) {
			continue
		}

		for _, address := range iface.Addresses {
			addrIP := net.ParseIP(address)
			if addrIP == nil {
				continue
			}

			if addrIP.To4() == nil {
				if ipv6Address == nil {
					ipv6Address = addrIP
				}
			} else {
				if ipv4Address == nil {
					ipv4Address = addrIP
				}
			}
		}

		// Break early if we have an IPv6 address as we'll prefer that anyway.
		if ipv6Address != nil {
			break
		}
	}

	if ipv6Address != nil {
		return ipv6Address
	}

	if ipv4Address != nil {
		return ipv4Address
	}

	return nil
}

// SystemNetworkInterfaceState holds state information about a specific network interface.
type SystemNetworkInterfaceState struct {
	Addresses []string                               `json:"addresses,omitempty" yaml:"addresses,omitempty"`
	Hwaddr    string                                 `json:"hwaddr,omitempty"    yaml:"hwaddr,omitempty"`
	LACP      *SystemNetworkLACPState                `json:"lacp,omitempty"      yaml:"lacp,omitempty"`
	LLDP      []SystemNetworkLLDPState               `json:"lldp,omitempty"      yaml:"lldp,omitempty"`
	Members   map[string]SystemNetworkInterfaceState `json:"members,omitempty"   yaml:"members,omitempty"`
	MTU       int                                    `json:"mtu,omitempty"       yaml:"mtu,omitempty"`
	Roles     []string                               `json:"roles,omitempty"     yaml:"roles,omitempty"`
	Routes    []SystemNetworkRoute                   `json:"routes,omitempty"    yaml:"routes,omitempty"`
	Speed     string                                 `json:"speed,omitempty"     yaml:"speed,omitempty"`
	State     string                                 `json:"state"               yaml:"state"`
	Stats     SystemNetworkInterfaceStats            `json:"stats"               yaml:"stats"`
	Type      string                                 `json:"type,omitempty"      yaml:"type,omitempty"`
	Wireguard *SystemNetworkWireguardState           `json:"wireguard,omitempty" yaml:"wireguard,omitempty"`
}

// SystemNetworkInterfaceStats holds RX/TX stats for an interface.
type SystemNetworkInterfaceStats struct {
	RXBytes  int `json:"rx_bytes"  yaml:"rx_bytes"`
	RXErrors int `json:"rx_errors" yaml:"rx_errors"`
	TXBytes  int `json:"tx_bytes"  yaml:"tx_bytes"`
	TXErrors int `json:"tx_errors" yaml:"tx_errors"`
}

// SystemNetworkLLDPState holds information about the LLDP state.
type SystemNetworkLLDPState struct {
	Capabilities []string `json:"capabilities,omitempty" yaml:"capabilities,omitempty"`
	ChassisID    string   `json:"chassis_id"             yaml:"chassis_id"`
	Description  string   `json:"description,omitempty"  yaml:"description,omitempty"`
	Name         string   `json:"name"                   yaml:"name"`
	PortID       string   `json:"port_id"                yaml:"port_id"`
	Port         string   `json:"port,omitempty"         yaml:"port,omitempty"`
	VLAN         int      `json:"vlan,omitempty"         yaml:"vlan,omitempty"`
}

// SystemNetworkLACPState holds information about a bond's LACP state.
type SystemNetworkLACPState struct {
	LocalMAC  string `json:"local_mac"  yaml:"local_mac"`
	RemoteMAC string `json:"remote_mac" yaml:"remote_mac"`
}

// SystemNetworkWireguardState holds state information about a specific wireguard interface.
type SystemNetworkWireguardState struct {
	ListeningPort int                               `json:"listening_port,omitempty" yaml:"listening_port,omitempty"`
	Peers         []SystemNetworkWireguardPeerState `json:"peers,omitempty"          yaml:"peers,omitempty"`
	PublicKey     string                            `json:"public_key"               yaml:"public_key"`
}

// SystemNetworkWireguardPeerState holds state information about a specific wireguard peer.
type SystemNetworkWireguardPeerState struct {
	AllowedIPs          []string                    `json:"allowed_ips"                    yaml:"allowed_ips"`
	EndPoint            string                      `json:"endpoint"                       yaml:"endpoint"`
	LatestHandshake     string                      `json:"latest_handshake,omitempty"     yaml:"latest_handshake,omitempty"`
	PersistentKeepalive string                      `json:"persistent_keepalive,omitempty" yaml:"persistent_keepalive,omitempty"`
	PublicKey           string                      `json:"public_key"                     yaml:"public_key"`
	Stats               SystemNetworkInterfaceStats `json:"stats"                          yaml:"stats"`
}

// VXLANBridge returns the VTEP's bridge when there are VXLANs, or an empty string.
func (c *SystemNetworkConfig) VXLANBridge() string {
	if c.VTEP == nil || len(c.VXLANs) == 0 {
		return ""
	}

	return c.VTEP.Bridge
}

// VXLANPort returns the UDP port of the VTEP.
func (c *SystemNetworkConfig) VXLANPort() int {
	if c.VTEP == nil || c.VTEP.Port == 0 {
		return 4789
	}

	return c.VTEP.Port
}

// EffectiveVXLANs returns the VXLANs with the firewall sources of the VTEP for those without their own.
func (c *SystemNetworkConfig) EffectiveVXLANs() []SystemNetworkVXLAN {
	ret := make([]SystemNetworkVXLAN, 0, len(c.VXLANs))

	for _, vxlan := range c.VXLANs {
		if c.VTEP != nil && len(vxlan.FirewallSources) == 0 {
			vxlan.FirewallSources = c.VTEP.FirewallSources
		}

		ret = append(ret, vxlan)
	}

	return ret
}
