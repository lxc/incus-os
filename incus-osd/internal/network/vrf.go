package network

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"

	"github.com/lxc/incus-os/incus-osd/api"
)

// vrfLocalRulePriority is the priority of the local table lookup while VRFs exist. It comes right after
// the l3mdev rule of the VRFs (priority 1000), and before all other policy rules, such as those of
// WireGuard default routes or of Tailscale. Those rules would otherwise send traffic for the addresses
// of the host to their tables.
const vrfLocalRulePriority = 1001

// vrfUnreachableMetric is the metric of the unreachable default routes in the VRF tables, as high as
// possible so that any other default route in the VRF takes precedence.
const vrfUnreachableMetric = 4278198272

// vrfNetworkFileContents returns the systemd-networkd configuration of a VRF device.
//
// A lookup that finds no route in a VRF table continues with the main table, so each VRF table gets an
// unreachable default route.
//
// The file also holds the routes of the VRF and the route leaks that use the VRF device:
//   - A route of the VRF with a type goes into the table of the VRF.
//   - A route of the VRF to the default VRF is a throw route in the table of the VRF. The lookup then
//     continues with the policy rules after the VRF rule, as in the default VRF. The most specific route
//     in the VRF table still wins.
//   - A route of another VRF to this VRF goes into the table of the other VRF, through this VRF device.
//     The kernel then looks up the destination again in the table of this VRF.
//   - A route of the default VRF into this VRF goes into the main table, through this VRF device.
func vrfNetworkFileContents(vrf api.SystemNetworkVRF, vrfs []api.SystemNetworkVRF) string {
	var contents strings.Builder

	_, _ = contents.WriteString("[Match]\nName=" + vrf.Name + "\n\n[Link]\nRequiredForOnline=no\n\n[Network]\nLinkLocalAddressing=no\nConfigureWithoutCarrier=yes\n")

	for _, destination := range []string{"0.0.0.0/0", "::/0"} {
		_, _ = fmt.Fprintf(&contents, "\n[Route]\nType=unreachable\nDestination=%s\nTable=%d\nMetric=%d\n", destination, vrf.Table, vrfUnreachableMetric)
	}

	for _, route := range vrf.Routes {
		switch {
		case route.Type != "":
			_, _ = fmt.Fprintf(&contents, "\n[Route]\nType=%s\nDestination=%s\nTable=%d\n", route.Type, route.To, vrf.Table)
		case route.VRF == api.SystemNetworkVRFDefault:
			_, _ = fmt.Fprintf(&contents, "\n[Route]\nType=throw\nDestination=%s\nTable=%d\n", route.To, vrf.Table)
		default:
			// A route to another VRF goes into the file of the other VRF device.
		}
	}

	for _, other := range vrfs {
		for _, route := range other.Routes {
			if route.VRF == vrf.Name {
				_, _ = fmt.Fprintf(&contents, "\n[Route]\nDestination=%s\nTable=%d\n", route.To, other.Table)
			}
		}
	}

	for _, destination := range vrf.DefaultVRFRoutes {
		_, _ = fmt.Fprintf(&contents, "\n[Route]\nDestination=%s\nTable=main\n", destination)
	}

	return contents.String()
}

// findLocalRule returns the rule of the given family that looks up the local table with the given priority.
func findLocalRule(family int, priority int) (*netlink.Rule, error) {
	rules, err := netlink.RuleList(family)
	if err != nil {
		return nil, err
	}

	index := slices.IndexFunc(rules, func(r netlink.Rule) bool {
		return r.Priority == priority && r.Table == unix.RT_TABLE_LOCAL
	})
	if index < 0 {
		return nil, nil //nolint:nilnil
	}

	return &rules[index], nil
}

// setLocalRulePriority moves the lookup of the local table to priority 0 (the kernel default) without VRFs,
// or after the l3mdev rule of the VRFs with them.
//
// The kernel looks up the local table before the l3mdev rule, so traffic received in a VRF would reach the
// addresses of the default VRF. The new rule is added before the old one is removed, so the local table is
// never missing from the lookup. Both rules use the kernel protocol, so systemd-networkd doesn't remove them
// as foreign rules.
func setLocalRulePriority(withVRFs bool) error {
	priority, oldPriority := 0, vrfLocalRulePriority
	if withVRFs {
		priority, oldPriority = vrfLocalRulePriority, 0
	}

	for _, family := range []int{netlink.FAMILY_V4, netlink.FAMILY_V6} {
		rule, err := findLocalRule(family, priority)
		if err != nil {
			return err
		}

		if rule == nil {
			rule = netlink.NewRule()
			rule.Family = family
			rule.Priority = priority
			rule.Table = unix.RT_TABLE_LOCAL
			rule.Protocol = unix.RTPROT_KERNEL

			err = netlink.RuleAdd(rule)
			if err != nil {
				return err
			}
		}

		oldRule, err := findLocalRule(family, oldPriority)
		if err != nil {
			return err
		}

		if oldRule != nil {
			err = netlink.RuleDel(oldRule)
			if err != nil {
				return err
			}
		}
	}

	return nil
}

// validateVRFRoutes checks the routes of the VRFs and the routes of the default VRF into them.
func validateVRFRoutes(vrfs []api.SystemNetworkVRF) error {
	// All VRFs share the main table for the routes of the default VRF into them.
	defaultVRFRoutes := map[netip.Prefix]string{}

	for index, vrf := range vrfs {
		if vrf.Name == api.SystemNetworkVRFDefault {
			return fmt.Errorf("vrf %d name '%s' is reserved for the default vrf", index, vrf.Name)
		}

		destinations := map[netip.Prefix]bool{}

		for routeIndex, route := range vrf.Routes {
			prefix, err := validateVRFRouteDestination(route.To)
			if err != nil {
				return fmt.Errorf("vrf '%s' route %d %s", vrf.Name, routeIndex, err.Error())
			}

			if destinations[prefix] {
				return fmt.Errorf("vrf '%s' route %d destination '%s' is a duplicate", vrf.Name, routeIndex, route.To)
			}

			destinations[prefix] = true

			switch {
			case route.Type != "" && route.VRF != "":
				return fmt.Errorf("vrf '%s' route %d can't have both a type and a vrf", vrf.Name, routeIndex)
			case route.Type != "":
				if !slices.Contains([]string{"blackhole", "unreachable", "prohibit"}, route.Type) {
					return fmt.Errorf("vrf '%s' route %d type '%s' must be one of blackhole, unreachable or prohibit", vrf.Name, routeIndex, route.Type)
				}
			case route.VRF == vrf.Name:
				return fmt.Errorf("vrf '%s' route %d can't point to its own vrf", vrf.Name, routeIndex)
			case route.VRF == api.SystemNetworkVRFDefault:
			case route.VRF != "":
				if !slices.ContainsFunc(vrfs, func(v api.SystemNetworkVRF) bool { return v.Name == route.VRF }) {
					return fmt.Errorf("vrf '%s' route %d vrf '%s' doesn't exist", vrf.Name, routeIndex, route.VRF)
				}
			default:
				return fmt.Errorf("vrf '%s' route %d needs a type or a vrf", vrf.Name, routeIndex)
			}
		}

		for routeIndex, destination := range vrf.DefaultVRFRoutes {
			prefix, err := validateVRFRouteDestination(destination)
			if err != nil {
				return fmt.Errorf("vrf '%s' default vrf route %d %s", vrf.Name, routeIndex, err.Error())
			}

			other, ok := defaultVRFRoutes[prefix]
			if ok {
				return fmt.Errorf("vrf '%s' default vrf route %d destination '%s' is already routed into vrf '%s'", vrf.Name, routeIndex, destination, other)
			}

			defaultVRFRoutes[prefix] = vrf.Name
		}
	}

	return nil
}

// validateVRFRouteDestination checks the destination of a VRF route. It must be a network address with its prefix length.
func validateVRFRouteDestination(destination string) (netip.Prefix, error) {
	prefix, err := netip.ParsePrefix(destination)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("invalid destination '%s', must provide a CIDR mask", destination)
	}

	if prefix != prefix.Masked() {
		return netip.Prefix{}, fmt.Errorf("destination '%s' must be a network address, such as '%s'", destination, prefix.Masked())
	}

	return prefix, nil
}
