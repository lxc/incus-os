package network

import (
	"fmt"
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
func vrfNetworkFileContents(vrf api.SystemNetworkVRF) string {
	var contents strings.Builder

	_, _ = contents.WriteString("[Match]\nName=" + vrf.Name + "\n\n[Link]\nRequiredForOnline=no\n\n[Network]\nLinkLocalAddressing=no\nConfigureWithoutCarrier=yes\n")

	for _, destination := range []string{"0.0.0.0/0", "::/0"} {
		_, _ = fmt.Fprintf(&contents, "\n[Route]\nType=unreachable\nDestination=%s\nTable=%d\nMetric=%d\n", destination, vrf.Table, vrfUnreachableMetric)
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
