package applications

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	incusclient "github.com/lxc/incus/v7/client"
	incusapi "github.com/lxc/incus/v7/shared/api"

	"github.com/lxc/incus-os/incus-osd/api"
)

// birdEVPNIncusCache keeps the last Incus networks seen, so that BIRD keeps its EVPN protocols while Incus is
// down (at boot, or while it restarts).
const birdEVPNIncusCache = birdConfigDir + "incus-networks.json"

// incusEVPNNetworks are the VXLANs Incus manages: a vtep network and the evpn networks on it, with their route
// targets.
type incusEVPNNetworks struct {
	VTEP   string                   `json:"vtep"`
	Local  string                   `json:"local"`
	VXLANs []api.SystemNetworkVXLAN `json:"vxlans"`

	// AS number of the automatic route targets (vtep evpn.route_target.asn), 0 if not set.
	RouteTargetASN uint32 `json:"route_target_asn,omitempty"`

	// Route targets set on the evpn networks (evpn.route_target), by network name.
	RouteTargets map[string]string `json:"route_targets,omitempty"`
}

// incusEVPNMode reports whether the VXLANs come from Incus: the network configuration has a VTEP for the
// address and firewall, but no VXLANs of its own.
func incusEVPNMode(netCfg *api.SystemNetworkConfig) bool {
	return netCfg != nil && netCfg.VTEP != nil && netCfg.VTEP.Local != "" && len(netCfg.VXLANs) == 0
}

// fetchIncusEVPNNetworks reads the first vtep network (by name) and the created evpn networks on it from the local
// Incus. The vtep network is in the default project, and the evpn networks can be in any project.
func fetchIncusEVPNNetworks(ctx context.Context) (*incusEVPNNetworks, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	c, err := incusclient.ConnectIncusUnixWithContext(ctx, "", nil)
	if err != nil {
		return nil, err
	}

	defer c.Disconnect()

	networks, err := c.GetNetworksAllProjects()
	if err != nil {
		return nil, err
	}

	slices.SortFunc(networks, func(a, b incusapi.Network) int {
		return strings.Compare(incusEVPNNetworkName(a), incusEVPNNetworkName(b))
	})

	ret := &incusEVPNNetworks{VXLANs: []api.SystemNetworkVXLAN{}, RouteTargets: map[string]string{}}

	// A network that is only unavailable on this host (its device couldn't be set up yet) still counts: dropping
	// its protocols would lose them until the next change.
	usable := func(n incusapi.Network) bool {
		return n.Status == incusapi.NetworkStatusCreated || n.Status == incusapi.NetworkStatusUnavailable
	}

	for _, n := range networks {
		if n.Type == "vtep" && n.Project == incusapi.ProjectDefaultName && usable(n) {
			ret.VTEP = n.Name
			ret.Local = n.Config["local"]

			asn, err := strconv.ParseUint(n.Config["evpn.route_target.asn"], 10, 32)
			if err == nil {
				ret.RouteTargetASN = uint32(asn)
			}

			break
		}
	}

	if ret.VTEP == "" {
		return ret, nil
	}

	for _, n := range networks {
		if n.Type != "evpn" || !usable(n) || n.Config["network"] != ret.VTEP {
			continue
		}

		vni, err := strconv.Atoi(n.Config["vxlan.vni"])
		if err != nil {
			continue
		}

		vlan, err := strconv.Atoi(n.Config["vxlan.vlan"])
		if err != nil {
			continue
		}

		name := incusEVPNNetworkName(n)

		ret.VXLANs = append(ret.VXLANs, api.SystemNetworkVXLAN{Name: name, VNI: vni, VLAN: vlan})

		if n.Config["evpn.route_target"] != "" {
			ret.RouteTargets[name] = n.Config["evpn.route_target"]
		}
	}

	return ret, nil
}

// loadIncusEVPNNetworks returns the Incus networks, or the cached ones when Incus can't be reached.
func loadIncusEVPNNetworks(ctx context.Context) *incusEVPNNetworks {
	networks, err := fetchIncusEVPNNetworks(ctx)
	if err == nil {
		data, err := json.Marshal(networks)
		if err == nil {
			old, _ := os.ReadFile(birdEVPNIncusCache)
			if !bytes.Equal(old, data) {
				_ = os.MkdirAll(birdConfigDir, 0o700)
				_ = os.WriteFile(birdEVPNIncusCache, data, 0o600)
			}
		}

		return networks
	}

	data, err := os.ReadFile(birdEVPNIncusCache)
	if err != nil {
		return nil
	}

	cached := &incusEVPNNetworks{}

	err = json.Unmarshal(data, cached)
	if err != nil {
		return nil
	}

	return cached
}

// birdEVPNSourceFor returns where the VXLANs of a network configuration come from.
func birdEVPNSourceFor(ctx context.Context, netCfg *api.SystemNetworkConfig) birdEVPNSource {
	if !incusEVPNMode(netCfg) {
		return birdEVPNSource{netCfg: netCfg, tunnelPrefix: "_x"}
	}

	cfg := *netCfg
	vtep := *netCfg.VTEP
	src := birdEVPNSource{tunnelPrefix: "vx-", incus: true}

	networks := loadIncusEVPNNetworks(ctx)
	if networks != nil && networks.VTEP != "" {
		vtep.Bridge = networks.VTEP
		if networks.Local != "" {
			vtep.Local = networks.Local
		}

		cfg.VXLANs = networks.VXLANs
		src.routeTargetASN = networks.RouteTargetASN
		src.routeTargets = networks.RouteTargets
	}

	cfg.VTEP = &vtep
	src.netCfg = &cfg

	return src
}

var birdEVPNWatchOnce sync.Once

// watchIncusEVPN follows the Incus networks every 10 seconds and reconfigures BIRD when the generated
// configuration changes.
func (b *bird) watchIncusEVPN() {
	birdEVPNWatchOnce.Do(func() {
		go func() {
			ticker := time.NewTicker(10 * time.Second)
			defer ticker.Stop()

			for range ticker.C {
				b.refreshFromIncus(context.Background())
			}
		}()
	})
}

// refreshFromIncus regenerates bird.conf from the Incus networks and applies it if it changed.
func (b *bird) refreshFromIncus(ctx context.Context) {
	s := b.state
	if s.Applications.Bird.Config.EVPN == nil || !incusEVPNMode(s.System.Network.Config) || !b.IsRunning(ctx) {
		return
	}

	changed, err := b.refresh(ctx)
	if err != nil {
		slog.WarnContext(ctx, "Failed applying the BIRD EVPN configuration from Incus", "err", err)

		return
	}

	if changed {
		slog.InfoContext(ctx, "Updated the BIRD EVPN configuration from the Incus networks")
	}
}

// incusEVPNNetworkName returns the name of the BIRD protocols of an Incus network. A network in the default project
// keeps its name. A network in another project gets the project as a prefix, as two projects can have a network
// with the same name.
func incusEVPNNetworkName(n incusapi.Network) string {
	if n.Project == "" || n.Project == incusapi.ProjectDefaultName {
		return n.Name
	}

	return n.Project + "." + n.Name
}
