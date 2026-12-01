package network

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vishvananda/netlink"

	"github.com/lxc/incus-os/incus-osd/api"
)

func validateInterfaces(ctx context.Context, interfaces []api.SystemNetworkInterface, requireValidMAC bool) error {
	for index, iface := range interfaces {
		err := validateName(iface.Name)
		if err != nil {
			return fmt.Errorf("interface %d %s", index, err.Error())
		}

		err = validateMTU(iface.MTU)
		if err != nil {
			return fmt.Errorf("interface %d %s", index, err.Error())
		}

		err = validateRoles(iface.Roles)
		if err != nil {
			return fmt.Errorf("interface %d %s", index, err.Error())
		}

		err = validateFirewall(iface.FirewallRules)
		if err != nil {
			return fmt.Errorf("interface %d %s", index, err.Error())
		}

		for addressIndex, address := range iface.Addresses {
			err := validateInterfaceAddress(address)
			if err != nil {
				return fmt.Errorf("interface %d address %d %s", index, addressIndex, err.Error())
			}
		}

		err = validateRequiredForOnline(iface.RequiredForOnline)
		if err != nil {
			return fmt.Errorf("interface %d %s", index, err.Error())
		}

		for routeIndex, route := range iface.Routes {
			err := validateOnLinkRoute(route)
			if err != nil {
				return fmt.Errorf("interface %d route %d 'OnLink' %s", index, routeIndex, err.Error())
			}

			err = validateAddressWithCIDR(route.To)
			if err != nil {
				return fmt.Errorf("interface %d route %d 'To' %s", index, routeIndex, err.Error())
			}

			err = validateAddress(route.Via)
			if err != nil {
				return fmt.Errorf("interface %d route %d 'Via' %s", index, routeIndex, err.Error())
			}
		}

		err = validateHwaddr(iface.Hwaddr, requireValidMAC)
		if err != nil {
			return fmt.Errorf("interface %d %s", index, err.Error())
		}

		if requireValidMAC && ctx != context.TODO() {
			err := hwaddrExists(iface.Hwaddr)
			if err != nil {
				return fmt.Errorf("interface %d %s", index, err.Error())
			}
		}

		err = validateEthernet(iface.Ethernet)
		if err != nil {
			return fmt.Errorf("interface %d %s", index, err.Error())
		}
	}

	return nil
}

func validateBonds(ctx context.Context, bonds []api.SystemNetworkBond, requireValidMAC bool) error {
	for index, bond := range bonds {
		err := validateName(bond.Name)
		if err != nil {
			return fmt.Errorf("bond %d %s", index, err.Error())
		}

		err = validateMode(bond.Mode)
		if err != nil {
			return fmt.Errorf("bond %d %s", index, err.Error())
		}

		err = validateMTU(bond.MTU)
		if err != nil {
			return fmt.Errorf("bond %d %s", index, err.Error())
		}

		err = validateRoles(bond.Roles)
		if err != nil {
			return fmt.Errorf("bond %d %s", index, err.Error())
		}

		err = validateFirewall(bond.FirewallRules)
		if err != nil {
			return fmt.Errorf("interface %d %s", index, err.Error())
		}

		for addressIndex, address := range bond.Addresses {
			err := validateInterfaceAddress(address)
			if err != nil {
				return fmt.Errorf("bond %d address %d %s", index, addressIndex, err.Error())
			}
		}

		err = validateRequiredForOnline(bond.RequiredForOnline)
		if err != nil {
			return fmt.Errorf("bond %d %s", index, err.Error())
		}

		for routeIndex, route := range bond.Routes {
			err := validateOnLinkRoute(route)
			if err != nil {
				return fmt.Errorf("bond %d route %d 'OnLink' %s", index, routeIndex, err.Error())
			}

			err = validateAddressWithCIDR(route.To)
			if err != nil {
				return fmt.Errorf("bond %d route %d 'To' %s", index, routeIndex, err.Error())
			}

			err = validateAddress(route.Via)
			if err != nil {
				return fmt.Errorf("bond %d route %d 'Via' %s", index, routeIndex, err.Error())
			}
		}

		// A bond configuration may not explicitly define a MAC, so only check if one is present.
		if bond.Hwaddr != "" {
			err = validateHwaddr(bond.Hwaddr, requireValidMAC)
			if err != nil {
				return fmt.Errorf("bond %d %s", index, err.Error())
			}

			if requireValidMAC && ctx != context.TODO() {
				err := hwaddrExists(bond.Hwaddr)
				if err != nil {
					return fmt.Errorf("bond %d %s", index, err.Error())
				}
			}
		}

		if len(bond.Members) == 0 {
			return fmt.Errorf("bond %d has no members", index)
		}

		for memberIndex, member := range bond.Members {
			err := validateHwaddr(member, requireValidMAC)
			if err != nil {
				return fmt.Errorf("bond %d member %d %s", index, memberIndex, err.Error())
			}

			if requireValidMAC && ctx != context.TODO() {
				err := hwaddrExists(member)
				if err != nil {
					return fmt.Errorf("bond %d member %d %s", index, memberIndex, err.Error())
				}
			}
		}

		err = validateEthernet(bond.Ethernet)
		if err != nil {
			return fmt.Errorf("bond %d %s", index, err.Error())
		}

		if bond.Options != nil {
			err := validateBondOptions(bond.Options)
			if err != nil {
				return fmt.Errorf("bond %d %s", index, err.Error())
			}
		}
	}

	return nil
}

func validateBondOptions(options *api.SystemNetworkBondOptions) error {
	if options.TransmitHashPolicy != "" && !slices.Contains([]string{"layer2", "layer2+3", "layer3+4", "encap2+3", "encap3+4", "vlan+srcmac"}, options.TransmitHashPolicy) {
		return fmt.Errorf("has invalid transmit hash policy '%s'", options.TransmitHashPolicy)
	}

	if options.LACPRate != "" && !slices.Contains([]string{"slow", "fast"}, options.LACPRate) {
		return fmt.Errorf("has invalid LACP rate '%s'", options.LACPRate)
	}

	if options.MIIMonitorInterval < 0 || options.ARPInterval < 0 || options.UpDelay < 0 || options.DownDelay < 0 {
		return errors.New("monitoring intervals cannot be negative")
	}

	for targetIndex, target := range options.ARPIPTargets {
		err := validateAddress(target)
		if err != nil {
			return fmt.Errorf("arp target %d %s", targetIndex, err.Error())
		}
	}

	return nil
}

func validateVLANs(cfg *api.SystemNetworkConfig) error {
	for index, vlan := range cfg.VLANs {
		err := validateName(vlan.Name)
		if err != nil {
			return fmt.Errorf("vlan %d %s", index, err.Error())
		}

		err = validateParent(vlan.Parent, cfg.Interfaces, cfg.Bonds)
		if err != nil {
			return fmt.Errorf("vlan %d %s", index, err.Error())
		}

		if vlan.ID < 0 || vlan.ID > 4094 {
			return fmt.Errorf("vlan %d ID %d out of range", index, vlan.ID)
		}

		err = validateMTU(vlan.MTU)
		if err != nil {
			return fmt.Errorf("vlan %d %s", index, err.Error())
		}

		err = validateRoles(vlan.Roles)
		if err != nil {
			return fmt.Errorf("vlan %d %s", index, err.Error())
		}

		err = validateFirewall(vlan.FirewallRules)
		if err != nil {
			return fmt.Errorf("interface %d %s", index, err.Error())
		}

		for addressIndex, address := range vlan.Addresses {
			err := validateInterfaceAddress(address)
			if err != nil {
				return fmt.Errorf("vlan %d address %d %s", index, addressIndex, err.Error())
			}
		}

		err = validateRequiredForOnline(vlan.RequiredForOnline)
		if err != nil {
			return fmt.Errorf("vlan %d %s", index, err.Error())
		}

		for routeIndex, route := range vlan.Routes {
			err := validateOnLinkRoute(route)
			if err != nil {
				return fmt.Errorf("vlan %d route %d 'OnLink' %s", index, routeIndex, err.Error())
			}

			err = validateAddressWithCIDR(route.To)
			if err != nil {
				return fmt.Errorf("vlan %d route %d 'To' %s", index, routeIndex, err.Error())
			}

			err = validateAddress(route.Via)
			if err != nil {
				return fmt.Errorf("vlan %d route %d 'Via' %s", index, routeIndex, err.Error())
			}
		}
	}

	return nil
}

func validateWireguard(cfg *api.SystemNetworkConfig) error {
	for index, wg := range cfg.Wireguard {
		err := validateName(wg.Name)
		if err != nil {
			return fmt.Errorf("wireguard %d %s", index, err.Error())
		}

		err = validateMTU(wg.MTU)
		if err != nil {
			return fmt.Errorf("wireguard %d %s", index, err.Error())
		}

		err = validateRoles(wg.Roles)
		if err != nil {
			return fmt.Errorf("wireguard %d %s", index, err.Error())
		}

		err = validateFirewall(wg.FirewallRules)
		if err != nil {
			return fmt.Errorf("wireguard %d %s", index, err.Error())
		}

		for addressIndex, address := range wg.Addresses {
			err := validateAddressWithCIDR(address)
			if err != nil {
				return fmt.Errorf("wireguard %d address %d %s", index, addressIndex, err.Error())
			}
		}

		err = validateRequiredForOnline(wg.RequiredForOnline)
		if err != nil {
			return fmt.Errorf("wireguard %d %s", index, err.Error())
		}

		if !isValidBase64(wg.PrivateKey) {
			return fmt.Errorf("wireguard %d private key '%s' invalid", index, wg.PrivateKey)
		}

		if wg.Port < 0 || wg.Port > 65535 {
			return fmt.Errorf("wireguard %d port '%d' out of range", index, wg.Port)
		}

		for routeIndex, route := range wg.Routes {
			err := validateOnLinkRoute(route)
			if err != nil {
				return fmt.Errorf("wireguard %d route %d 'OnLink' %s", index, routeIndex, err.Error())
			}

			err = validateAddressWithCIDR(route.To)
			if err != nil {
				return fmt.Errorf("wireguard %d route %d 'To' %s", index, routeIndex, err.Error())
			}

			err = validateAddress(route.Via)
			if err != nil {
				return fmt.Errorf("wireguard %d route %d 'Via' %s", index, routeIndex, err.Error())
			}
		}

		for peerIndex, peer := range wg.Peers {
			if !isValidBase64(peer.PublicKey) {
				return fmt.Errorf("wireguard %d peer %d public key invalid", index, peerIndex)
			}

			if peer.PresharedKey != "" && !isValidBase64(peer.PresharedKey) {
				return fmt.Errorf("wireguard %d peer %d preshared key invalid", index, peerIndex)
			}

			for addressIndex, address := range peer.AllowedIPs {
				err := validateAddressWithCIDR(address)
				if err != nil {
					return fmt.Errorf("wireguard %d peer %d allowed IP %d %s", index, peerIndex, addressIndex, err.Error())
				}
			}

			if peer.PersistentKeepalive < 0 || peer.PersistentKeepalive > 65535 {
				return fmt.Errorf("wireguard %d peer %d persitent keepalive %d out of range", index, peerIndex, peer.PersistentKeepalive)
			}

			if peer.Endpoint != "" {
				_, _, err = net.SplitHostPort(peer.Endpoint)
				if err != nil {
					return fmt.Errorf("wireguard %d peer %d invalid endpoint '%s': %w", index, peerIndex, peer.Endpoint, err)
				}
			}
		}
	}

	return nil
}

func validateDefaultConfirmationTimeout(cfg *api.SystemNetworkConfig) error {
	if cfg.DefaultConfirmationTimeout == "" {
		return nil
	}

	timeout, err := time.ParseDuration(cfg.DefaultConfirmationTimeout)
	if err != nil {
		return fmt.Errorf("invalid default confirmation timeout provided: %w", err)
	}

	if timeout <= 0 {
		return errors.New("default confirmation timeout must be greater than zero")
	}

	return nil
}

func validateName(name string) error {
	if name == "" {
		return errors.New("has no name")
	}

	if strings.HasPrefix(name, "_") {
		return errors.New("name cannot begin with an underscore")
	}

	if len(name) > 13 {
		return errors.New("name '" + name + "' cannot be longer than 13 characters")
	}

	if name == "lo" {
		return errors.New("name 'lo' is reserved for the loopback interface")
	}

	return nil
}

func validateLoopbacks(loopbacks []api.SystemNetworkLoopback) error {
	// Each VRF is a separate address space, so only check for duplicates in the same VRF.
	seen := map[string]map[netip.Prefix]bool{}

	for index, loopback := range loopbacks {
		err := validateName(loopback.Name)
		if err != nil {
			return fmt.Errorf("loopback %d %s", index, err.Error())
		}

		if len(loopback.Addresses) == 0 {
			return fmt.Errorf("loopback %d has no addresses", index)
		}

		if seen[loopback.VRF] == nil {
			seen[loopback.VRF] = map[netip.Prefix]bool{}
		}

		for addrIndex, address := range loopback.Addresses {
			prefix, err := netip.ParsePrefix(address)
			if err != nil {
				return fmt.Errorf("loopback %d address %d invalid IP address '%s', must provide a CIDR mask", index, addrIndex, address)
			}

			if prefix.Bits() != prefix.Addr().BitLen() {
				return fmt.Errorf("loopback %d address %d '%s' must be a /32 or /128", index, addrIndex, address)
			}

			if prefix.Addr().IsLoopback() || prefix.Addr().IsLinkLocalUnicast() {
				return fmt.Errorf("loopback %d address %d '%s' is reserved", index, addrIndex, address)
			}

			if seen[loopback.VRF][prefix.Masked()] {
				return fmt.Errorf("loopback %d address %d '%s' is a duplicate", index, addrIndex, address)
			}

			seen[loopback.VRF][prefix.Masked()] = true
		}

		if loopback.DNS == nil {
			continue
		}

		for nsIndex, nameserver := range loopback.DNS.Nameservers {
			_, err := netip.ParseAddr(nameserver)
			if err != nil {
				return fmt.Errorf("loopback %d nameserver %d '%s' isn't an IP address", index, nsIndex, nameserver)
			}
		}

		for domainIndex, domain := range loopback.DNS.SearchDomains {
			if domain == "" || strings.ContainsAny(domain, " \t\n") {
				return fmt.Errorf("loopback %d search domain %d '%s' is invalid", index, domainIndex, domain)
			}
		}
	}

	return nil
}

func validateVRFs(cfg *api.SystemNetworkConfig) error {
	tables := []int{}

	for index, vrf := range cfg.VRFs {
		err := validateName(vrf.Name)
		if err != nil {
			return fmt.Errorf("vrf %d %s", index, err.Error())
		}

		if vrf.Table < 1 || vrf.Table > 4294967295 {
			return fmt.Errorf("vrf %d table %d must be between 1 and 4294967295", index, vrf.Table)
		}

		// The default, main and local tables, and the tables used for WireGuard default routes.
		if vrf.Table == 253 || vrf.Table == 254 || vrf.Table == 255 || (vrf.Table >= wireguardBaseTable && vrf.Table < wireguardBaseTable+len(cfg.Wireguard)) {
			return fmt.Errorf("vrf %d table %d is reserved", index, vrf.Table)
		}

		if slices.Contains(tables, vrf.Table) {
			return fmt.Errorf("vrf %d table %d is already used by another vrf", index, vrf.Table)
		}

		tables = append(tables, vrf.Table)
	}

	// Check the VRF members.
	checkMember := func(kind string, name string, vrf string, roles []string) error {
		if vrf == "" {
			return nil
		}

		if !slices.ContainsFunc(cfg.VRFs, func(v api.SystemNetworkVRF) bool { return v.Name == vrf }) {
			return fmt.Errorf("%s '%s' vrf '%s' doesn't exist", kind, name, vrf)
		}

		// The host's own services (API, DNS, NTP, updates, clustering) and the VXLAN devices run in the default VRF.
		for _, role := range []string{api.SystemNetworkInterfaceRoleManagement, api.SystemNetworkInterfaceRoleCluster, api.SystemNetworkInterfaceRoleUnderlay} {
			if slices.Contains(roles, role) {
				return fmt.Errorf("%s '%s' with role '%s' cannot be in a vrf", kind, name, role)
			}
		}

		return nil
	}

	for _, iface := range cfg.Interfaces {
		err := checkMember("interface", iface.Name, iface.VRF, iface.Roles)
		if err != nil {
			return err
		}
	}

	for _, bond := range cfg.Bonds {
		err := checkMember("bond", bond.Name, bond.VRF, bond.Roles)
		if err != nil {
			return err
		}
	}

	for _, vlan := range cfg.VLANs {
		err := checkMember("vlan", vlan.Name, vlan.VRF, vlan.Roles)
		if err != nil {
			return err
		}
	}

	for _, wg := range cfg.Wireguard {
		err := checkMember("wireguard", wg.Name, wg.VRF, wg.Roles)
		if err != nil {
			return err
		}
	}

	for _, loopback := range cfg.Loopbacks {
		err := checkMember("loopback", loopback.Name, loopback.VRF, nil)
		if err != nil {
			return err
		}
	}

	return nil
}

func validateMode(mode string) error {
	if mode != "balance-rr" && mode != "active-backup" && mode != "balance-xor" && mode != "broadcast" && mode != "802.3ad" && mode != "balance-tlb" && mode != "balance-alb" {
		return fmt.Errorf("invalid Mode value '%s'", mode)
	}

	return nil
}

func validateParent(parent string, interfaces []api.SystemNetworkInterface, bonds []api.SystemNetworkBond) error {
	if parent == "" {
		return errors.New("has no parent")
	}

	foundParent := false

	for _, i := range interfaces {
		if i.Name == parent {
			foundParent = true

			break
		}
	}

	if !foundParent {
		for _, b := range bonds {
			if b.Name == parent {
				foundParent = true

				break
			}
		}
	}

	if !foundParent {
		return fmt.Errorf("unable to find parent '%s'", parent)
	}

	return nil
}

func validateRoles(roles []string) error {
	existing := make([]string, 0, len(roles))

	for _, role := range roles {
		// Confirm role is valid.
		if !slices.Contains([]string{api.SystemNetworkInterfaceRoleManagement, api.SystemNetworkInterfaceRoleCluster, api.SystemNetworkInterfaceRoleInstances, api.SystemNetworkInterfaceRoleStorage, api.SystemNetworkInterfaceRoleUnderlay}, role) {
			return fmt.Errorf("role %q is unsupported", role)
		}

		// Duplicate detection.
		if slices.Contains(existing, role) {
			return fmt.Errorf("role %q is listed multiple times", role)
		}

		existing = append(existing, role)
	}

	return nil
}

func validateFirewall(rules []api.SystemNetworkFirewallRule) error {
	for _, rule := range rules {
		// Check the action.
		if !slices.Contains([]string{"accept", "drop", "reject"}, rule.Action) {
			return fmt.Errorf("unsupported action %q", rule.Action)
		}

		// Check the protocol.
		if !slices.Contains([]string{"", "tcp", "udp"}, rule.Protocol) {
			return fmt.Errorf("unsupported protocol %q", rule.Protocol)
		}

		// Check the port.
		if rule.Port < 0 || rule.Port > 65535 {
			return fmt.Errorf("invalid port %d", rule.Port)
		}

		// Check that a protocol is specified if a port is.
		if rule.Port > 0 && rule.Protocol == "" {
			return errors.New("port specified but no protocol provided")
		}

		// Check that a port is specified if a protocol is.
		if rule.Protocol != "" && rule.Port == 0 {
			return errors.New("protocol specified but no port provided")
		}

		// Check the address.
		if rule.Source != "" {
			var ip net.IP

			if strings.Contains(rule.Source, "/") {
				var err error

				ip, _, err = net.ParseCIDR(rule.Source)
				if err != nil {
					return err
				}
			} else {
				ip = net.ParseIP(rule.Source)
			}

			if ip == nil {
				return fmt.Errorf("bad address %q", rule.Source)
			}
		}
	}

	return nil
}

func validateMTU(mtu int) error {
	if mtu < 0 || mtu > maxAllowedMTU {
		return errors.New("MTU out of range")
	}

	return nil
}

func validateAddress(address string) error {
	if address == "" {
		return errors.New("has empty address")
	}

	if address == "dhcp4" || address == "dhcp6" || address == "slaac" {
		return nil
	}

	addressishRegex := regexp.MustCompile(`^[.:[:xdigit:]]+$`)
	if !addressishRegex.MatchString(address) {
		return fmt.Errorf("invalid IP address '%s'", address)
	}

	return nil
}

func validateOnLinkRoute(route api.SystemNetworkRoute) error {
	if !route.OnLink {
		return nil
	}

	if route.Via == "" {
		return errors.New("requires 'Via'")
	}

	if route.Via == "dhcp4" || route.Via == "dhcp6" || route.Via == "slaac" {
		return fmt.Errorf("cannot use dynamic gateway %q", route.Via)
	}

	return nil
}

func validateAddressWithCIDR(address string) error {
	if address == "" {
		return errors.New("has empty address")
	}

	if address == "dhcp4" || address == "dhcp6" || address == "slaac" {
		return nil
	}

	addressishRegex := regexp.MustCompile(`^[.:[:xdigit:]]+/\d+$`)
	if !addressishRegex.MatchString(address) {
		return fmt.Errorf("invalid IP address '%s', must provide a CIDR mask", address)
	}

	return nil
}

// validateInterfaceAddress validates an address of an interface, bond or VLAN.
// On top of the values validateAddressWithCIDR accepts, it accepts link-local4 and link-local6.
func validateInterfaceAddress(address string) error {
	if isLinkLocalAddress(address) {
		return nil
	}

	return validateAddressWithCIDR(address)
}

func validateRequiredForOnline(val string) error {
	if val != "" && val != "ipv6" && val != "ipv4" && val != "both" && val != "any" && val != "no" {
		return fmt.Errorf("invalid RequiredForOnline value '%s'", val)
	}

	return nil
}

func validateHwaddr(hwaddr string, requireValidMAC bool) error {
	if hwaddr == "" {
		return errors.New("has no MAC address")
	}

	if requireValidMAC {
		hwaddrhRegex := regexp.MustCompile(`^[[:xdigit:]]{2}:[[:xdigit:]]{2}:[[:xdigit:]]{2}:[[:xdigit:]]{2}:[[:xdigit:]]{2}:[[:xdigit:]]{2}$`)
		if !hwaddrhRegex.MatchString(hwaddr) {
			return fmt.Errorf("invalid MAC address '%s'", hwaddr)
		}
	}

	return nil
}

func hwaddrExists(hwaddr string) error {
	ifaces, err := netlink.LinkList()
	if err != nil {
		return err
	}

	found := false

	// Also match the permanent address, bond members have theirs rewritten.
	for _, iface := range ifaces {
		if iface.Attrs().HardwareAddr.String() == strings.ToLower(hwaddr) || iface.Attrs().PermHWAddr.String() == strings.ToLower(hwaddr) {
			found = true

			break
		}
	}

	if !found {
		return errors.New("MAC address " + hwaddr + " doesn't exist on any known device")
	}

	return nil
}

func isValidBase64(s string) bool {
	_, err := base64.StdEncoding.DecodeString(s)

	return err == nil
}

func validateEthernet(eth *api.SystemNetworkEthernet) error {
	if eth == nil {
		return nil
	}

	// Validate WakeOnLAN password (should be MAC formatted).
	if eth.WakeOnLANPassword != "" {
		err := validateHwaddr(eth.WakeOnLANPassword, true)
		if err != nil {
			return fmt.Errorf("bad wake-on-lan password: %w", err)
		}
	}

	// Validate ring buffer sizes (a positive integer or "max").
	for name, value := range map[string]string{
		"rx_buffer_size":       eth.RxBufferSize,
		"rx_jumbo_buffer_size": eth.RxJumboBufferSize,
		"rx_mini_buffer_size":  eth.RxMiniBufferSize,
		"tx_buffer_size":       eth.TxBufferSize,
	} {
		if value == "" || value == "max" {
			continue
		}

		size, err := strconv.Atoi(value)
		if err != nil || size <= 0 {
			return fmt.Errorf("bad %s %q: must be a positive integer or \"max\"", name, value)
		}
	}

	// Validate interrupt coalescing delays (a number of microseconds or "adaptive").
	for name, value := range map[string]string{
		"rx_coalesce": eth.RxCoalesce,
		"tx_coalesce": eth.TxCoalesce,
	} {
		if value == "" || value == "adaptive" {
			continue
		}

		delay, err := strconv.Atoi(value)
		if err != nil || delay < 0 {
			return fmt.Errorf("bad %s %q: must be a number of microseconds or \"adaptive\"", name, value)
		}
	}

	if eth.Speed < 0 {
		return fmt.Errorf("bad speed %d: must be a positive number of Mbps", eth.Speed)
	}

	if eth.HalfDuplex && eth.Speed != 10 && eth.Speed != 100 {
		return errors.New("half_duplex requires a speed of 10 or 100")
	}

	if eth.Speed > 0 && len(eth.Advertise) > 0 {
		return errors.New("speed and advertise cannot be used together")
	}

	for _, mode := range eth.Advertise {
		if !linkSpeedModeRegex.MatchString(mode) && !slices.Contains(linkOtherModes, mode) {
			return fmt.Errorf("bad advertise mode %q", mode)
		}
	}

	return nil
}

// Link mode names accepted by systemd.link's Advertise= option.
var (
	linkSpeedModeRegex = regexp.MustCompile(`^[0-9]+base[a-z0-9-]+-(half|full|fec)$`)
	linkOtherModes     = []string{"pause", "asym-pause", "autonegotiation", "tp", "aui", "mii", "fibre", "bnc", "backplane", "fec-none", "fec-rs", "fec-baser", "fec-llrs"}
)

// staticHostAddresses returns the static addresses of the default VRF, where VXLAN devices listen.
func staticHostAddresses(cfg *api.SystemNetworkConfig) []netip.Addr {
	addresses := []string{}

	for _, iface := range cfg.Interfaces {
		if iface.VRF == "" {
			addresses = append(addresses, iface.Addresses...)
		}
	}

	for _, bond := range cfg.Bonds {
		if bond.VRF == "" {
			addresses = append(addresses, bond.Addresses...)
		}
	}

	for _, vlan := range cfg.VLANs {
		if vlan.VRF == "" {
			addresses = append(addresses, vlan.Addresses...)
		}
	}

	for _, loopback := range cfg.Loopbacks {
		if loopback.VRF == "" {
			addresses = append(addresses, loopback.Addresses...)
		}
	}

	ret := []netip.Addr{}

	for _, address := range addresses {
		prefix, err := netip.ParsePrefix(address)
		if err != nil {
			continue
		}

		ret = append(ret, prefix.Addr())
	}

	return ret
}

// underlayAddresses returns the static addresses of the interfaces with the underlay role and of the loopbacks
// in the default VRF, or nil when no interface has the underlay role.
func underlayAddresses(cfg *api.SystemNetworkConfig) []netip.Addr {
	addresses := []string{}
	found := false

	add := func(roles []string, vrf string, ifaceAddresses []string) {
		if vrf != "" || !slices.Contains(roles, api.SystemNetworkInterfaceRoleUnderlay) {
			return
		}

		found = true

		addresses = append(addresses, ifaceAddresses...)
	}

	for _, iface := range cfg.Interfaces {
		add(iface.Roles, iface.VRF, iface.Addresses)
	}

	for _, bond := range cfg.Bonds {
		add(bond.Roles, bond.VRF, bond.Addresses)
	}

	for _, vlan := range cfg.VLANs {
		add(vlan.Roles, vlan.VRF, vlan.Addresses)
	}

	for _, wg := range cfg.Wireguard {
		add(wg.Roles, "", wg.Addresses)
	}

	if !found {
		return nil
	}

	for _, loopback := range cfg.Loopbacks {
		if loopback.VRF == "" {
			addresses = append(addresses, loopback.Addresses...)
		}
	}

	ret := []netip.Addr{}

	for _, address := range addresses {
		prefix, err := netip.ParsePrefix(address)
		if err != nil {
			continue
		}

		ret = append(ret, prefix.Addr())
	}

	return ret
}

func validateVTEP(vtep *api.SystemNetworkVTEP, hostAddresses []netip.Addr, underlay []netip.Addr) error {
	if vtep == nil {
		return nil
	}

	if vtep.Bridge != "" {
		err := validateName(vtep.Bridge)
		if err != nil {
			return fmt.Errorf("vtep bridge %s", err.Error())
		}
	}

	if vtep.Local != "" {
		local, err := netip.ParseAddr(vtep.Local)
		if err != nil {
			return fmt.Errorf("vtep invalid local address '%s'", vtep.Local)
		}

		if !slices.Contains(hostAddresses, local) {
			return fmt.Errorf("vtep local address '%s' isn't a static address of the host outside of a vrf", vtep.Local)
		}

		if underlay != nil && !slices.Contains(underlay, local) {
			return fmt.Errorf("vtep local address '%s' isn't on an underlay interface or the loopback", vtep.Local)
		}
	}

	if vtep.Port < 0 || vtep.Port > 65535 {
		return fmt.Errorf("vtep port %d out of range", vtep.Port)
	}

	err := validateMTU(vtep.MTU)
	if err != nil {
		return fmt.Errorf("vtep %s", err.Error())
	}

	for _, source := range vtep.FirewallSources {
		err := validateFirewallSource(source)
		if err != nil {
			return fmt.Errorf("vtep %s", err.Error())
		}
	}

	return nil
}

// validateFirewallSource checks that a VXLAN firewall source is an address or a subnet.
func validateFirewallSource(source string) error {
	_, err := netip.ParsePrefix(source)
	if err != nil {
		_, err = netip.ParseAddr(source)
	}

	if err != nil {
		return fmt.Errorf("invalid firewall source '%s'", source)
	}

	return nil
}

// validateVXLANs checks the VXLANs: VLANs of the VTEP's bridge, each mapped to its own VNI.
func validateVXLANs(cfg *api.SystemNetworkConfig) error {
	err := validateVTEP(cfg.VTEP, staticHostAddresses(cfg), underlayAddresses(cfg))
	if err != nil {
		return err
	}

	if len(cfg.VXLANs) == 0 {
		return nil
	}

	if cfg.VTEP == nil || cfg.VTEP.Local == "" {
		return errors.New("vxlans need a vtep with a local address")
	}

	if cfg.VTEP.Bridge == "" {
		return errors.New("vxlans need a vtep with a bridge")
	}

	vnis := []int{}
	vlans := []int{}

	for index, vxlan := range cfg.VXLANs {
		err := validateName(vxlan.Name)
		if err != nil {
			return fmt.Errorf("vxlan %d %s", index, err.Error())
		}

		if vxlan.VNI < 1 || vxlan.VNI > 16777215 {
			return fmt.Errorf("vxlan %d vni %d must be between 1 and 16777215", index, vxlan.VNI)
		}

		if slices.Contains(vnis, vxlan.VNI) {
			return fmt.Errorf("vxlan %d vni %d is already used by another vxlan", index, vxlan.VNI)
		}

		vnis = append(vnis, vxlan.VNI)

		if vxlan.VLAN < 1 || vxlan.VLAN > 4094 {
			return fmt.Errorf("vxlan %d vlan %d must be between 1 and 4094", index, vxlan.VLAN)
		}

		if slices.Contains(vlans, vxlan.VLAN) {
			return fmt.Errorf("vxlan %d vlan %d is already used by another vxlan", index, vxlan.VLAN)
		}

		vlans = append(vlans, vxlan.VLAN)

		for _, source := range vxlan.FirewallSources {
			err := validateFirewallSource(source)
			if err != nil {
				return fmt.Errorf("vxlan %d %s", index, err.Error())
			}
		}
	}

	return nil
}
