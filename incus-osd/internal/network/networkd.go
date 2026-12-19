package network

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"text/template"
	"time"

	ocapi "github.com/FuturFusion/operations-center/shared/api"
	"github.com/lxc/incus/v7/shared/subprocess"
	"github.com/lxc/incus/v7/shared/units"
	"github.com/vishvananda/netlink"

	"github.com/lxc/incus-os/incus-osd/api"
	"github.com/lxc/incus-os/incus-osd/internal/nftables"
	"github.com/lxc/incus-os/incus-osd/internal/proxy"
	"github.com/lxc/incus-os/incus-osd/internal/state"
	"github.com/lxc/incus-os/incus-osd/internal/systemd"
)

//go:embed templates/*
var templates embed.FS

var muNetworkState sync.Mutex

// networkdConfigFile represents a given filename and its contents.
type networkdConfigFile struct {
	Name     string
	Contents string
}

// expPhysDev holds the name, underlying physical interface, and MAC of a network device.
type expPhysDev struct {
	Name      string
	Interface string
	Hwaddr    string
}

// ApplyNetworkConfiguration instructs systemd-networkd to apply the supplied network configuration.
func ApplyNetworkConfiguration(ctx context.Context, s *state.State, networkCfg *api.SystemNetworkConfig, timeout time.Duration, isDaemonStartup bool, refresh func(context.Context, *state.State, ocapi.ServerSelfUpdateCause) error, delayRefreshCheck bool) error {
	if s.System.Network.State.ConfigurationInProcess {
		return errors.New("a network configuration is already in progress")
	}

	// Indicate when network configuration has begun and concluded.
	s.System.Network.State.ConfigurationInProcess = true
	defer func() {
		s.System.Network.State.ConfigurationInProcess = false
	}()

	// If a timezone is specified, apply it before doing any network configuration.
	err := systemd.SetTimezone(ctx, networkCfg.Time)
	if err != nil {
		return err
	}

	// Validate the new network configuration, allowing for invalid MACs.
	err = ValidateNetworkConfiguration(ctx, networkCfg, false)
	if err != nil {
		return err
	}

	// Before proceeding, dynamically lookup any MAC address that is referred to by an interface name.
	// This could be the case when reading in seed data, or if a user provides an interface
	// name via an API update.
	err = resolveMACs(ctx, networkCfg)
	if err != nil {
		return err
	}

	// Now, perform a strict validation of the new network configuration before proceeding.
	err = ValidateNetworkConfiguration(ctx, networkCfg, true)
	if err != nil {
		return err
	}

	// Delete any interfaces, bonds, or vlans that currently exist but don't in
	// the new configuration, or have a different configuration.
	err = cleanupStaleDevices(ctx, s.System.Network.Config, networkCfg)
	if err != nil {
		return err
	}

	// Generate a new private key for each wireguard if none is given.
	err = checkWireguardPrivateKeys(ctx, networkCfg)
	if err != nil {
		return err
	}

	// Determine if any new physical devices (starting with "_p") will be added. Later
	// after generating the new network configuration files we will need to wait until
	// the new devices are properly renamed by udev.
	expectedNewPhysicalDevices := getExpectedNewPhysicalDevices(ctx, networkCfg)

	// Update the state before (re)generating networking configuration.
	s.System.Network.Config = networkCfg

	// Apply the configured hostname, or reset back to default if not set.
	err = systemd.SetHostname(ctx, s.Hostname())
	if err != nil {
		return err
	}

	// Configure and startup the local proxy daemon.
	err = proxy.StartLocalProxy(ctx, networkCfg.Proxy)
	if err != nil {
		return err
	}

	// Keep the old systemd-resolved configuration, to restart systemd-resolved only when it changes.
	oldResolvedCfg, _ := os.ReadFile(systemd.SystemdResolvedConfigFile)

	err = generateNetworkConfiguration(ctx, networkCfg)
	if err != nil {
		return err
	}

	err = generateHosts(ctx, s)
	if err != nil {
		return err
	}

	err = waitForUdevInterfaceRename(ctx, expectedNewPhysicalDevices, 5*time.Second)
	if err != nil {
		return err
	}

	// Apply the ingress firewall rules.
	err = nftables.ApplyInputFilters(ctx, networkCfg)
	if err != nil {
		return err
	}

	// Keep VXLAN traffic on the underlay.
	err = nftables.ApplyVXLANFilters(ctx, networkCfg)
	if err != nil {
		return err
	}

	// Apply the forwarding firewall rules.
	err = nftables.ApplyForwardFilters(ctx, networkCfg)
	if err != nil {
		return err
	}

	// Apply the conntrack bypass rules.
	err = nftables.ApplyNotrackFilters(ctx, networkCfg)
	if err != nil {
		return err
	}

	// Look up the local table after the VRF tables while VRFs exist.
	err = setLocalRulePriority(len(networkCfg.VRFs) > 0)
	if err != nil {
		return err
	}

	// Turn on routing before the interfaces come up.
	err = applyRoutingSysctls(ctx, networkCfg)
	if err != nil {
		return err
	}

	// Restart networking after new config files have been generated.
	err = systemd.RestartUnit(ctx, "systemd-networkd")
	if err != nil {
		return err
	}

	// Restart systemd-resolved if the DNS configuration of the loopbacks changed.
	newResolvedCfg, _ := os.ReadFile(systemd.SystemdResolvedConfigFile)
	if !bytes.Equal(oldResolvedCfg, newResolvedCfg) {
		err = systemd.RestartUnit(ctx, "systemd-resolved")
		if err != nil {
			return err
		}
	}

	// Wait for the network to apply.
	err = waitForNetworkOnline(ctx, networkCfg, timeout)
	if err != nil {
		return err
	}

	// At daemon startup, the caller waits for network services and refreshes the provider
	// registration itself, once any application that provides networking has started.
	if !isDaemonStartup {
		err = WaitForServices(ctx, networkCfg, timeout, false)
		if err != nil {
			return err
		}
	}

	// Refresh the state struct.
	err = UpdateNetworkState(ctx, &s.System.Network)
	if err != nil {
		return err
	}

	if !isDaemonStartup {
		RefreshProvider(s, refresh, delayRefreshCheck) //nolint:contextcheck // The refresh outlives the request, as before.
	}

	return nil
}

// ValidateNetworkConfiguration performs some basic validation checks on the supplied network configuration.
func ValidateNetworkConfiguration(ctx context.Context, networkCfg *api.SystemNetworkConfig, requireValidMAC bool) error {
	if networkCfg == nil {
		return errors.New("no network configuration provided")
	}

	// Check that all interface/bond/vlan names and MACs are unique and that at least one IP
	// address has been configured.
	names := []string{}
	macs := []string{}
	numIPs := 0

	for _, iface := range networkCfg.Interfaces {
		if slices.Contains(names, iface.Name) {
			return errors.New("duplicate interface/bond/vlan/wireguard/loopback/vrf/vxlan name: " + iface.Name)
		}

		if slices.Contains(macs, iface.Hwaddr) {
			return errors.New("duplicate MAC address: " + iface.Hwaddr)
		}

		names = append(names, iface.Name)
		macs = append(macs, iface.Hwaddr)
		numIPs += countRoutableAddresses(iface.Addresses)
	}

	for _, bond := range networkCfg.Bonds {
		if slices.Contains(names, bond.Name) {
			return errors.New("duplicate interface/bond/vlan/wireguard/loopback/vrf/vxlan name: " + bond.Name)
		}

		names = append(names, bond.Name)
		numIPs += countRoutableAddresses(bond.Addresses)

		// A bond configuration may not explicitly define a MAC, so only check if one is present.
		if bond.Hwaddr != "" {
			if slices.Contains(macs, bond.Hwaddr) {
				return errors.New("duplicate MAC address: " + bond.Hwaddr)
			}

			macs = append(macs, bond.Hwaddr)
		}

		// Check that each bond member has a unique MAC, with the exception that the
		// bond may be configured with the same MAC as one of its members.
		numMembersWithBondMac := 0

		for _, memberMAC := range bond.Members {
			if memberMAC == bond.Hwaddr {
				numMembersWithBondMac++

				if numMembersWithBondMac > 1 {
					return errors.New("duplicate MAC address: " + memberMAC)
				}
			} else {
				if slices.Contains(macs, memberMAC) {
					return errors.New("duplicate MAC address: " + memberMAC)
				}

				macs = append(macs, memberMAC)
			}
		}
	}

	for _, vlan := range networkCfg.VLANs {
		if slices.Contains(names, vlan.Name) {
			return errors.New("duplicate interface/bond/vlan/wireguard/loopback/vrf/vxlan name: " + vlan.Name)
		}

		names = append(names, vlan.Name)
		numIPs += countRoutableAddresses(vlan.Addresses)
	}

	for _, wg := range networkCfg.Wireguard {
		if slices.Contains(names, wg.Name) {
			return errors.New("duplicate interface/bond/vlan/wireguard/loopback/vrf/vxlan name: " + wg.Name)
		}

		names = append(names, wg.Name)
		numIPs += len(wg.Addresses)
	}

	for _, loopback := range networkCfg.Loopbacks {
		if slices.Contains(names, loopback.Name) {
			return errors.New("duplicate interface/bond/vlan/wireguard/loopback/vrf/vxlan name: " + loopback.Name)
		}

		names = append(names, loopback.Name)
		numIPs += len(loopback.Addresses)
	}

	for _, vrf := range networkCfg.VRFs {
		if slices.Contains(names, vrf.Name) {
			return errors.New("duplicate interface/bond/vlan/wireguard/loopback/vrf/vxlan name: " + vrf.Name)
		}

		names = append(names, vrf.Name)
	}

	for _, vxlan := range networkCfg.VXLANs {
		if slices.Contains(names, vxlan.Name) {
			return errors.New("duplicate interface/bond/vlan/wireguard/loopback/vrf/vxlan name: " + vxlan.Name)
		}

		names = append(names, vxlan.Name)
	}

	vxlanBridge := networkCfg.VXLANBridge()
	if vxlanBridge != "" && slices.Contains(names, vxlanBridge) {
		return errors.New("duplicate interface/bond/vlan/wireguard/loopback/vrf/vxlan name: " + vxlanBridge)
	}

	if numIPs == 0 {
		return errors.New("zero IP addresses are configured")
	}

	// Some USB NICs have a default name of "enx<MAC>", which is 15 characters long.
	// To work around this, strip the leading "enx" before validating network interfaces.
	mangleUSBNICs(networkCfg)

	err := validateInterfaces(ctx, networkCfg.Interfaces, requireValidMAC)
	if err != nil {
		return err
	}

	err = validateBonds(ctx, networkCfg.Bonds, requireValidMAC)
	if err != nil {
		return err
	}

	err = validateVLANs(networkCfg)
	if err != nil {
		return err
	}

	err = validateWireguard(networkCfg)
	if err != nil {
		return err
	}

	err = validateLoopbacks(networkCfg.Loopbacks)
	if err != nil {
		return err
	}

	err = validateVRFRoutes(networkCfg.VRFs)
	if err != nil {
		return err
	}

	err = validateVRFs(networkCfg)
	if err != nil {
		return err
	}

	err = validateVXLANs(networkCfg)
	if err != nil {
		return err
	}

	err = validateDefaultConfirmationTimeout(networkCfg)
	if err != nil {
		return err
	}

	return nil
}

// UpdateNetworkState updates the network state within the SystemNetwork struct.
func UpdateNetworkState(ctx context.Context, n *api.SystemNetwork) error {
	var err error

	// Prevent concurrent updates to the state information.
	muNetworkState.Lock()
	defer muNetworkState.Unlock()

	if n.Config == nil {
		return errors.New("no network configuration defined")
	}

	// Clear any existing state.
	n.State = api.SystemNetworkState{
		Interfaces: make(map[string]api.SystemNetworkInterfaceState),
	}

	// Keep track of all the roles being applied.
	rolesFound := []string{}

	// State update for interfaces.
	for _, i := range n.Config.Interfaces {
		iState, err := getInterfaceState(ctx, "interface", i.Name, i.Hwaddr, "", nil)
		if err != nil {
			return err
		}

		iState.Roles = i.Roles
		rolesFound = append(rolesFound, i.Roles...)
		n.State.Interfaces[i.Name] = iState
	}

	// State update for bonds.
	for _, b := range n.Config.Bonds {
		members := make(map[string]api.SystemNetworkInterfaceState)

		for _, m := range b.Members {
			mName := "_p" + strings.ToLower(strings.ReplaceAll(m, ":", ""))

			members[mName], err = getInterfaceState(ctx, "bond_member", mName, m, "", nil)
			if err != nil {
				return err
			}
		}

		bState, err := getInterfaceState(ctx, "bond", b.Name, b.Hwaddr, "", members)
		if err != nil {
			return err
		}

		bState.Roles = b.Roles
		rolesFound = append(rolesFound, b.Roles...)
		n.State.Interfaces[b.Name] = bState
	}

	// State update for vlans.
	for _, v := range n.Config.VLANs {
		hwaddr := ""

		parent, ok := n.State.Interfaces[v.Parent]
		if ok {
			hwaddr = parent.Hwaddr
		}

		vState, err := getInterfaceState(ctx, "vlan", v.Name, hwaddr, v.Parent, nil)
		if err != nil {
			return err
		}

		vState.Roles = v.Roles
		rolesFound = append(rolesFound, v.Roles...)
		n.State.Interfaces[v.Name] = vState
	}

	// State update for wireguard.
	for _, wg := range n.Config.Wireguard {
		wgState, err := getWireguardState(ctx, wg.Name)
		if err != nil {
			return err
		}

		wgState.Roles = wg.Roles
		rolesFound = append(rolesFound, wg.Roles...)
		n.State.Interfaces[wg.Name] = wgState
	}

	// State update for loopbacks.
	for _, loopback := range n.Config.Loopbacks {
		loopbackState, err := getInterfaceState(ctx, "loopback", loopback.Name, "", "", nil)
		if err != nil {
			return err
		}

		n.State.Interfaces[loopback.Name] = loopbackState
	}

	// State update for VRFs.
	vrfDevices := []string{}

	for _, v := range n.Config.VRFs {
		vState, err := getInterfaceState(ctx, "vrf", v.Name, "", "", nil)
		if err != nil {
			return err
		}

		vrfDevices = append(vrfDevices, v.Name)
		n.State.Interfaces[v.Name] = vState
	}

	// State update for the VXLAN bridge, which has no addresses and can't be used for management either.
	if n.Config.VXLANBridge() != "" {
		name := n.Config.VXLANBridge()

		vState, err := getInterfaceState(ctx, "vxlan", name, "", "", nil)
		if err != nil {
			return err
		}

		vrfDevices = append(vrfDevices, name)
		n.State.Interfaces[name] = vState
	}

	for _, i := range n.Config.Interfaces {
		if i.VRF != "" {
			vrfDevices = append(vrfDevices, i.Name)
		}
	}

	for _, b := range n.Config.Bonds {
		if b.VRF != "" {
			vrfDevices = append(vrfDevices, b.Name)
		}
	}

	for _, v := range n.Config.VLANs {
		if v.VRF != "" {
			vrfDevices = append(vrfDevices, v.Name)
		}
	}

	for _, wg := range n.Config.Wireguard {
		if wg.VRF != "" {
			vrfDevices = append(vrfDevices, wg.Name)
		}
	}

	for _, l := range n.Config.Loopbacks {
		if l.VRF != "" {
			vrfDevices = append(vrfDevices, l.Name)
		}
	}

	// Ensure required roles exist.
	if !slices.Contains(rolesFound, api.SystemNetworkInterfaceRoleManagement) || !slices.Contains(rolesFound, api.SystemNetworkInterfaceRoleCluster) {
		for iName, i := range n.State.Interfaces {
			iState := i

			// Anything in a VRF can't be used for management.
			if slices.Contains(vrfDevices, iName) {
				continue
			}

			if !slices.Contains(rolesFound, api.SystemNetworkInterfaceRoleManagement) && iState.State == "routable" {
				if iState.Roles == nil {
					iState.Roles = []string{}
				}

				iState.Roles = append(iState.Roles, api.SystemNetworkInterfaceRoleManagement)
			}

			if !slices.Contains(rolesFound, api.SystemNetworkInterfaceRoleCluster) && slices.Contains(iState.Roles, api.SystemNetworkInterfaceRoleManagement) {
				iState.Roles = append(iState.Roles, api.SystemNetworkInterfaceRoleCluster)
			}

			n.State.Interfaces[iName] = iState
		}
	}

	// Report any unused additional physical interface.
	ifaces, err := net.Interfaces()
	if err != nil {
		return err
	}

	for _, i := range ifaces {
		// Managed interfaces.
		if strings.HasPrefix(i.Name, "_") {
			continue
		}

		// Internal OS interfaces.
		if slices.Contains([]string{"lo"}, i.Name) {
			continue
		}

		// Already included in state.
		_, exists := n.State.Interfaces[i.Name]
		if exists {
			continue
		}

		// Check that it's not a virtual device.
		target, err := os.Readlink("/sys/class/net/" + i.Name)
		if err != nil {
			return err
		}

		if strings.Contains(target, "/virtual/") {
			continue
		}

		// Generate an entry.
		iState, err := getInterfaceState(ctx, "physical", i.Name, i.HardwareAddr.String(), "", nil)
		if err != nil {
			return err
		}

		n.State.Interfaces[i.Name] = iState
	}

	return nil
}

// RestoreWOLMACAddresses attempts to restore the permanent MAC address on any interface with Wake on LAN enabled.
// This gets called on system shutdown only.
func RestoreWOLMACAddresses(ctx context.Context, s *state.State) {
	restoreMAC := func(iface string, hwaddr string) error {
		// Set the MAC address.
		_, err := subprocess.RunCommandContext(ctx, "ip", "link", "set", "dev", iface, "address", hwaddr)
		if err != nil {
			return err
		}

		return nil
	}

	for _, i := range s.System.Network.Config.Interfaces {
		if i.Ethernet == nil || !i.Ethernet.WakeOnLAN {
			continue
		}

		iface := "_p" + strings.ToLower(strings.ReplaceAll(i.Hwaddr, ":", ""))

		err := restoreMAC(iface, i.Hwaddr)
		if err != nil {
			slog.Warn("Unable to restore MAC address", "interface", iface, "err", err)
		}
	}

	for _, b := range s.System.Network.Config.Bonds {
		if b.Ethernet == nil || !b.Ethernet.WakeOnLAN {
			continue
		}

		for _, hwaddr := range b.Members {
			iface := "_p" + strings.ToLower(strings.ReplaceAll(hwaddr, ":", ""))

			err := restoreMAC(iface, hwaddr)
			if err != nil {
				slog.Warn("Unable to restore MAC address", "interface", iface, "err", err)
			}
		}
	}
}

// ResolveLinkDevice returns the physical device backing an interface name, or an interface or bond member MAC address or device name.
func ResolveLinkDevice(cfg *api.SystemNetworkConfig, name string) (string, error) {
	if cfg != nil {
		macs := []string{}

		for _, iface := range cfg.Interfaces {
			if iface.Name == name {
				return linkDeviceName(iface.Hwaddr), nil
			}

			macs = append(macs, iface.Hwaddr)
		}

		for _, bond := range cfg.Bonds {
			macs = append(macs, bond.Members...)
		}

		for _, mac := range macs {
			if strings.EqualFold(mac, name) || linkDeviceName(mac) == name {
				return linkDeviceName(mac), nil
			}
		}
	}

	return "", errors.New("'" + name + "' is not a configured physical network interface or bond member")
}

// SetLinkState sets a physical device up or down without modifying the network configuration.
func SetLinkState(ctx context.Context, device string, up bool) error {
	action := "down"
	if up {
		action = "up"
	}

	_, err := subprocess.RunCommandContext(ctx, "networkctl", action, device)
	if err != nil {
		return err
	}

	return nil
}

func linkDeviceName(mac string) string {
	return "_p" + strings.ToLower(strings.ReplaceAll(mac, ":", ""))
}

func parseRoutes(ctx context.Context, iface string) ([]api.SystemNetworkRoute, error) {
	dev := resolveBridge(iface)

	args := []string{"route", "show", "dev", dev}

	// Routes of a VRF member live in the VRF's table.
	vrf := getDeviceVRF(dev)
	if vrf != "" {
		args = []string{"route", "show", "vrf", vrf, "dev", dev}
	}

	output, err := subprocess.RunCommandContext(ctx, "ip", args...)
	if err != nil {
		// If a network device doesn't (yet) exist, return an empty list of routes.
		// This may happen if the system is starting up and all network devices have
		// been marked as optional.
		if strings.Contains(err.Error(), "Cannot find device") {
			return nil, nil
		}

		return nil, err
	}

	routeRegex := regexp.MustCompile(`(?m)^(.+) via (.+) proto.*$`)
	matches := routeRegex.FindAllStringSubmatch(output, -1)
	routes := make([]api.SystemNetworkRoute, 0, len(matches))

	for _, routeMatch := range matches {
		routes = append(routes, api.SystemNetworkRoute{
			To:     routeMatch[1],
			Via:    routeMatch[2],
			OnLink: slices.Contains(strings.Fields(routeMatch[0]), "onlink"),
		})
	}

	return routes, nil
}

// getDeviceVRF returns the name of the VRF a network device is enslaved to, if any.
func getDeviceVRF(dev string) string {
	link, err := netlink.LinkByName(dev)
	if err != nil || link.Attrs().MasterIndex == 0 {
		return ""
	}

	master, err := netlink.LinkByIndex(link.Attrs().MasterIndex)
	if err != nil {
		return ""
	}

	_, isVRF := master.(*netlink.Vrf)
	if !isVRF {
		return ""
	}

	return master.Attrs().Name
}

// getWireguardState runs various commands to gather wireguard state for a specific wireguard interface.
func getWireguardState(ctx context.Context, iface string) (api.SystemNetworkInterfaceState, error) {
	// Get IPs for the interface.
	ips, err := GetIPAddresses(ctx, iface)
	if err != nil {
		return api.SystemNetworkInterfaceState{}, err
	}

	// Get routes for the interface.
	routes, err := parseRoutes(ctx, iface)
	if err != nil {
		return api.SystemNetworkInterfaceState{}, err
	}

	// Get various details from networkctl. It would be better to use the json output
	// option, but that doesn't include everything we're interested in.
	output, err := subprocess.RunCommandContext(ctx, "networkctl", "status", "-s", resolveBridge(iface))
	if err != nil {
		return api.SystemNetworkInterfaceState{}, err
	}

	interfaceStateRegex := regexp.MustCompile(`State: (.+?) `)

	interfaceState := ""
	if len(interfaceStateRegex.FindStringSubmatch(output)) == 2 {
		interfaceState = interfaceStateRegex.FindStringSubmatch(output)[1]
	}

	mtuRegex := regexp.MustCompile(`MTU: (\d+)`)

	mtu, err := strconv.Atoi(mtuRegex.FindStringSubmatch(output)[1])
	if err != nil {
		return api.SystemNetworkInterfaceState{}, err
	}

	rxBytesRegex := regexp.MustCompile(`Rx Bytes: (.+)`)

	rxBytes, err := strconv.Atoi(rxBytesRegex.FindStringSubmatch(output)[1])
	if err != nil {
		return api.SystemNetworkInterfaceState{}, err
	}

	txBytesRegex := regexp.MustCompile(`Tx Bytes: (.+)`)

	txBytes, err := strconv.Atoi(txBytesRegex.FindStringSubmatch(output)[1])
	if err != nil {
		return api.SystemNetworkInterfaceState{}, err
	}

	rxErrorsRegex := regexp.MustCompile(`Rx Errors: (.+)`)

	rxErrors, err := strconv.Atoi(rxErrorsRegex.FindStringSubmatch(output)[1])
	if err != nil {
		return api.SystemNetworkInterfaceState{}, err
	}

	txErrorsRegex := regexp.MustCompile(`Tx Errors: (.+)`)

	txErrors, err := strconv.Atoi(txErrorsRegex.FindStringSubmatch(output)[1])
	if err != nil {
		return api.SystemNetworkInterfaceState{}, err
	}

	var (
		publicKey     string
		listeningPort int
		wgSections    []string
	)

	peers := []api.SystemNetworkWireguardPeerState{}

	if interfaceState != "off" {
		// Get various details from wg show output.
		output, err = subprocess.RunCommandContext(ctx, "wg", "show", resolveBridge(iface))
		if err != nil {
			return api.SystemNetworkInterfaceState{}, err
		}

		wgSections = strings.Split(output, "\n\n")
	}

	// Loop over sections of wg show and fill stats.
	for sectionIndex, section := range wgSections {
		if sectionIndex == 0 { //nolint:nestif
			publicKeyRegex := regexp.MustCompile(`  public key: (.+)`)
			content := publicKeyRegex.FindStringSubmatch(section)[1]
			publicKey = strings.TrimSuffix(content, "\n")

			listeningPortRegex := regexp.MustCompile(`  listening port: (.+)`)

			port, err := strconv.Atoi(listeningPortRegex.FindStringSubmatch(section)[1])
			if err != nil {
				return api.SystemNetworkInterfaceState{}, err
			}

			listeningPort = port
		} else {
			pubKeyRegex := regexp.MustCompile(`peer: (.+)`)

			pubKey := ""
			if len(pubKeyRegex.FindStringSubmatch(section)) == 2 {
				pubKey = pubKeyRegex.FindStringSubmatch(section)[1]
			}

			endPointRegex := regexp.MustCompile(`  endpoint: (.+)`)

			endPoint := ""
			if len(endPointRegex.FindStringSubmatch(section)) == 2 {
				endPoint = endPointRegex.FindStringSubmatch(section)[1]
			}

			handshakeRegex := regexp.MustCompile(`  latest handshake: (.+)`)

			handshake := ""
			if len(handshakeRegex.FindStringSubmatch(section)) == 2 {
				handshake = handshakeRegex.FindStringSubmatch(section)[1]
			}

			addressesRegex := regexp.MustCompile(`  allowed ips: (.+)`)
			addresses := strings.Split(strings.ReplaceAll(addressesRegex.FindStringSubmatch(section)[1], " ", ""), ",")

			transferRegex := regexp.MustCompile(`  transfer: (.+) received, (.+) sent`)
			transfer := transferRegex.FindStringSubmatch(section)

			rxStats := 0
			txStats := 0

			if transfer != nil {
				cleanValue := func(val string) string {
					var (
						fraction bool
						cleanVal strings.Builder
					)

					// Strip spaces and any fraction before handing it over to the Incus units parser.
					for _, chr := range []byte(val) {
						// Strip spaces.
						if chr == ' ' {
							continue
						}

						// Detect fractions.
						if chr == '.' {
							fraction = true

							continue
						}

						// Skip any integer after a fraction.
						_, err := strconv.Atoi(string([]byte{chr}))
						if err == nil && fraction {
							continue
						}

						// Keep the rest (leading integers and suffix).
						_, _ = cleanVal.Write([]byte{chr})
					}

					return cleanVal.String()
				}

				output, err := units.ParseByteSizeString(cleanValue(transfer[1]))
				if err != nil {
					return api.SystemNetworkInterfaceState{}, err
				}

				rxStats = int(output)

				output, err = units.ParseByteSizeString(cleanValue(transfer[2]))
				if err != nil {
					return api.SystemNetworkInterfaceState{}, err
				}

				txStats = int(output)
			}

			peers = append(peers, api.SystemNetworkWireguardPeerState{
				AllowedIPs:      addresses,
				EndPoint:        endPoint,
				LatestHandshake: handshake,
				PublicKey:       pubKey,
				Stats: api.SystemNetworkInterfaceStats{
					RXBytes:  rxStats,
					RXErrors: 0,
					TXBytes:  txStats,
					TXErrors: 0,
				},
			})
		}
	}

	return api.SystemNetworkInterfaceState{
		Type:      "wireguard",
		Addresses: ips,
		Routes:    routes,
		MTU:       mtu,
		Speed:     "unknown",
		State:     interfaceState,
		Stats: api.SystemNetworkInterfaceStats{
			RXBytes:  rxBytes,
			TXBytes:  txBytes,
			RXErrors: rxErrors,
			TXErrors: txErrors,
		},
		Wireguard: &api.SystemNetworkWireguardState{
			ListeningPort: listeningPort,
			PublicKey:     publicKey,
			Peers:         peers,
		},
	}, nil
}

// getInterfaceState runs various commands to gather network state for a specific interface.
func getInterfaceState(ctx context.Context, ifaceType string, iface string, hwaddr string, parent string, members map[string]api.SystemNetworkInterfaceState) (api.SystemNetworkInterfaceState, error) {
	// Get IPs for the interface.
	ips, err := GetIPAddresses(ctx, iface)
	if err != nil {
		return api.SystemNetworkInterfaceState{}, err
	}

	// Get routes for the interface.
	routes, err := parseRoutes(ctx, iface)
	if err != nil {
		return api.SystemNetworkInterfaceState{}, err
	}

	// Get various details from networkctl. It would be better to use the json output
	// option, but that doesn't include everything we're interested in.
	output, err := subprocess.RunCommandContext(ctx, "networkctl", "status", "-s", resolveBridge(iface))
	if err != nil {
		return api.SystemNetworkInterfaceState{}, err
	}

	interfaceStateRegex := regexp.MustCompile(`State: (.+?) `)

	interfaceState := ""
	if len(interfaceStateRegex.FindStringSubmatch(output)) == 2 {
		interfaceState = interfaceStateRegex.FindStringSubmatch(output)[1]
	}

	localMACRegex := regexp.MustCompile(`  Hardware Address: (.+)`)

	localMAC := ""
	if len(localMACRegex.FindStringSubmatch(output)) == 2 {
		localMAC = strings.Fields(localMACRegex.FindStringSubmatch(output)[1])[0]
	}

	remoteMACRegex := regexp.MustCompile(`Permanent Hardware Address: (.+)`)

	remoteMAC := ""
	if len(remoteMACRegex.FindStringSubmatch(output)) == 2 {
		remoteMAC = strings.Fields(remoteMACRegex.FindStringSubmatch(output)[1])[0]
	}

	mtuRegex := regexp.MustCompile(`MTU: (\d+)`)

	mtu, err := strconv.Atoi(mtuRegex.FindStringSubmatch(output)[1])
	if err != nil {
		return api.SystemNetworkInterfaceState{}, err
	}

	rxBytesRegex := regexp.MustCompile(`Rx Bytes: (.+)`)

	rxBytes, err := strconv.Atoi(rxBytesRegex.FindStringSubmatch(output)[1])
	if err != nil {
		return api.SystemNetworkInterfaceState{}, err
	}

	txBytesRegex := regexp.MustCompile(`Tx Bytes: (.+)`)

	txBytes, err := strconv.Atoi(txBytesRegex.FindStringSubmatch(output)[1])
	if err != nil {
		return api.SystemNetworkInterfaceState{}, err
	}

	rxErrorsRegex := regexp.MustCompile(`Rx Errors: (.+)`)

	rxErrors, err := strconv.Atoi(rxErrorsRegex.FindStringSubmatch(output)[1])
	if err != nil {
		return api.SystemNetworkInterfaceState{}, err
	}

	txErrorsRegex := regexp.MustCompile(`Tx Errors: (.+)`)

	txErrors, err := strconv.Atoi(txErrorsRegex.FindStringSubmatch(output)[1])
	if err != nil {
		return api.SystemNetworkInterfaceState{}, err
	}

	// Get the actual underlying device's speed; querying the veth device always
	// returns 10Gbps. Interfaces, bond members, and vlans directly on an interface
	// look at the actual device, while bonds and vlans on a bond look at the bond
	// device.
	var underlyingDevice string

	switch ifaceType {
	case "interface", "bond_member":
		underlyingDevice = "_p" + strings.ToLower(strings.ReplaceAll(hwaddr, ":", ""))
	case "bond", "physical", "loopback", "vrf", "vxlan":
		underlyingDevice = iface
	case "vlan":
		if hwaddr == "" {
			underlyingDevice = parent
		} else {
			underlyingDevice = "_p" + strings.ToLower(strings.ReplaceAll(hwaddr, ":", ""))
		}
	default:
		return api.SystemNetworkInterfaceState{}, errors.New("unknown interface type '" + ifaceType + "' for interface " + iface)
	}

	var speed string

	if interfaceState != "off" {
		// #nosec G304
		contents, err := os.ReadFile("/sys/class/net/" + underlyingDevice + "/speed")
		if err != nil {
			speed = "unknown"
		} else {
			speed = strings.TrimSuffix(string(contents), "\n")
		}
	}

	// Fetch any LLDP info.
	lldp := []api.SystemNetworkLLDPState{}

	if ifaceType == "interface" || ifaceType == "bond_member" {
		lldpIface := iface
		if ifaceType == "interface" {
			lldpIface = "_p" + strings.ToLower(strings.ReplaceAll(localMAC, ":", ""))
		}

		lldp, err = getLLDPInfo(ctx, lldpIface)
		if err != nil {
			return api.SystemNetworkInterfaceState{}, err
		}
	}

	// Get LACP info for a bond member.
	var lacp *api.SystemNetworkLACPState
	if ifaceType == "bond_member" {
		lacp = &api.SystemNetworkLACPState{
			LocalMAC:  localMAC,
			RemoteMAC: remoteMAC,
		}
	}

	return api.SystemNetworkInterfaceState{
		Type:      ifaceType,
		Addresses: ips,
		Hwaddr:    hwaddr,
		Routes:    routes,
		MTU:       mtu,
		Speed:     speed,
		State:     interfaceState,
		Stats: api.SystemNetworkInterfaceStats{
			RXBytes:  rxBytes,
			TXBytes:  txBytes,
			RXErrors: rxErrors,
			TXErrors: txErrors,
		},
		LLDP:    lldp,
		LACP:    lacp,
		Members: members,
	}, nil
}

// When dealing with a bridge, we can't just get its IP address or route. So,
// determine the "main" member corresponding to the physical NIC and return that
// device name instead. If the device isn't a bridge, return the original name
// unmodified.
func resolveBridge(iface string) string {
	_, err := os.ReadDir("/sys/class/net/" + iface + "/brif")
	if err != nil && errors.Is(err, os.ErrNotExist) {
		return iface
	}

	// VXLAN bridges have no host-side veth.
	_, err = os.Stat("/sys/class/net/" + vxlanDeviceName(iface))
	if err == nil {
		return iface
	}

	return "_v" + iface
}

// GetIPAddresses returns any non-link-local address for an interface.
func GetIPAddresses(ctx context.Context, iface string) ([]string, error) {
	ipAddressRegex := regexp.MustCompile(`inet6? (.+)/\d+ `)
	dev := resolveBridge(iface)

	output, err := subprocess.RunCommandContext(ctx, "ip", "address", "show", dev)
	if err != nil {
		// We typically expect to only attempt to get IP address(es) for interfaces
		// that exist, but if the user is in the middle of editing their configuration
		// we might be in an inconstant state. Rather than returning an error and
		// preventing the user from being able to correct things, log a warning and
		// return no IP addresses.
		if strings.Contains(err.Error(), `Device "`+dev+`" does not exist.`) {
			slog.WarnContext(ctx, "Failed to get IP address(es) for "+dev)

			return nil, nil
		}

		return nil, err
	}

	ret := []string{}
	matches := ipAddressRegex.FindAllStringSubmatch(output, -1)

	for _, addr := range matches {
		// Don't count link-local addresses.
		if strings.HasPrefix(addr[1], "169.254.") || strings.HasPrefix(addr[1], "fe80:") {
			continue
		}

		ret = append(ret, addr[1])
	}

	return ret, nil
}

// lldpModes returns the systemd-networkd LLDP= and EmitLLDP= values for an
// interface or bond. Receive-only mode listens for neighbors without announcing
// the system.
func lldpModes(lldp bool, receiveOnly bool) (string, string) {
	return strconv.FormatBool(lldp || receiveOnly), strconv.FormatBool(lldp && !receiveOnly)
}

// decodeLLDPCapabilities turns an LLDP capabilities bitmask into names.
func decodeLLDPCapabilities(mask uint16) []string {
	// IEEE 802.1AB system capabilities, in bit order.
	capabilities := []string{
		"other",
		"repeater",
		"bridge",
		"wlan-ap",
		"router",
		"telephone",
		"docsis",
		"station",
		"c-vlan",
		"s-vlan",
		"tpmr",
	}

	ret := []string{}

	for bit, name := range capabilities {
		if mask&(1<<bit) != 0 {
			ret = append(ret, name)
		}
	}

	return ret
}

// GetLLDPNeighbors returns the LLDP neighbors seen on a physical interface,
// identified by its MAC address.
func GetLLDPNeighbors(ctx context.Context, hwaddr string) ([]api.SystemNetworkLLDPState, error) {
	return getLLDPInfo(ctx, "_p"+strings.ToLower(strings.ReplaceAll(hwaddr, ":", "")))
}

// getLLDPInfo returns current LLDP information for the interface's underlying physical device.
func getLLDPInfo(ctx context.Context, iface string) ([]api.SystemNetworkLLDPState, error) {
	output, err := subprocess.RunCommandContext(ctx, "networkctl", "lldp", "--json=short", resolveBridge(iface))
	if err != nil {
		return nil, err
	}

	return parseLLDPInfo(output)
}

// parseLLDPInfo parses the output of "networkctl lldp --json=short" for a single interface.
func parseLLDPInfo(output string) ([]api.SystemNetworkLLDPState, error) {
	type lldpStruct struct {
		Neighbors []struct {
			InterfaceName string `json:"InterfaceName"` //nolint:tagliatelle
			Neighbors     []struct {
				SystemName          string  `json:"SystemName"`          //nolint:tagliatelle
				SystemDescription   string  `json:"SystemDescription"`   //nolint:tagliatelle
				ChassisID           string  `json:"ChassisID"`           //nolint:tagliatelle
				PortID              string  `json:"PortID"`              //nolint:tagliatelle
				PortDescription     string  `json:"PortDescription"`     //nolint:tagliatelle
				EnabledCapabilities *uint16 `json:"EnabledCapabilities"` //nolint:tagliatelle
				VLANID              int     `json:"VlanID"`              //nolint:tagliatelle
			} `json:"Neighbors"` //nolint:tagliatelle
		} `json:"Neighbors"` //nolint:tagliatelle
	}

	lldp := lldpStruct{}

	err := json.Unmarshal([]byte(output), &lldp)
	if err != nil {
		return nil, err
	}

	if len(lldp.Neighbors) == 0 {
		return nil, nil
	}

	ret := []api.SystemNetworkLLDPState{}

	for _, n := range lldp.Neighbors[0].Neighbors {
		var capabilities []string
		if n.EnabledCapabilities != nil {
			capabilities = decodeLLDPCapabilities(*n.EnabledCapabilities)
		}

		ret = append(ret, api.SystemNetworkLLDPState{
			Name:         n.SystemName,
			Description:  n.SystemDescription,
			ChassisID:    n.ChassisID,
			PortID:       n.PortID,
			Port:         n.PortDescription,
			Capabilities: capabilities,
			VLAN:         n.VLANID,
		})
	}

	return ret, nil
}

func generateHosts(_ context.Context, s *state.State) error {
	// Generate the /etc/hosts file.
	return os.WriteFile("/etc/hosts", fmt.Appendf([]byte{}, `127.0.0.1	localhost
127.0.1.1	%s

# The following lines are desirable for IPv6 capable hosts
::1     localhost ip6-localhost ip6-loopback
ff02::1 ip6-allnodes
ff02::2 ip6-allrouters
`, s.Hostname()), 0o644)
}

// generateNetworkConfiguration clears any existing configuration from /run/systemd/network/ and generates
// new config files from the supplied NetworkConfig struct.
func generateNetworkConfiguration(ctx context.Context, networkCfg *api.SystemNetworkConfig) error {
	// Remove any existing configuration.
	err := os.RemoveAll(systemd.SystemdNetworkConfigPath)
	if err != nil {
		return err
	}

	err = os.Mkdir(systemd.SystemdNetworkConfigPath, 0o755)
	if err != nil {
		return err
	}

	// Generate .link files.
	cfgs, err := generateLinkFileContents(ctx, *networkCfg)
	if err != nil {
		return err
	}

	for _, cfg := range cfgs {
		err := os.WriteFile(filepath.Join(systemd.SystemdNetworkConfigPath, cfg.Name), []byte(cfg.Contents), 0o644)
		if err != nil {
			return err
		}
	}

	// Generate .netdev files.
	cfgs, err = generateNetdevFileContents(*networkCfg)
	if err != nil {
		return err
	}

	for _, cfg := range cfgs {
		err := os.WriteFile(filepath.Join(systemd.SystemdNetworkConfigPath, cfg.Name), []byte(cfg.Contents), 0o644)
		if err != nil {
			return err
		}
	}

	// Generate .network files.
	cfgs, err = generateNetworkFileContents(ctx, *networkCfg)
	if err != nil {
		return err
	}

	for _, cfg := range cfgs {
		err := os.WriteFile(filepath.Join(systemd.SystemdNetworkConfigPath, cfg.Name), []byte(cfg.Contents), 0o644)
		if err != nil {
			return err
		}
	}

	// Generate systemd-timesyncd configuration if any timeservers are defined.
	if networkCfg.Time != nil && len(networkCfg.Time.NTPServers) > 0 {
		ntpCfg := "[Time]\nFallbackNTP=" + strings.Join(networkCfg.Time.NTPServers, " ") + "\n"

		err := os.WriteFile(systemd.SystemdTimesyncConfigFile, []byte(ntpCfg), 0o644)
		if err != nil {
			return err
		}
	} else {
		// If there's no NTP configuration, remove any old config file that might exist.
		_ = os.Remove(systemd.SystemdTimesyncConfigFile)
	}

	// Generate the systemd-resolved configuration for the DNS settings of the loopbacks.
	resolvedCfg := generateResolvedConfiguration(*networkCfg)
	if resolvedCfg != "" {
		err := os.MkdirAll(filepath.Dir(systemd.SystemdResolvedConfigFile), 0o755)
		if err != nil {
			return err
		}

		err = os.WriteFile(systemd.SystemdResolvedConfigFile, []byte(resolvedCfg), 0o644)
		if err != nil {
			return err
		}
	} else {
		// If no loopback has DNS settings, remove any old config file that might exist.
		_ = os.Remove(systemd.SystemdResolvedConfigFile)
	}

	// Generate the global systemd-networkd configuration.
	return writeOrRemove(systemd.SystemdNetworkdConfigFile, generateNetworkdConfiguration(networkCfg))
}

// generateResolvedConfiguration returns the global systemd-resolved configuration for the DNS
// settings of the loopbacks, or an empty string if no loopback has any.
//
// The settings can't be put on the loopback's own link: systemd-resolved sends the UDP queries for
// the name servers of a link out of that link, and a dummy device drops them.
func generateResolvedConfiguration(networkCfg api.SystemNetworkConfig) string {
	nameservers := []string{}
	searchDomains := []string{}

	for _, loopback := range networkCfg.Loopbacks {
		if loopback.DNS == nil {
			continue
		}

		nameservers = append(nameservers, loopback.DNS.Nameservers...)
		searchDomains = append(searchDomains, loopback.DNS.SearchDomains...)
	}

	if len(nameservers) == 0 && len(searchDomains) == 0 {
		return ""
	}

	var b strings.Builder

	_, _ = b.WriteString("[Resolve]\n")

	if len(nameservers) > 0 {
		_, _ = b.WriteString("DNS=" + strings.Join(nameservers, " ") + "\n")
	}

	if len(searchDomains) > 0 {
		_, _ = b.WriteString("Domains=" + strings.Join(searchDomains, " ") + "\n")
	}

	if networkCfg.DNS != nil && networkCfg.DNS.DNSOverTLS {
		_, _ = b.WriteString("DNSOverTLS=yes\n")
	}

	return b.String()
}

// generateNetworkdConfiguration returns the global systemd-networkd configuration, or an empty
// string if the defaults apply.
func generateNetworkdConfiguration(networkCfg *api.SystemNetworkConfig) string {
	if !networkCfg.Routing {
		return ""
	}

	// Keep systemd-networkd from turning forwarding off when it (re)configures a link.
	return "[Network]\nIPv4Forwarding=yes\nIPv6Forwarding=yes\n"
}

// writeOrRemove writes contents to a configuration file, or removes the file if contents is empty.
func writeOrRemove(path string, contents string) error {
	if contents == "" {
		err := os.Remove(path)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}

		return nil
	}

	err := os.MkdirAll(filepath.Dir(path), 0o755)
	if err != nil {
		return err
	}

	return os.WriteFile(path, []byte(contents), 0o644)
}

// routingSysctls are the kernel parameters for a host that routes traffic for its instances.
var routingSysctls = map[string]string{
	// Forward packets. Setting "all" also sets the default for new interfaces and, for IPv6,
	// makes the kernel ignore router advertisements, which systemd-networkd handles itself.
	"net/ipv4/conf/all/forwarding": "1",
	"net/ipv6/conf/all/forwarding": "1",

	// Loose reverse path filtering, as ECMP over several uplinks is asymmetric.
	"net/ipv4/conf/all/rp_filter":     "2",
	"net/ipv4/conf/default/rp_filter": "2",

	// Spread flows over ECMP next hops by layer 4 (5-tuple) rather than by address only.
	"net/ipv4/fib_multipath_hash_policy": "1",
	"net/ipv6/fib_multipath_hash_policy": "1",
}

// applyRoutingSysctls sets the kernel parameters for a host that routes traffic for its instances.
// Nothing is reset when routing is off, as Incus turns forwarding on for its own NAT bridges.
func applyRoutingSysctls(ctx context.Context, networkCfg *api.SystemNetworkConfig) error {
	if !networkCfg.Routing {
		return nil
	}

	for key, value := range routingSysctls {
		err := os.WriteFile(filepath.Join(systemd.SysctlPath, key), []byte(value), 0o644)
		if err != nil {
			return fmt.Errorf("failed to set sysctl %q: %w", key, err)
		}
	}

	slog.InfoContext(ctx, "Enabled routing")

	return nil
}

// WaitForServices waits for network services (currently DNS and NTP) to become available, unless
// IgnoreServiceChecks is set in the network configuration. At daemon startup, a failed DNS check
// is only logged.
func WaitForServices(ctx context.Context, networkCfg *api.SystemNetworkConfig, timeout time.Duration, isDaemonStartup bool) error {
	// Wait for network services (currently DNS and NTP) to become available unless
	// IgnoreServiceChecks is set to true in the network configuration.
	if !networkCfg.IgnoreServiceChecks {
		// Wait for DNS to be functional.
		err := waitForDNS(ctx, timeout)
		if err != nil {
			if !isDaemonStartup {
				return err
			}

			slog.WarnContext(ctx, "DNS check failed, system may have trouble resolving hostnames")
		}

		// (Re)start NTP time synchronization. Since we might be overriding the default fallback NTP servers,
		// the service is disabled by default and only started once we have performed the network (re)configuration.
		err = systemd.RestartUnit(ctx, "systemd-timesyncd")
		if err != nil {
			return err
		}

		// Wait up to 30 seconds for NTP synchronization, but don't fail if it doesn't happen.
		err = waitForSystemdTimesyncd(ctx, 30*time.Second)
		if err != nil {
			slog.WarnContext(ctx, "systemd-timesyncd failed to perform NTP synchronization, system time may be incorrect")
		}
	} else {
		slog.WarnContext(ctx, "IgnoreServiceChecks is set to true, not waiting for DNS and NTP before continuing system boot")

		// Attempt to start NTP time synchronization, but ignore any error.
		_ = systemd.StartUnit(ctx, "systemd-timesyncd")
	}

	return nil
}

// RefreshProvider refreshes the provider registration in the background.
func RefreshProvider(s *state.State, refresh func(context.Context, *state.State, ocapi.ServerSelfUpdateCause) error, delayRefreshCheck bool) {
	// Refresh registration, delaying by 30 seconds if needed to allow the provider to become available,
	// such as when IncusOS is self-hosting Operations Center.
	if refresh != nil {
		// #nosec G118
		go func() { //nolint:contextcheck
			if delayRefreshCheck {
				time.Sleep(30 * time.Second)
			}

			ctx, ctxCancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer ctxCancel()

			err := refresh(ctx, s, ocapi.ServerSelfUpdateCauseNetworkConfigChanged)
			if err != nil {
				slog.WarnContext(ctx, "Failed to refresh provider registration", "err", err)
			}
		}()
	}
}

// waitForUdevInterfaceRename waits up to a provided timeout for udev to pickup and process
// the renaming of interfaces. At system startup there's a small race between udev being fully
// started and our reconfiguring of the network, so we poll in a loop until we see the kernel
// has been notified of the rename.
func waitForUdevInterfaceRename(ctx context.Context, expectedInterfaces []expPhysDev, timeout time.Duration) error {
	endTime := time.Now().Add(timeout)
	missingInterfaces := []expPhysDev{}

	// udev only checks for changed .link files every few seconds, so force it to load the new ones.
	_, err := subprocess.RunCommandContext(ctx, "udevadm", "control", "--reload")
	if err != nil {
		return err
	}

	for {
		if time.Now().After(endTime) {
			missing := make([]string, 0, len(missingInterfaces))

			for _, dev := range missingInterfaces {
				missing = append(missing, dev.Name+" ("+dev.Hwaddr+")")
			}

			return errors.New("timed out waiting for configured network interfaces, missing interface(s): " + strings.Join(missing, ", "))
		}

		// Trigger udev rule update to pickup device names.
		_, err = subprocess.RunCommandContext(ctx, "udevadm", "trigger", "--action=add", "--subsystem-match=net")
		if err != nil {
			return err
		}

		// Wait for udev to be done processing the events.
		_, err = subprocess.RunCommandContext(ctx, "udevadm", "settle")
		if err != nil {
			return err
		}

		missingInterfaces = []expPhysDev{}

		// Check if the kernel has noticed the renaming of each of the expected
		// interfaces to the "_p<MAC address>" format.
		for _, dev := range expectedInterfaces {
			_, err = subprocess.RunCommandContext(ctx, "journalctl", "--since", "10 seconds ago", "-t", "kernel", "-g", dev.Interface+": renamed from ")
			if err != nil {
				missingInterfaces = append(missingInterfaces, dev)
			}
		}

		if len(missingInterfaces) == 0 {
			return nil
		}

		time.Sleep(500 * time.Millisecond)
	}
}

// waitForNetworkOnline waits up to a provided timeout for configured network interfaces,
// bonds, and vlans to configure their IP address(es) and come online.
func waitForNetworkOnline(ctx context.Context, networkCfg *api.SystemNetworkConfig, timeout time.Duration) error {
	isOnline := func(name string) (bool, bool) {
		output, err := subprocess.RunCommandContext(ctx, "networkctl", "status", resolveBridge(name))
		if err != nil {
			return false, true
		}

		return strings.Contains(output, "Online state: online"), strings.Contains(output, "Required For Online: yes")
	}

	hasAtLeastOneConfiguredIP := func(iface string) bool {
		ips, _ := GetIPAddresses(ctx, iface)

		return len(ips) > 0
	}

	endTime := time.Now().Add(timeout)

	devicesToCheck := []string{}

	needIPv6Delay := false

	for _, i := range networkCfg.Interfaces {
		// Link-local addresses do not count: GetIPAddresses ignores them.
		if !hasRoutableAddress(i.Addresses) {
			continue
		}

		if slices.Contains([]string{"ipv6", "both"}, i.RequiredForOnline) {
			needIPv6Delay = true
		}

		devicesToCheck = append(devicesToCheck, i.Name)
	}

	for _, b := range networkCfg.Bonds {
		// Link-local addresses do not count: GetIPAddresses ignores them.
		if !hasRoutableAddress(b.Addresses) {
			continue
		}

		if slices.Contains([]string{"ipv6", "both"}, b.RequiredForOnline) {
			needIPv6Delay = true
		}

		devicesToCheck = append(devicesToCheck, b.Name)
	}

	for _, v := range networkCfg.VLANs {
		// Link-local addresses do not count: GetIPAddresses ignores them.
		if !hasRoutableAddress(v.Addresses) {
			continue
		}

		if slices.Contains([]string{"ipv6", "both"}, v.RequiredForOnline) {
			needIPv6Delay = true
		}

		devicesToCheck = append(devicesToCheck, v.Name)
	}

	for {
		if time.Now().After(endTime) {
			return errors.New("timed out waiting for network to come online")
		}

		allDevicesOnline := true

		for _, name := range devicesToCheck {
			online, requiredOnline := isOnline(name)
			if !requiredOnline {
				continue
			}

			if !online || !hasAtLeastOneConfiguredIP(name) {
				allDevicesOnline = false

				break
			}
		}

		if allDevicesOnline {
			if needIPv6Delay {
				// Even with the interface configured to require IPv6
				// family connectivity, networkd will sometimes mark the interface as
				// online when IPv6 duplicate address detection is still running.
				//
				// This can lead to connectivity issues when IPv6 is
				// required, so add a 3s delay for DAD and related logic to complete.
				time.Sleep(3 * time.Second)
			}

			return nil
		}

		time.Sleep(500 * time.Millisecond)
	}
}

// waitForDNS waits up to a provided timeout for the system to be able to resolve DNS records.
func waitForDNS(ctx context.Context, timeout time.Duration) error {
	endTime := time.Now().Add(timeout)
	resolver := net.Resolver{}

	for {
		if time.Now().After(endTime) {
			return errors.New("timed out waiting for DNS to respond")
		}

		// Attempt to resolve linuxcontainers.org to see if the DNS server is functional.
		_, err := resolver.LookupIPAddr(ctx, "linuxcontainers.org")
		if err == nil {
			// Valid response received from the DNS server.
			return nil
		}

		var dnsErr *net.DNSError
		if errors.As(err, &dnsErr) && dnsErr.IsNotFound {
			// NXDOMAIN received from the DNS server.
			// We still consider this as functional as we are talking to a live (though likely isolated) DNS server.
			return nil
		}

		if strings.HasSuffix(err.Error(), ": server misbehaving") {
			// REFUSED received from the DNS server.
			// This won't trigger in case of network connection errors (ICMP reject, broken route or timeout).
			return nil
		}

		time.Sleep(500 * time.Millisecond)
	}
}

// waitForSystemdTimesyncd waits up to a provided timeout for systemd-timesyncd to
// perform an initial NTP synchronization.
func waitForSystemdTimesyncd(ctx context.Context, timeout time.Duration) error {
	startTime := time.Now()
	endTime := startTime.Add(timeout)

	restarted := false

	for {
		if time.Now().After(endTime) {
			return errors.New("timed out waiting for NTP synchronization")
		}

		// Check if systemd-timesyncd has performed its initial synchronization.
		_, err := subprocess.RunCommandContext(ctx, "journalctl", "--since", "10 seconds ago", "-u", "systemd-timesyncd", "-g", "Initial clock synchronization")
		if err == nil {
			return nil
		}

		// Restart systemd-timesyncd once halfway through. Restarting more often than its own
		// 10s reply timeout never lets a remote server answer and gets us rate limited by public servers.
		if !restarted && time.Since(startTime) > timeout/2 {
			restarted = true

			err = systemd.RestartUnit(ctx, "systemd-timesyncd")
			if err != nil {
				return err
			}
		}

		time.Sleep(500 * time.Millisecond)
	}
}

// generateLinkFileContents generates the contents of systemd.link files. Returns an array of ConfigFile structs.
// https://www.freedesktop.org/software/systemd/man/latest/systemd.link.html
func generateLinkFileContents(ctx context.Context, networkCfg api.SystemNetworkConfig) ([]networkdConfigFile, error) {
	t, err := template.ParseFS(templates, "templates/link.txt")
	if err != nil {
		return nil, err
	}

	ret := []networkdConfigFile{}

	var buf bytes.Buffer

	for _, i := range networkCfg.Interfaces {
		maxMTU, err := getMaxMTUForMAC(ctx, i.Hwaddr, i.MTU)
		if err != nil {
			return nil, err
		}

		strippedHwaddr := strings.ToLower(strings.ReplaceAll(i.Hwaddr, ":", ""))

		buf.Reset()

		err = t.Execute(&buf, linkFileVariables{
			Hwaddr:    i.Hwaddr,
			RandomMAC: true,
			Name:      strippedHwaddr,
			MTU:       maxMTU,
			Ethernet:  i.Ethernet,
		})
		if err != nil {
			return nil, err
		}

		ret = append(ret, networkdConfigFile{
			Name:     fmt.Sprintf("00-_p%s.link", strippedHwaddr),
			Contents: buf.String(),
		})
	}

	for _, b := range networkCfg.Bonds {
		for _, member := range b.Members {
			maxMTU, err := getMaxMTUForMAC(ctx, member, b.MTU)
			if err != nil {
				return nil, err
			}

			strippedHwaddr := strings.ToLower(strings.ReplaceAll(member, ":", ""))

			buf.Reset()

			err = t.Execute(&buf, linkFileVariables{
				Hwaddr:    member,
				RandomMAC: false,
				Name:      strippedHwaddr,
				MTU:       maxMTU,
				Ethernet:  b.Ethernet,
			})
			if err != nil {
				return nil, err
			}

			ret = append(ret, networkdConfigFile{
				Name:     fmt.Sprintf("01-_p%s.link", strippedHwaddr),
				Contents: buf.String(),
			})
		}
	}

	return ret, nil
}

// generateNetdevFileContents generates the contents of systemd.netdev files. Returns an array of networkdConfigFile structs.
// https://www.freedesktop.org/software/systemd/man/latest/systemd.netdev.html
func generateNetdevFileContents(networkCfg api.SystemNetworkConfig) ([]networkdConfigFile, error) {
	t, err := template.ParseFS(templates, "templates/netdev.txt")
	if err != nil {
		return nil, err
	}

	ret := make([]networkdConfigFile, 0, 2*len(networkCfg.Interfaces)+3*len(networkCfg.Bonds)+len(networkCfg.Wireguard))

	var buf bytes.Buffer

	// Create bridge and veth devices for each interface.
	for _, i := range networkCfg.Interfaces {
		// Bridge.
		buf.Reset()

		err := t.Execute(&buf, netdevFileVariables{
			Type:   "bridge",
			Name:   i.Name,
			Bridge: i.Bridge,
		})
		if err != nil {
			return nil, err
		}

		ret = append(ret, networkdConfigFile{
			Name:     fmt.Sprintf("10-%s.netdev", i.Name),
			Contents: buf.String(),
		})

		// veth.
		buf.Reset()

		err = t.Execute(&buf, netdevFileVariables{
			Type:           "veth",
			Name:           "_v" + i.Name,
			Hwaddr:         i.Hwaddr,
			StrippedHwaddr: strings.ToLower(strings.ReplaceAll(i.Hwaddr, ":", "")),
		})
		if err != nil {
			return nil, err
		}

		ret = append(ret, networkdConfigFile{
			Name:     fmt.Sprintf("10-_v%s.netdev", i.Name),
			Contents: buf.String(),
		})
	}

	// Create bond, bridge, and veth devices for each bond.
	for _, b := range networkCfg.Bonds {
		// Bond.
		buf.Reset()

		// Work on a copy of the options so defaults don't leak into the config.
		options := api.SystemNetworkBondOptions{}
		if b.Options != nil {
			options = *b.Options
		}

		if b.Mode == "802.3ad" {
			if options.TransmitHashPolicy == "" {
				options.TransmitHashPolicy = "layer3+4"
			}

			if options.LACPRate == "" {
				options.LACPRate = "fast"
			}
		}

		// Link monitoring, defaulting to MII monitoring at 100ms unless ARP monitoring is configured.
		if options.ARPInterval == 0 && options.MIIMonitorInterval == 0 {
			options.MIIMonitorInterval = 100
		}

		err := t.Execute(&buf, netdevFileVariables{
			Type:        "bond",
			Name:        "_b" + b.Name,
			BondMode:    b.Mode,
			BondOptions: &options,
		})
		if err != nil {
			return nil, err
		}

		ret = append(ret, networkdConfigFile{
			Name:     fmt.Sprintf("11-_b%s.netdev", b.Name),
			Contents: buf.String(),
		})

		// Bridge.
		buf.Reset()

		err = t.Execute(&buf, netdevFileVariables{
			Type:   "bridge",
			Name:   b.Name,
			Bridge: b.Bridge,
		})
		if err != nil {
			return nil, err
		}

		ret = append(ret, networkdConfigFile{
			Name:     fmt.Sprintf("11-%s.netdev", b.Name),
			Contents: buf.String(),
		})

		// veth.
		buf.Reset()

		bondMacAddr := b.Hwaddr
		if bondMacAddr == "" {
			bondMacAddr = b.Members[0]
		}

		err = t.Execute(&buf, netdevFileVariables{
			Type:           "veth",
			Name:           "_v" + b.Name,
			Hwaddr:         bondMacAddr,
			StrippedHwaddr: strings.ToLower(strings.ReplaceAll(bondMacAddr, ":", "")),
		})
		if err != nil {
			return nil, err
		}

		ret = append(ret, networkdConfigFile{
			Name:     fmt.Sprintf("11-_v%s.netdev", b.Name),
			Contents: buf.String(),
		})
	}

	// Create vlans.
	for _, v := range networkCfg.VLANs {
		buf.Reset()

		err := t.Execute(&buf, netdevFileVariables{
			Type:   "vlan",
			Name:   v.Name,
			VLANID: v.ID,
		})
		if err != nil {
			return nil, err
		}

		ret = append(ret, networkdConfigFile{
			Name:     fmt.Sprintf("12-%s.netdev", v.Name),
			Contents: buf.String(),
		})
	}

	// Create VRFs.
	for _, v := range networkCfg.VRFs {
		buf.Reset()

		err := t.Execute(&buf, netdevFileVariables{
			Type:     "vrf",
			Name:     v.Name,
			VRFTable: v.Table,
		})
		if err != nil {
			return nil, err
		}

		ret = append(ret, networkdConfigFile{
			Name:     fmt.Sprintf("09-%s.netdev", v.Name),
			Contents: buf.String(),
		})
	}

	// One VLAN-aware bridge with a single VXLAN device carries all VXLANs. The routing daemon sets the VLANs of
	// the VXLAN port and their VNIs.
	if networkCfg.VXLANBridge() != "" {
		vtep := networkCfg.VTEP

		buf.Reset()

		err := t.Execute(&buf, netdevFileVariables{
			Type:          "bridge",
			Name:          vtep.Bridge,
			MTU:           vtep.MTU,
			NoDefaultPVID: true,
		})
		if err != nil {
			return nil, err
		}

		ret = append(ret, networkdConfigFile{
			Name:     fmt.Sprintf("12-%s.netdev", vtep.Bridge),
			Contents: buf.String(),
		})

		buf.Reset()

		err = t.Execute(&buf, netdevFileVariables{
			Type:       "vxlan",
			Name:       vxlanDeviceName(vtep.Bridge),
			MTU:        vtep.MTU,
			VXLANLocal: vtep.Local,
			VXLANPort:  networkCfg.VXLANPort(),
		})
		if err != nil {
			return nil, err
		}

		ret = append(ret, networkdConfigFile{
			Name:     fmt.Sprintf("12-%s.netdev", vxlanDeviceName(vtep.Bridge)),
			Contents: buf.String(),
		})
	}

	// Create wireguard.
	for i, w := range networkCfg.Wireguard {
		buf.Reset()

		// Mark the tunnel's own traffic so it can bypass a default route going through it. In a VRF, the
		// default route is in the table of the VRF, which the tunnel's own traffic doesn't use.
		firewallMark := 0

		_, defaultRoutes := splitDefaultRoutes(w.Routes)
		if len(defaultRoutes) > 0 && w.VRF == "" {
			firewallMark = wireguardBaseTable + i
		}

		err := t.Execute(&buf, netdevFileVariables{
			Type:           "wireguard",
			Name:           w.Name,
			WGPrivateKey:   w.PrivateKey,
			WGPort:         w.Port,
			WGFirewallMark: firewallMark,
			WGPeers:        w.Peers,
		})
		if err != nil {
			return nil, err
		}

		ret = append(ret, networkdConfigFile{
			Name:     fmt.Sprintf("13-%s.netdev", w.Name),
			Contents: buf.String(),
		})
	}

	// Create the loopbacks as dummy devices. Their addresses aren't put on "lo", as systemd-resolved
	// doesn't send any DNS query while the only routable addresses are on "lo", as on a host that
	// only learns its routes through BGP.
	for _, loopback := range networkCfg.Loopbacks {
		ret = append(ret, networkdConfigFile{
			Name:     "08-" + loopback.Name + ".netdev",
			Contents: "[NetDev]\nName=" + loopback.Name + "\nKind=dummy\n",
		})
	}

	return ret, nil
}

// generateNetworkFileContents generates the contents of systemd.network files. Returns an array of networkdConfigFile structs.
// https://www.freedesktop.org/software/systemd/man/latest/systemd.network.html
func generateNetworkFileContents(ctx context.Context, networkCfg api.SystemNetworkConfig) ([]networkdConfigFile, error) { //nolint:revive
	// Common template used by veth-user, vlan, and wireguard.
	commonT, err := template.ParseFS(templates, "templates/network-common.txt")
	if err != nil {
		return nil, err
	}

	physicalT, err := template.ParseFS(templates, "templates/network-physical.txt")
	if err != nil {
		return nil, err
	}

	bondBridgeT, err := template.ParseFS(templates, "templates/network-bond-bridge.txt")
	if err != nil {
		return nil, err
	}

	ret := []networkdConfigFile{}

	var buf bytes.Buffer

	// Create networks for each interface and its bridge.
	for _, i := range networkCfg.Interfaces {
		maxMTU, err := getMaxMTUForMAC(ctx, i.Hwaddr, i.MTU)
		if err != nil {
			return nil, err
		}

		configuredMTU := i.MTU
		if configuredMTU == 0 {
			configuredMTU = 1500
		} else if configuredMTU > maxMTU {
			configuredMTU = maxMTU
		}

		// User side of veth device.
		buf.Reset()

		err = commonT.Execute(&buf, networkFileVariables{
			Type:              "veth-user",
			Name:              i.Name,
			RequiredForOnline: i.RequiredForOnline,
			MTU:               configuredMTU,
			VLANs:             networkCfg.VLANs,
			DNS:               networkCfg.DNS,
			TimeConfig:        networkCfg.Time,
			Addresses:         i.Addresses,
			Routes:            i.Routes,
			VRF:               i.VRF,
		})
		if err != nil {
			return nil, err
		}

		ret = append(ret, networkdConfigFile{
			Name:     fmt.Sprintf("20-_v%s.network", i.Name),
			Contents: buf.String(),
		})

		// Bridge side of veth device.
		buf.Reset()

		strippedHwaddr := strings.ToLower(strings.ReplaceAll(i.Hwaddr, ":", ""))

		err = bondBridgeT.Execute(&buf, networkFileVariables{
			Type:     "veth-bridge",
			Name:     strippedHwaddr,
			MTU:      maxMTU,
			Bridge:   i.Name,
			VLANTags: getVLANTags(i.Name, i.VLANTags, networkCfg.VLANs),
		})
		if err != nil {
			return nil, err
		}

		ret = append(ret, networkdConfigFile{
			Name:     fmt.Sprintf("20-_i%s.network", strippedHwaddr),
			Contents: buf.String(),
		})

		// Add underlying interface to bridge.
		buf.Reset()

		lldpReceive, lldpEmit := lldpModes(i.LLDP, i.LLDPReceiveOnly)

		err = physicalT.Execute(&buf, networkFileVariables{
			Name:        strippedHwaddr,
			Description: i.Name,
			MTU:         maxMTU,
			Bridge:      i.Name,
			LLDP:        lldpReceive,
			EmitLLDP:    lldpEmit,
			VLANTags:    getVLANTags(i.Name, i.VLANTags, networkCfg.VLANs),
		})
		if err != nil {
			return nil, err
		}

		ret = append(ret, networkdConfigFile{
			Name:     fmt.Sprintf("20-_p%s.network", strippedHwaddr),
			Contents: buf.String(),
		})

		// Bridge.
		buf.Reset()

		err = bondBridgeT.Execute(&buf, networkFileVariables{
			Type: "bridge",
			Name: i.Name,
			MTU:  maxMTU,
		})
		if err != nil {
			return nil, err
		}

		ret = append(ret, networkdConfigFile{
			Name:     fmt.Sprintf("20-%s.network", i.Name),
			Contents: buf.String(),
		})
	}

	// Create networks for each bond, its member(s), and its bridge.
	for _, b := range networkCfg.Bonds {
		maxMTU := capMTU(maxAllowedMTU, b.MTU)

		// Bond members.
		for index, member := range b.Members {
			mtu, err := getMaxMTUForMAC(ctx, member, b.MTU)
			if err != nil {
				return nil, err
			}

			// Set the maximum MTU for the bond to be the smallest of the member's
			// maximum MTU.
			if maxMTU > mtu {
				maxMTU = mtu
			}

			memberStrippedHwaddr := strings.ToLower(strings.ReplaceAll(member, ":", ""))

			buf.Reset()

			lldpReceive, lldpEmit := lldpModes(b.LLDP, b.LLDPReceiveOnly)

			err = physicalT.Execute(&buf, networkFileVariables{
				Name:        memberStrippedHwaddr,
				Description: b.Name,
				MTU:         mtu,
				Bond:        b.Name,
				LLDP:        lldpReceive,
				EmitLLDP:    lldpEmit,
			})
			if err != nil {
				return nil, err
			}

			ret = append(ret, networkdConfigFile{
				Name:     fmt.Sprintf("21-_b%s-dev%d.network", b.Name, index),
				Contents: buf.String(),
			})
		}

		configuredMTU := b.MTU
		if configuredMTU == 0 {
			configuredMTU = 1500
		} else if configuredMTU > maxMTU {
			configuredMTU = maxMTU
		}

		// User side of veth device.
		buf.Reset()

		err := commonT.Execute(&buf, networkFileVariables{
			Type:              "veth-user",
			Name:              b.Name,
			RequiredForOnline: b.RequiredForOnline,
			MTU:               configuredMTU,
			VLANs:             networkCfg.VLANs,
			DNS:               networkCfg.DNS,
			TimeConfig:        networkCfg.Time,
			Addresses:         b.Addresses,
			Routes:            b.Routes,
			VRF:               b.VRF,
		})
		if err != nil {
			return nil, err
		}

		ret = append(ret, networkdConfigFile{
			Name:     fmt.Sprintf("21-_v%s.network", b.Name),
			Contents: buf.String(),
		})

		// Bridge side of veth device.
		buf.Reset()

		bondMacAddr := b.Hwaddr
		if bondMacAddr == "" {
			bondMacAddr = b.Members[0]
		}

		strippedHwaddr := strings.ToLower(strings.ReplaceAll(bondMacAddr, ":", ""))

		err = bondBridgeT.Execute(&buf, networkFileVariables{
			Type:     "veth-bridge",
			Name:     strippedHwaddr,
			MTU:      maxMTU,
			Bridge:   b.Name,
			VLANTags: getVLANTags(b.Name, b.VLANTags, networkCfg.VLANs),
		})
		if err != nil {
			return nil, err
		}

		ret = append(ret, networkdConfigFile{
			Name:     fmt.Sprintf("21-_i%s.network", strippedHwaddr),
			Contents: buf.String(),
		})

		// Add bond to bridge.
		buf.Reset()

		err = bondBridgeT.Execute(&buf, networkFileVariables{
			Type:     "bond",
			Name:     b.Name,
			MTU:      maxMTU,
			Bridge:   b.Name,
			VLANTags: getVLANTags(b.Name, b.VLANTags, networkCfg.VLANs),
		})
		if err != nil {
			return nil, err
		}

		ret = append(ret, networkdConfigFile{
			Name:     fmt.Sprintf("21-_b%s.network", b.Name),
			Contents: buf.String(),
		})

		// Bridge.
		buf.Reset()

		err = bondBridgeT.Execute(&buf, networkFileVariables{
			Type: "bridge",
			Name: b.Name,
			MTU:  maxMTU,
		})
		if err != nil {
			return nil, err
		}

		ret = append(ret, networkdConfigFile{
			Name:     fmt.Sprintf("21-%s.network", b.Name),
			Contents: buf.String(),
		})
	}

	// Create network for each VLAN.
	for _, v := range networkCfg.VLANs {
		configuredMTU := v.MTU
		if configuredMTU == 0 {
			configuredMTU = 1500
		} else if configuredMTU > maxAllowedMTU {
			configuredMTU = maxAllowedMTU
		}

		buf.Reset()

		err := commonT.Execute(&buf, networkFileVariables{
			Type:              "vlan",
			Name:              v.Name,
			RequiredForOnline: v.RequiredForOnline,
			MTU:               configuredMTU,
			DNS:               networkCfg.DNS,
			TimeConfig:        networkCfg.Time,
			Addresses:         v.Addresses,
			Routes:            v.Routes,
			VRF:               v.VRF,
		})
		if err != nil {
			return nil, err
		}

		ret = append(ret, networkdConfigFile{
			Name:     fmt.Sprintf("22-%s.network", v.Name),
			Contents: buf.String(),
		})
	}

	// Create network for each Wireguard.
	for i, wg := range networkCfg.Wireguard {
		// Default to the IPv6 minimum MTU as it fits within any underlay.
		configuredMTU := wg.MTU
		if configuredMTU == 0 {
			configuredMTU = 1280
		} else if configuredMTU > maxAllowedMTU {
			configuredMTU = maxAllowedMTU
		}

		buf.Reset()

		// Default routes go to a dedicated table which the tunnel's own traffic skips. In a VRF, all routes
		// go to the table of the VRF, as the tunnel's own traffic stays in the default VRF.
		routes, defaultRoutes := splitDefaultRoutes(wg.Routes)
		if wg.VRF != "" {
			routes, defaultRoutes = wg.Routes, nil
		}

		err := commonT.Execute(&buf, networkFileVariables{
			Type:          "wireguard",
			Name:          wg.Name,
			MTU:           configuredMTU,
			Addresses:     wg.Addresses,
			Routes:        routes,
			DefaultRoutes: defaultRoutes,
			RouteTable:    wireguardBaseTable + i,
			RulePriority:  wireguardBaseRulePriority + 2*i,
			VRF:           wg.VRF,
		})
		if err != nil {
			return nil, err
		}

		ret = append(ret, networkdConfigFile{
			Name:     fmt.Sprintf("23-%s.network", wg.Name),
			Contents: buf.String(),
		})
	}

	// Create networks for the loopbacks.
	for _, loopback := range networkCfg.Loopbacks {
		buf.Reset()
		_, _ = buf.WriteString("[Match]\nName=" + loopback.Name + "\n\n[Link]\nRequiredForOnline=no\n\n[Network]\nLinkLocalAddressing=no\nConfigureWithoutCarrier=yes\n")

		if loopback.VRF != "" {
			_, _ = buf.WriteString("VRF=" + loopback.VRF + "\n")
		}

		for _, address := range loopback.Addresses {
			if loopback.VRF == "" {
				_, _ = buf.WriteString("Address=" + address + "\n")

				continue
			}

			// Don't add prefix routes for host addresses in a VRF: the prefix route and the local
			// route share the VRF's table, and the kernel then deletes the IPv6 local route when
			// systemd-networkd re-applies an existing address (such as after a restart).
			_, _ = buf.WriteString("\n[Address]\nAddress=" + address + "\nAddPrefixRoute=no\n")
		}

		ret = append(ret, networkdConfigFile{
			Name:     "24-" + loopback.Name + ".network",
			Contents: buf.String(),
		})
	}

	// Create a network for each VRF device to bring it up. Addresses for the VRF go on loopbacks in the VRF.
	for _, v := range networkCfg.VRFs {
		ret = append(ret, networkdConfigFile{
			Name:     fmt.Sprintf("25-%s.network", v.Name),
			Contents: vrfNetworkFileContents(v, networkCfg.VRFs),
		})
	}

	// Create network for the VXLAN bridge and its VXLAN port, which maps its VLANs to VNIs (VLANTunnel). Learning
	// on the port moves the MAC of a migrated instance off its old port.
	if networkCfg.VXLANBridge() != "" {
		bridge := networkCfg.VXLANBridge()

		buf.Reset()
		_, _ = buf.WriteString("[Match]\nName=" + bridge + "\n\n[Link]\nRequiredForOnline=no\n\n[Network]\nLinkLocalAddressing=no\nConfigureWithoutCarrier=yes\n")

		ret = append(ret, networkdConfigFile{
			Name:     fmt.Sprintf("26-%s.network", bridge),
			Contents: buf.String(),
		})

		buf.Reset()
		_, _ = buf.WriteString("[Match]\nName=" + vxlanDeviceName(bridge) + "\n\n[Link]\nRequiredForOnline=no\n\n[Network]\nBridge=" + bridge + "\nLinkLocalAddressing=no\nConfigureWithoutCarrier=yes\n\n[Bridge]\nLearning=yes\nVLANTunnel=yes\n")

		ret = append(ret, networkdConfigFile{
			Name:     fmt.Sprintf("26-%s.network", vxlanDeviceName(bridge)),
			Contents: buf.String(),
		})
	}

	return ret, nil
}

// wireguardBaseTable is the routing table and firewall mark of the first WireGuard interface.
const wireguardBaseTable = 51820

// vxlanDeviceName returns the name of the VXLAN device attached to the VXLAN bridge.
func vxlanDeviceName(name string) string {
	return "_x" + name
}

// wireguardBaseRulePriority is the priority of the first WireGuard routing policy rule, ahead of the main table.
const wireguardBaseRulePriority = 30000

// splitDefaultRoutes separates the default routes from the other routes.
func splitDefaultRoutes(routes []api.SystemNetworkRoute) ([]api.SystemNetworkRoute, []api.SystemNetworkRoute) {
	regular := []api.SystemNetworkRoute{}
	defaults := []api.SystemNetworkRoute{}

	for _, route := range routes {
		_, subnet, err := net.ParseCIDR(route.To)
		if err != nil {
			regular = append(regular, route)

			continue
		}

		ones, _ := subnet.Mask.Size()
		if ones == 0 {
			defaults = append(defaults, route)
		} else {
			regular = append(regular, route)
		}
	}

	return regular, defaults
}

func getVLANTags(devName string, additionalVLANTags []int, vlans []api.SystemNetworkVLAN) []int {
	vlanTags := []int{}

	// Add any additional VLAN tags.
	vlanTags = append(vlanTags, additionalVLANTags...)

	// Grab any relevant tags for this device from VLAN definitions.
	for _, vlan := range vlans {
		if vlan.Parent == devName {
			vlanTags = append(vlanTags, vlan.ID)
		}
	}

	// Sort and remove any duplicate tags.
	slices.Sort(vlanTags)

	return slices.Compact(vlanTags)
}

func cleanupStaleDevices(ctx context.Context, oldCfg *api.SystemNetworkConfig, newCfg *api.SystemNetworkConfig) error {
	deleteInterfaces := []string{}

	// Check for changed/deleted interfaces.
	for oldIndex := range oldCfg.Interfaces {
		newIndex := slices.IndexFunc(newCfg.Interfaces, func(i api.SystemNetworkInterface) bool {
			return oldCfg.Interfaces[oldIndex].Name == i.Name
		})

		// If not found, remove the existing interface (either deleted, or the device is now a bond or vlan).
		if newIndex < 0 {
			deleteInterfaces = append(deleteInterfaces, "_v"+oldCfg.Interfaces[oldIndex].Name, oldCfg.Interfaces[oldIndex].Name)

			continue
		}

		// Check if the interface's configuration has changed, ignoring fields which don't affect the devices.
		// LLDP only changes the physical device's network file, which systemd-networkd re-applies.
		oldIface := oldCfg.Interfaces[oldIndex]
		oldIface.FirewallRules, oldIface.Roles, oldIface.VLANTags = nil, nil, nil
		oldIface.LLDP, oldIface.LLDPReceiveOnly = false, false

		newIface := newCfg.Interfaces[newIndex]
		newIface.FirewallRules, newIface.Roles, newIface.VLANTags = nil, nil, nil
		newIface.LLDP, newIface.LLDPReceiveOnly = false, false

		oldConfig, err := json.Marshal(oldIface)
		if err != nil {
			return err
		}

		newConfig, err := json.Marshal(newIface)
		if err != nil {
			return err
		}

		if !bytes.Equal(oldConfig, newConfig) {
			deleteInterfaces = append(deleteInterfaces, "_v"+oldCfg.Interfaces[oldIndex].Name)

			if !isBridgeInUse(oldCfg.Interfaces[oldIndex].Name) {
				deleteInterfaces = append(deleteInterfaces, oldCfg.Interfaces[oldIndex].Name)
			}

			continue
		}
	}

	// Check for changed/deleted bonds.
	for oldIndex := range oldCfg.Bonds {
		newIndex := slices.IndexFunc(newCfg.Bonds, func(b api.SystemNetworkBond) bool {
			return oldCfg.Bonds[oldIndex].Name == b.Name
		})

		// If not found, remove the existing bond (either deleted, or the device is now an interface or vlan).
		if newIndex < 0 {
			deleteInterfaces = append(deleteInterfaces, "_b"+oldCfg.Bonds[oldIndex].Name, "_v"+oldCfg.Bonds[oldIndex].Name, oldCfg.Bonds[oldIndex].Name)

			continue
		}

		// Check if the bond's configuration has changed, ignoring fields which don't affect the devices.
		// LLDP only changes the members' network files, which systemd-networkd re-applies.
		oldBond := oldCfg.Bonds[oldIndex]
		oldBond.FirewallRules, oldBond.Roles, oldBond.VLANTags = nil, nil, nil
		oldBond.LLDP, oldBond.LLDPReceiveOnly = false, false

		newBond := newCfg.Bonds[newIndex]
		newBond.FirewallRules, newBond.Roles, newBond.VLANTags = nil, nil, nil
		newBond.LLDP, newBond.LLDPReceiveOnly = false, false

		oldConfig, err := json.Marshal(oldBond)
		if err != nil {
			return err
		}

		newConfig, err := json.Marshal(newBond)
		if err != nil {
			return err
		}

		if !bytes.Equal(oldConfig, newConfig) {
			deleteInterfaces = append(deleteInterfaces, "_b"+oldCfg.Bonds[oldIndex].Name, "_v"+oldCfg.Bonds[oldIndex].Name)

			if !isBridgeInUse(oldCfg.Bonds[oldIndex].Name) {
				deleteInterfaces = append(deleteInterfaces, oldCfg.Bonds[oldIndex].Name)
			}

			continue
		}
	}

	// Check for changed/deleted vlans.
	for oldIndex := range oldCfg.VLANs {
		newIndex := slices.IndexFunc(newCfg.VLANs, func(v api.SystemNetworkVLAN) bool {
			return oldCfg.VLANs[oldIndex].Name == v.Name
		})

		// If not found, remove the existing vlan (either deleted, or the device is now an interface or bond).
		if newIndex < 0 {
			deleteInterfaces = append(deleteInterfaces, oldCfg.VLANs[oldIndex].Name)

			continue
		}

		// Check if the vlan's configuration has changed.
		oldConfig, err := json.Marshal(oldCfg.VLANs[oldIndex])
		if err != nil {
			return err
		}

		newConfig, err := json.Marshal(newCfg.VLANs[newIndex])
		if err != nil {
			return err
		}

		if !bytes.Equal(oldConfig, newConfig) {
			deleteInterfaces = append(deleteInterfaces, oldCfg.VLANs[oldIndex].Name)

			continue
		}
	}

	// Check for changed/deleted wireguard.
	for oldIndex := range oldCfg.Wireguard {
		newIndex := slices.IndexFunc(newCfg.Wireguard, func(v api.SystemNetworkWireguard) bool {
			return oldCfg.Wireguard[oldIndex].Name == v.Name
		})

		// If not found, remove the existing wireguard.
		if newIndex < 0 {
			deleteInterfaces = append(deleteInterfaces, oldCfg.Wireguard[oldIndex].Name)

			continue
		}

		// Check if the wireguard configuration has changed.
		oldConfig, err := json.Marshal(oldCfg.Wireguard[oldIndex]) // #nosec G117
		if err != nil {
			return err
		}

		newConfig, err := json.Marshal(newCfg.Wireguard[newIndex]) // #nosec G117
		if err != nil {
			return err
		}

		if !bytes.Equal(oldConfig, newConfig) {
			deleteInterfaces = append(deleteInterfaces, oldCfg.Wireguard[oldIndex].Name)

			continue
		}
	}

	// Check for deleted loopbacks.
	for _, loopback := range oldCfg.Loopbacks {
		if !slices.ContainsFunc(newCfg.Loopbacks, func(l api.SystemNetworkLoopback) bool { return l.Name == loopback.Name }) {
			deleteInterfaces = append(deleteInterfaces, loopback.Name)
		}
	}

	// Check for changed/deleted VRFs. Their members get enslaved again when networkd restarts,
	// but devices not managed by IncusOS (such as Incus routed NICs) are left out of the VRF.
	for _, oldVRF := range oldCfg.VRFs {
		if !slices.ContainsFunc(newCfg.VRFs, func(v api.SystemNetworkVRF) bool {
			return v.Name == oldVRF.Name && v.Table == oldVRF.Table
		}) {
			deleteInterfaces = append(deleteInterfaces, oldVRF.Name)
		}
	}

	// Check for a changed/deleted VXLAN bridge. networkd can't change the address or port of an existing VXLAN
	// device, while the bridge is kept so that attached instances stay connected.
	oldBridge := oldCfg.VXLANBridge()
	newBridge := newCfg.VXLANBridge()

	if oldBridge != "" {
		if newBridge != oldBridge {
			deleteInterfaces = append(deleteInterfaces, vxlanDeviceName(oldBridge), oldBridge)
		} else if newCfg.VTEP.Local != oldCfg.VTEP.Local || newCfg.VXLANPort() != oldCfg.VXLANPort() {
			deleteInterfaces = append(deleteInterfaces, vxlanDeviceName(oldBridge))
		}
	}

	// Delete all the interfaces.
	if len(deleteInterfaces) > 0 {
		deleteNetworkDevice(ctx, deleteInterfaces...)
	}

	return nil
}

// isBridgeInUse checks if a bridge exists and only contains internal ports.
func isBridgeInUse(device string) bool {
	entries, err := os.ReadDir(filepath.Join("/sys/class/net", device))
	if err != nil {
		// Not an active interface.
		return false
	}

	isBridge := false
	isUsed := false

	for _, entry := range entries {
		name := entry.Name()

		if name == "bridge" && entry.IsDir() {
			isBridge = true

			continue
		}

		if strings.HasPrefix(name, "lower_") && !strings.HasPrefix(name, "lower__") {
			isUsed = true

			break
		}
	}

	return isBridge && isUsed
}

func deleteNetworkDevice(ctx context.Context, devices ...string) {
	for _, dev := range devices {
		// Ignore errors; when deconstructing a complex network setup we may have already
		// removed one end of a shared device, and we don't want to error out if we fail to
		// remove the other end.
		_, _ = subprocess.RunCommandContext(ctx, "networkctl", "delete", dev)
	}
}

// resolveMACs attempts to resolve any non-MAC looking value to a MAC address by treating the
// value of an interface name and attempting to query its MAC.
func resolveMACs(ctx context.Context, config *api.SystemNetworkConfig) error {
	hwaddrhRegex := regexp.MustCompile(`^[[:xdigit:]]{2}:[[:xdigit:]]{2}:[[:xdigit:]]{2}:[[:xdigit:]]{2}:[[:xdigit:]]{2}:[[:xdigit:]]{2}$`)

	for i := range len(config.Interfaces) {
		if !hwaddrhRegex.MatchString(config.Interfaces[i].Hwaddr) {
			hwaddr, err := getMacForInterface(ctx, config.Interfaces[i].Hwaddr)
			if err != nil {
				return fmt.Errorf("interface %d failed getting MAC for '%s': %s", i, config.Interfaces[i].Hwaddr, err.Error())
			}

			config.Interfaces[i].Hwaddr = hwaddr
		}
	}

	for i := range len(config.Bonds) {
		if config.Bonds[i].Hwaddr != "" && !hwaddrhRegex.MatchString(config.Bonds[i].Hwaddr) {
			hwaddr, err := getMacForInterface(ctx, config.Bonds[i].Hwaddr)
			if err != nil {
				return fmt.Errorf("bond %d failed getting MAC for '%s': %s", i, config.Bonds[i].Hwaddr, err.Error())
			}

			config.Bonds[i].Hwaddr = hwaddr
		}

		for j := range len(config.Bonds[i].Members) {
			if !hwaddrhRegex.MatchString(config.Bonds[i].Members[j]) {
				hwaddr, err := getMacForInterface(ctx, config.Bonds[i].Members[j])
				if err != nil {
					return fmt.Errorf("bond %d member %d failed getting MAC for '%s': %s", i, j, config.Bonds[i].Members[j], err.Error())
				}

				config.Bonds[i].Members[j] = hwaddr
			}
		}
	}

	return nil
}

// getMacForInterface attempts to query a give network interface and return its MAC address.
func getMacForInterface(ctx context.Context, iface string) (string, error) {
	macAddressRegex := regexp.MustCompile(`link/ether (.+) brd`)

	output, err := subprocess.RunCommandContext(ctx, "ip", "link", "show", iface)
	if err != nil {
		return "", err
	}

	match := macAddressRegex.FindAllStringSubmatch(output, -1)
	if len(match) != 1 {
		return "", errors.New("no MAC address found")
	}

	return match[0][1], nil
}

// maxAllowedMTU is the highest MTU that can be configured.
const maxAllowedMTU = 16384

// defaultMaxMTU is the MTU limit for physical devices and bridges when no higher MTU is configured.
const defaultMaxMTU = 9000

// capMTU limits the maximum MTU of a device to defaultMaxMTU. A higher configured MTU raises the
// limit, up to the maximum MTU of the device.
func capMTU(deviceMaxMTU int, configuredMTU int) int {
	return min(deviceMaxMTU, max(defaultMaxMTU, configuredMTU))
}

// Determine the MTU to use for a given device: its maximum MTU, limited by capMTU. Because
// device names can change, we use the underlying MAC when getting the maximum MTU.
func getMaxMTUForMAC(ctx context.Context, mac string, configuredMTU int) (int, error) {
	// To support testing, if an empty context is provided, return a
	// default unique maximum MTU.
	if ctx == context.TODO() {
		return max(9009, configuredMTU), nil
	}

	mtuRegex := regexp.MustCompile(strings.ToLower(mac) + ` .+? minmtu \d+ maxmtu (\d+)`)

	output, err := subprocess.RunCommandContext(ctx, "ip", "-d", "link")
	if err != nil {
		return -1, err
	}

	match := mtuRegex.FindAllStringSubmatch(output, -1)
	if len(match) == 0 {
		slog.WarnContext(ctx, "unable to determine maximum MTU for "+mac+", defaulting to 1500")

		return 1500, nil
	}

	mtu, err := strconv.Atoi(match[0][1])
	if err != nil {
		return -1, err
	}

	mtu = capMTU(mtu, configuredMTU)

	// Make sure the MTU isn't too small for IPv6.
	if mtu < 1280 {
		return -1, fmt.Errorf("maximum MTU of %d for %s is too small to support IPv6", mtu, mac)
	}

	return mtu, nil
}

func getExpectedNewPhysicalDevices(ctx context.Context, config *api.SystemNetworkConfig) []expPhysDev {
	devices := []expPhysDev{}
	ret := []expPhysDev{}

	// Get a list of all the expected "_p" physical devices referenced by the interfaces or bond
	// members in the given network configuration.
	for i := range config.Interfaces {
		devices = append(devices, expPhysDev{
			Name:      config.Interfaces[i].Name,
			Interface: "_p" + strings.ToLower(strings.ReplaceAll(config.Interfaces[i].Hwaddr, ":", "")),
			Hwaddr:    strings.ToLower(config.Interfaces[i].Hwaddr),
		})
	}

	for i := range config.Bonds {
		for j := range config.Bonds[i].Members {
			devices = append(devices, expPhysDev{
				Name:      config.Bonds[i].Name,
				Interface: "_p" + strings.ToLower(strings.ReplaceAll(config.Bonds[i].Members[j], ":", "")),
				Hwaddr:    strings.ToLower(config.Bonds[i].Members[j]),
			})
		}
	}

	// Check if the given device is already known to networkd; if not, add it to the list
	// of devices we need to wait for.
	for _, dev := range devices {
		_, err := subprocess.RunCommandContext(ctx, "networkctl", "status", dev.Interface)
		if err != nil {
			ret = append(ret, dev)
		}
	}

	return ret
}

func mangleUSBNICs(config *api.SystemNetworkConfig) {
	usbNICRegex := regexp.MustCompile(`^enx[[:xdigit:]]{12}$`)

	for i := range config.Interfaces {
		if usbNICRegex.MatchString(config.Interfaces[i].Name) {
			config.Interfaces[i].Name = strings.TrimPrefix(config.Interfaces[i].Name, "enx")
		}
	}
}

func checkWireguardPrivateKeys(ctx context.Context, networkCfg *api.SystemNetworkConfig) error {
	// Check for a private key for each wireguard.
	for index, wg := range networkCfg.Wireguard {
		// No private key defined generate one as this is required for wireguard.
		if wg.PrivateKey == "" {
			output, err := subprocess.RunCommandContext(ctx, "wg", "genkey")
			if err != nil {
				return err
			}

			networkCfg.Wireguard[index].PrivateKey = strings.Trim(output, "\n")
		}
	}

	return nil
}
