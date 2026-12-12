package network

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lxc/incus-os/incus-osd/api"
)

func TestVRFRoutes(t *testing.T) {
	t.Parallel()

	newCfg := func() api.SystemNetworkConfig {
		return api.SystemNetworkConfig{
			Interfaces: []api.SystemNetworkInterface{
				{Name: "mgmt", Hwaddr: "AA:BB:CC:DD:EE:01", Addresses: []string{"10.0.0.10/24"}, Roles: []string{"management", "cluster"}},
				{Name: "uplink0", Hwaddr: "AA:BB:CC:DD:EE:02", Addresses: []string{"10.1.0.0/31"}, VRF: "cust"},
			},
			VRFs: []api.SystemNetworkVRF{
				{
					Name: "cust", Table: 100,
					Routes: []api.SystemNetworkVRFRoute{
						{To: "10.20.0.0/16", Type: "blackhole"},
						{To: "2001:db8:20::/48", Type: "unreachable"},
						{To: "10.99.0.0/24", VRF: "shared"},
						{To: "192.0.2.53/32", VRF: "default"},
					},
					DefaultVRFRoutes: []string{"10.255.1.0/24", "2001:db8:c0::/64"},
				},
				{
					Name: "shared", Table: 200,
					Routes: []api.SystemNetworkVRFRoute{{To: "10.255.1.0/24", VRF: "cust"}},
				},
			},
		}
	}

	cfg := newCfg()
	require.NoError(t, ValidateNetworkConfiguration(context.TODO(), &cfg, false))

	networks, err := generateNetworkFileContents(context.TODO(), cfg)
	require.NoError(t, err)

	contents := map[string]string{}
	for _, network := range networks {
		contents[network.Name] = network.Contents
	}

	unreachable := func(table int) string {
		return fmt.Sprintf("\n[Route]\nType=unreachable\nDestination=0.0.0.0/0\nTable=%d\nMetric=4278198272\n\n[Route]\nType=unreachable\nDestination=::/0\nTable=%d\nMetric=4278198272\n", table, table)
	}

	header := func(name string) string {
		return "[Match]\nName=" + name + "\n\n[Link]\nRequiredForOnline=no\n\n[Network]\nLinkLocalAddressing=no\nConfigureWithoutCarrier=yes\n"
	}

	// Typed routes and the throw route to the default VRF go into the table of the VRF, the route of the
	// shared VRF into cust goes into table 200 through the cust device, and the default VRF routes go into the
	// main table through the cust device.
	require.Equal(t, header("cust")+unreachable(100)+
		"\n[Route]\nType=blackhole\nDestination=10.20.0.0/16\nTable=100\n"+
		"\n[Route]\nType=unreachable\nDestination=2001:db8:20::/48\nTable=100\n"+
		"\n[Route]\nType=throw\nDestination=192.0.2.53/32\nTable=100\n"+
		"\n[Route]\nDestination=10.255.1.0/24\nTable=200\n"+
		"\n[Route]\nDestination=10.255.1.0/24\nTable=main\n"+
		"\n[Route]\nDestination=2001:db8:c0::/64\nTable=main\n", contents["25-cust.network"])

	// The route of cust into the shared VRF goes into table 100 through the shared device.
	require.Equal(t, header("shared")+unreachable(200)+"\n[Route]\nDestination=10.99.0.0/24\nTable=100\n", contents["25-shared.network"])

	// Invalid routes.
	for _, tc := range []struct {
		name   string
		modify func(cfg *api.SystemNetworkConfig)
		err    string
	}{
		{"vrf named default", func(cfg *api.SystemNetworkConfig) {
			cfg.VRFs[1].Name = "default"
			cfg.VRFs[0].Routes = nil
		}, "vrf 1 name 'default' is reserved for the default vrf"},
		{"invalid destination", func(cfg *api.SystemNetworkConfig) { cfg.VRFs[0].Routes[0].To = "10.20.0.0" }, "vrf 'cust' route 0 invalid destination '10.20.0.0', must provide a CIDR mask"},
		{"host bits in destination", func(cfg *api.SystemNetworkConfig) { cfg.VRFs[0].Routes[0].To = "10.20.0.1/16" }, "vrf 'cust' route 0 destination '10.20.0.1/16' must be a network address, such as '10.20.0.0/16'"},
		{"duplicate destination", func(cfg *api.SystemNetworkConfig) { cfg.VRFs[0].Routes[1].To = "10.20.0.0/16" }, "vrf 'cust' route 1 destination '10.20.0.0/16' is a duplicate"},
		{"type and vrf", func(cfg *api.SystemNetworkConfig) { cfg.VRFs[0].Routes[0].VRF = "shared" }, "vrf 'cust' route 0 can't have both a type and a vrf"},
		{"no type or vrf", func(cfg *api.SystemNetworkConfig) { cfg.VRFs[0].Routes[0].Type = "" }, "vrf 'cust' route 0 needs a type or a vrf"},
		{"invalid type", func(cfg *api.SystemNetworkConfig) { cfg.VRFs[0].Routes[0].Type = "throw" }, "vrf 'cust' route 0 type 'throw' must be one of blackhole, unreachable or prohibit"},
		{"own vrf", func(cfg *api.SystemNetworkConfig) { cfg.VRFs[0].Routes[2].VRF = "cust" }, "vrf 'cust' route 2 can't point to its own vrf"},
		{"missing vrf", func(cfg *api.SystemNetworkConfig) { cfg.VRFs[0].Routes[2].VRF = "other" }, "vrf 'cust' route 2 vrf 'other' doesn't exist"},
		{"invalid default vrf route", func(cfg *api.SystemNetworkConfig) { cfg.VRFs[0].DefaultVRFRoutes[0] = "10.255.1.1/24" }, "vrf 'cust' default vrf route 0 destination '10.255.1.1/24' must be a network address, such as '10.255.1.0/24'"},
		{"default vrf route into two vrfs", func(cfg *api.SystemNetworkConfig) { cfg.VRFs[1].DefaultVRFRoutes = []string{"10.255.1.0/24"} }, "vrf 'shared' default vrf route 0 destination '10.255.1.0/24' is already routed into vrf 'cust'"},
	} {
		cfg := newCfg()
		tc.modify(&cfg)
		require.EqualError(t, ValidateNetworkConfiguration(context.TODO(), &cfg, false), tc.err, tc.name)
	}
}
