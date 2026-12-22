package applications

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	incusclient "github.com/lxc/incus/v7/client"
	incusapi "github.com/lxc/incus/v7/shared/api"
	"github.com/lxc/incus/v7/shared/subprocess"

	"github.com/lxc/incus-os/incus-osd/api"
	apiseed "github.com/lxc/incus-os/incus-osd/api/seed"
	"github.com/lxc/incus-os/incus-osd/internal/ceph"
	"github.com/lxc/incus-os/incus-osd/internal/ovn"
	"github.com/lxc/incus-os/incus-osd/internal/rest/response"
	"github.com/lxc/incus-os/incus-osd/internal/reverseproxy"
	"github.com/lxc/incus-os/incus-osd/internal/seed"
	"github.com/lxc/incus-os/incus-osd/internal/sso"
	"github.com/lxc/incus-os/incus-osd/internal/storage"
	"github.com/lxc/incus-os/incus-osd/internal/systemd"
)

// IncusOS supports both stable (aka "feature" or "monthly") and 7.0 LTS versions
// of the Incus application. When the application is loaded, the appropriate
// version constant defined below is used, which then sets the reported name and
// expected sysext filepath. The actual logic for initializing/starting/etc of the
// Incus application is currently identical regardless of version; down the road if
// needed code can refer to the "incusVersion" field to determine which version of
// Incus is running to properly handle any differences.
const (
	incusVersionStable = "incus"
	incusVersionLTS70  = "incus-lts-7.0"
)

type incus struct {
	common

	incusVersion string
}

// Action runs an application-specific action/task.
func (a *incus) Action(ctx context.Context, data api.ApplicationAction) error {
	switch data.Action {
	case "cluster-set-addresses":
		return a.clusterSetAddresses(ctx, data.Config)
	case "ceph-add-drive":
		return ceph.AddOSD(ctx, data.Config)
	case "ceph-initialize":
		return ceph.InitializeCephCluster(ctx, data.Config)
	case "ceph-refresh-images":
		return ceph.RefreshCephOCIImages(ctx, data.Config)
	case "ceph-remove-drive":
		return ceph.RemoveOSD(ctx, data.Config)
	case "ovn-initialize":
		return ovn.InitializeCluster(ctx, data.Config)
	case "ovn-refresh-images":
		return ovn.RefreshOCIImages(ctx, data.Config)
	case "reverse-proxy-configure":
		err := reverseproxy.ConfigureProxy(ctx, data.Config)
		if err != nil {
			return err
		}

		// The services need to know where they are now exposed.
		return sso.Sync(ctx)
	case "reverse-proxy-initialize":
		return reverseproxy.InitializeProxy(ctx, data.Config)
	case "reverse-proxy-refresh-images":
		err := reverseproxy.RefreshOCIImages(ctx, data.Config)
		if err != nil {
			return err
		}

		// The addresses of the proxy may have changed.
		return sso.Sync(ctx)
	case "sso-initialize":
		return sso.Initialize(ctx, data.Config)
	case "sso-refresh-images":
		return sso.RefreshOCIImages(ctx, data.Config)
	default:
		return errors.New("unsupported action '" + data.Action + "'")
	}
}

// AddTrustedCertificate adds a new trusted certificate to the application.
func (*incus) AddTrustedCertificate(_ context.Context, name string, cert string) error {
	// Connect to Incus.
	c, err := incusclient.ConnectIncusUnix("", nil)
	if err != nil {
		return err
	}

	// Add the certificate.
	req := incusapi.CertificatesPost{}
	req.Name = name
	req.Type = "client"
	req.Certificate = cert

	err = c.CreateCertificate(req)
	if err != nil {
		return err
	}

	return nil
}

// CanBeReplaced checks if it is possible to replace the installed application with an equivalent one.
func (a *incus) CanBeReplaced(ctx context.Context, otherAppName string) error {
	if a.Name() == otherAppName {
		return errors.New("can't replace application '" + a.Name() + "' with itself")
	}

	// Check if it's possible to switch application editions.
	switch a.Name() {
	case incusVersionStable:
		// Currently running stable, attempt to switch to LTS branch.
		if otherAppName != incusVersionLTS70 {
			return errors.New("unable to replace application '" + a.Name() + "' with '" + otherAppName + "': unsupported application")
		}

		// Get the current Incus application version.
		output, err := subprocess.RunCommandContext(ctx, "incus", "--version")
		if err != nil {
			return err
		}

		currentVersion := strings.TrimSuffix(output, "\n")

		if currentVersion != "7.0.0" {
			return errors.New("unable to replace application '" + a.Name() + "' with '" + otherAppName + "': current Incus version (" + currentVersion + ") is too new to rollback to older LTS branch")
		}
	case incusVersionLTS70:
		// Currently running LTS, attempt to switch to stable branch.
		if otherAppName != "incus" {
			return errors.New("can't replace application '" + a.Name() + "' with a non-Incus application")
		}

		// Nothing else to check; it's always possible to move from LTS to the current feature release.
	default:
		return errors.New("unable to check replacement of application '" + a.Name() + "': unsupported application branch")
	}

	// It is possible to replace the current Incus application.
	return nil
}

// Debug runs a debug action.
func (a *incus) Debug(ctx context.Context, data any) response.Response {
	req, ok := data.(*api.ApplicationAction)
	if !ok {
		return response.BadRequest(errors.New("invalid request data type"))
	}

	switch req.Action {
	case "get-logs":
		args := []string{"-zcf", "-", "/run/incus/", "/var/log/incus/"}

		logsPath, found := a.safeLogsVolumePath(ctx)
		if found {
			args = append(args, logsPath)
		}

		pr, pw := io.Pipe()

		go func() {
			_ = subprocess.RunCommandWithFds(ctx, nil, pw, "tar", args...)
			_ = pw.Close()
		}()

		return response.PipeResponse(pr)

	default:
		return response.NotImplemented(nil)
	}
}

// DebugStruct returns the struct to fill with debug request data.
func (*incus) DebugStruct() any {
	data := &api.ApplicationAction{}

	return data
}

// FactoryReset performs a full factory reset of the application.
func (a *incus) FactoryReset(ctx context.Context) error {
	// Stop the application.
	err := a.Stop(ctx)
	if err != nil {
		return err
	}

	// Have a failed reset be retried on the next startup.
	a.appState.Initialized = false

	err = a.state.Save()
	if err != nil {
		return err
	}

	// Wipe local configuration.
	err = a.WipeLocalData(ctx)
	if err != nil {
		return err
	}

	// Start the application.
	err = a.Start(ctx)
	if err != nil {
		return err
	}

	// Perform first start initialization.
	return a.Initialize(ctx)
}

func (a *incus) Get(ctx context.Context) (any, error) {
	// Update the managed Ceph service state.
	cephState, err := ceph.GetServiceState(ctx)
	if err != nil {
		return nil, err
	}

	a.state.Applications.Incus.State.Services.Ceph = *cephState

	// Update the managed OVN service state.
	ovnState, err := ovn.GetServiceState(ctx)
	if err != nil {
		return nil, err
	}

	a.state.Applications.Incus.State.Services.OVN = *ovnState

	// Update the managed reverse proxy state.
	reverseProxyState, err := reverseproxy.GetServiceState(ctx)
	if err != nil {
		return nil, err
	}

	a.state.Applications.Incus.State.Services.ReverseProxy = *reverseProxyState

	// Update the managed single sign-on service state.
	ssoState, err := sso.GetServiceState(ctx)
	if err != nil {
		return nil, err
	}

	a.state.Applications.Incus.State.Services.SSO = *ssoState

	return a.state.Applications.Incus, nil
}

// GetBackup returns a tar archive backup of the application's configuration and/or state.
func (*incus) GetBackup(archive io.Writer, _ bool) error {
	return createTarArchive("/var/lib/incus/", []string{"guestapi", "shmounts", "unix.socket"}, archive)
}

// GetClientCertificate returns the keypair for the client certificate.
func (a *incus) GetClientCertificate() (*tls.Certificate, error) {
	return a.getCertificate("server")
}

// GetListenAddress gets the address on which the application's API is listening.
func (*incus) GetListenAddress(ctx context.Context) (string, error) {
	// Set a timeout on the call as a socket-activated but failing incusd accepts connections without ever answering.
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	// Connect to Incus.
	c, err := incusclient.ConnectIncusUnixWithContext(ctx, "", nil)
	if err != nil {
		return "", err
	}

	// Get the current configuration.
	conf, _, err := c.GetServer()
	if err != nil {
		return "", err
	}

	return conf.Config["core.https_address"], nil
}

// GetServerCertificate returns the keypair for the server certificate.
func (a *incus) GetServerCertificate() (*tls.Certificate, error) {
	cert, err := a.getCertificate("cluster")
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}

		return a.getCertificate("server")
	}

	return cert, nil
}

// Initialize runs first time initialization.
func (a *incus) Initialize(ctx context.Context) error {
	// Get the preseed from the seed partition.
	incusSeed, err := seed.GetIncus(ctx)
	if err != nil && !seed.IsMissing(err) {
		return err
	}

	// If no seed, build one for auto-configuration.
	if incusSeed == nil {
		incusSeed = &apiseed.Incus{
			ApplyDefaults: true,
		}
	}

	// Connect to Incus.
	c, err := incusclient.ConnectIncusUnix("", nil)
	if err != nil {
		return err
	}

	// Push the preseed if one is present.
	if incusSeed.Preseed != nil {
		a.skipExistingLocalStorage(ctx, incusSeed.Preseed)

		err = c.ApplyServerPreseed(*incusSeed.Preseed)
		if err != nil {
			return err
		}
	}

	// Handle the defaults.
	if incusSeed.ApplyDefaults {
		err = a.applyDefaults(ctx, c)
		if err != nil {
			return err
		}
	}

	// Set listen address if not set.
	conf, etag, err := c.GetServer()
	if err != nil {
		return err
	}

	_, ok := conf.Config["core.https_address"]
	if !ok {
		conf.Config["core.https_address"] = ":8443"

		err = c.UpdateServer(conf.Writable(), etag)
		if err != nil {
			return err
		}
	}

	a.appState.Initialized = true

	return nil
}

// IsInstalled reports whether the application has been installed.
func (a *incus) IsInstalled() bool {
	return isInstalled(a.Name(), a.appState.Version)
}

// IsPrimary reports if the application is a primary application.
func (*incus) IsPrimary() bool {
	return true
}

// IsRunning reports if the application is currently running.
func (*incus) IsRunning(ctx context.Context) bool {
	return systemd.IsActive(ctx, "incus.service")
}

func (a *incus) Name() string {
	return a.incusVersion
}

// NeedsLateUpdateCheck reports if the application depends on a delayed provider update check.
func (*incus) NeedsLateUpdateCheck() bool {
	return false
}

// Restart restarts the main systemd unit.
func (*incus) Restart(ctx context.Context) error {
	return systemd.RestartUnit(ctx, "incus.service")
}

// RestoreBackup restores a tar archive backup of the application's configuration and/or state.
func (a *incus) RestoreBackup(archive io.Reader) error {
	err := extractTarArchive("/var/lib/incus/", []string{"incus-startup.service", "incus.socket", "incus.service", "incus-lxcfs.service"}, archive)
	if err != nil {
		return err
	}

	// Record when the application was restored.
	now := time.Now()
	a.appState.LastRestored = &now

	return nil
}

// SetFriendlyVersion records the friendly version.
func (a *incus) SetFriendlyVersion(ctx context.Context) error {
	output, err := subprocess.RunCommandContext(ctx, "incus", "--version")
	if err != nil {
		return err
	}

	a.appState.FriendlyVersion = strings.TrimSuffix(output, "\n") + " [" + a.appState.Version + "]"

	return nil
}

func (*incus) Struct() any {
	return &api.ApplicationIncus{}
}

// Start starts all the systemd units.
func (*incus) Start(ctx context.Context) error {
	// Refresh the system users.
	err := systemd.RefreshUsers(ctx)
	if err != nil {
		return err
	}

	// Refresh the sysctls.
	err = systemd.RestartUnit(ctx, "systemd-sysctl.service")
	if err != nil {
		return err
	}

	// Start the units.
	return systemd.StartUnit(ctx, "incus.socket", "incus-lxcfs.service", "incus-startup.service", "incus.service")
}

// Stop stops all the systemd units.
func (*incus) Stop(ctx context.Context) error {
	// Trigger a clean shutdown.
	err := systemd.StopUnit(ctx, "incus-startup.service")
	if err != nil {
		return err
	}

	// Stop the remaining units.
	err = systemd.StopUnit(ctx, "incus.service", "incus.socket", "incus-lxcfs.service")
	if err != nil {
		return err
	}

	return nil
}

// Update triggers a partial restart after an application update.
func (*incus) Update(ctx context.Context) error {
	// Refresh the system users.
	err := systemd.RefreshUsers(ctx)
	if err != nil {
		return err
	}

	// Reload the systemd daemon to pickup any service definition changes.
	err = systemd.ReloadDaemon(ctx)
	if err != nil {
		return err
	}

	// Restart the main unit.
	return systemd.RestartUnit(ctx, "incus.service")
}

func (a *incus) UpdateConfig(ctx context.Context, req any) error {
	newState, ok := req.(*api.ApplicationIncus)
	if !ok {
		return fmt.Errorf("request type \"%T\" isn't expected ApplicationIncus", req)
	}

	// Update the configuration.
	a.state.Applications.Incus.Config = newState.Config

	// Update /etc/default/incus.
	err := os.Remove("/etc/default/incus")
	if err != nil && !os.IsNotExist(err) {
		return err
	}

	// Write the daemon options to /etc/default/incus if needed.
	config := a.state.Applications.Incus.Config
	lines := []string{}

	incusArgs := []string{}

	if config.Logging.Debug {
		incusArgs = append(incusArgs, "--debug")
	}

	if config.Logging.Verbose {
		incusArgs = append(incusArgs, "--verbose")
	}

	if len(incusArgs) > 0 {
		lines = append(lines, `INCUS_OPTS="`+strings.Join(incusArgs, " ")+`"`)
	}

	lxcfsArgs := []string{}

	if config.LXCFS.CPUShares {
		lxcfsArgs = append(lxcfsArgs, "--enable-cfs")
	}

	if config.LXCFS.LoadAverage {
		lxcfsArgs = append(lxcfsArgs, "--enable-loadavg")
	}

	if len(lxcfsArgs) > 0 {
		lines = append(lines, `LXCFS_OPTS="`+strings.Join(lxcfsArgs, " ")+`"`)
	}

	if len(lines) > 0 {
		err = os.WriteFile("/etc/default/incus", []byte(strings.Join(lines, "\n")+"\n"), 0o644)
		if err != nil {
			return err
		}
	}

	// Save the state.
	err = a.state.Save()
	if err != nil {
		return err
	}

	// Restart the application.
	return a.Update(ctx)
}

// WipeLocalData removes local data created by the application.
func (*incus) WipeLocalData(_ context.Context) error {
	// Never delete the content of storage volumes that are still mounted.
	err := unmountBelow("/var/lib/incus/")
	if err != nil {
		return err
	}

	err = os.RemoveAll("/var/lib/incus/")
	if err != nil {
		return err
	}

	err = os.RemoveAll("/var/lib/incus-lxcfs/")
	if err != nil {
		return err
	}

	return os.RemoveAll("/var/log/incus/")
}

func (a *incus) applyDefaults(ctx context.Context, c incusclient.InstanceServer) error {
	// Get server configuration.
	serverConfig, serverConfigEtag, err := c.GetServer()
	if err != nil {
		return err
	}

	// Get the default profile.
	profileDefault, profileDefaultEtag, err := c.GetProfile("default")
	if err != nil {
		return err
	}

	if profileDefault.Devices == nil {
		profileDefault.Devices = map[string]map[string]string{}
	}

	// Check for storage pools.
	storagePools, err := c.GetStoragePoolNames()
	if err != nil {
		return err
	}

	// Check for networks.
	allNetworks, err := c.GetNetworks()
	if err != nil {
		return err
	}

	networks := []incusapi.Network{}

	for _, network := range allNetworks {
		if !network.Managed {
			continue
		}

		networks = append(networks, network)
	}

	// Create storage pools.
	if len(storagePools) == 0 && storage.PoolExists(ctx, "local") && !storage.DatasetExists(ctx, "local/incus") {
		// Create the local pool.
		err = c.CreateStoragePool(incusapi.StoragePoolsPost{
			Name:   "local",
			Driver: "zfs",
			StoragePoolPut: incusapi.StoragePoolPut{
				Config: map[string]string{
					"source": "local/incus",
				},
				Description: "Local storage pool (on system drive)",
			},
		})
		if err != nil {
			return err
		}

		// Set the incusos:use property on the newly created pool.
		_, err = subprocess.RunCommand("zfs", "set", "incusos:use=incus", "local/incus")
		if err != nil {
			return err
		}

		// Create the default volumes.
		for _, volName := range []string{"backups", "images", "logs"} {
			// Create the volume.
			err = c.CreateStoragePoolVolume("local", incusapi.StorageVolumesPost{
				Name:        volName,
				Type:        "custom",
				ContentType: "filesystem",
				StorageVolumePut: incusapi.StorageVolumePut{
					Description: "Volume holding system " + volName,
				},
			})
			if err != nil {
				return err
			}

			// Make use of it.
			serverConfig.Config[fmt.Sprintf("storage.%s_volume", volName)] = "local/" + volName
		}

		// Add to the default profile.
		profileDefault.Devices["root"] = map[string]string{
			"type": "disk",
			"path": "/",
			"pool": "local",
		}
	}

	// Create networks.
	if len(networks) == 0 {
		// Create the incusbr0 network.
		err = c.CreateNetwork(incusapi.NetworksPost{
			Name: "incusbr0",
			NetworkPut: incusapi.NetworkPut{
				Description: "Local network bridge (NAT)",
			},
		})
		if err != nil {
			return err
		}

		// Add to the default profile.
		profileDefault.Devices["eth0"] = map[string]string{
			"type":    "nic",
			"network": "incusbr0",
			"name":    "eth0",
		}

		// Add physical network entries for all interfaces listed with the instances role.
		for _, iface := range a.state.System.Network.State.GetInterfaceNamesByRole(api.SystemNetworkInterfaceRoleInstances) {
			// We only want to handle bridges.
			_, err := os.Stat("/sys/class/net/" + iface + "/bridge/")
			if err != nil {
				continue
			}

			// Create the physical network in Incus.
			err = c.CreateNetwork(incusapi.NetworksPost{
				Name: iface,
				Type: "physical",
				NetworkPut: incusapi.NetworkPut{
					Description: "Physical network interface (" + iface + ")",
					Config:      map[string]string{"parent": iface},
				},
			})
			if err != nil {
				return err
			}
		}
	}

	// Listen on the network by default.
	_, ok := serverConfig.Config["core.https_address"]
	if !ok {
		serverConfig.Config["core.https_address"] = ":8443"
	}

	// Apply default profile changes.
	err = c.UpdateProfile("default", profileDefault.Writable(), profileDefaultEtag)
	if err != nil {
		return err
	}

	// Apply server configuration.
	err = c.UpdateServer(serverConfig.Writable(), serverConfigEtag)
	if err != nil {
		return err
	}

	return nil
}

func (*incus) getCertificate(name string) (*tls.Certificate, error) {
	// Load the certificate.
	tlsCert, err := os.ReadFile("/var/lib/incus/" + name + ".crt")
	if err != nil {
		return nil, err
	}

	tlsKey, err := os.ReadFile("/var/lib/incus/" + name + ".key")
	if err != nil {
		return nil, err
	}

	// Put together a keypair.
	cert, err := tls.X509KeyPair(tlsCert, tlsKey)
	if err != nil {
		return nil, err
	}

	return &cert, nil
}

// safeLogsVolumePath returns the mount path of the volume holding the Incus logs, if any.
func (*incus) safeLogsVolumePath(ctx context.Context) (string, bool) {
	_, err := os.Lstat("/var/lib/incus/logs")
	if errors.Is(err, os.ErrNotExist) {
		return "", false
	}

	// this symlink will point at storage.logs_volume
	logsPath, err := filepath.EvalSymlinks("/var/lib/incus/logs")
	if err != nil {
		slog.WarnContext(ctx, "Failed to resolve the Incus logs symlink, not collecting the logs volume", "err", err)

		return "", false
	}

	poolsPath, err := filepath.EvalSymlinks("/var/lib/incus/storage-pools")
	if err != nil {
		slog.WarnContext(ctx, "Failed to resolve the Incus storage pools path, not collecting the logs volume", "err", err)

		return "", false
	}

	// Ensure that we are pointing at a custom volume, to avoid exfiltrating
	// unexpected paths:
	rel, err := filepath.Rel(poolsPath, logsPath)
	if err != nil {
		slog.WarnContext(ctx, "Failed to locate the Incus logs symlink target, not collecting the logs volume", "target", logsPath, "err", err)

		return "", false
	}

	fields := strings.Split(rel, string(filepath.Separator))
	if len(fields) != 3 || fields[0] == ".." || fields[1] != "custom" {
		slog.WarnContext(ctx, "Incus logs symlink doesn't point at a custom volume, refusing to follow it", "target", logsPath)

		return "", false
	}

	return logsPath, true
}

// skipExistingLocalStorage drops preseed entries relying on the local/incus dataset when it already exists.
func (*incus) skipExistingLocalStorage(ctx context.Context, preseed *incusapi.InitPreseed) {
	if !storage.DatasetExists(ctx, "local/incus") {
		return
	}

	// Skip the storage pools.
	pools := []string{}

	preseed.StoragePools = slices.DeleteFunc(preseed.StoragePools, func(pool incusapi.StoragePoolsPost) bool {
		source := pool.Config["source"]
		if pool.Driver != "zfs" || (source != "local/incus" && !strings.HasPrefix(source, "local/incus/")) {
			return false
		}

		slog.WarnContext(ctx, "Skipping storage pool as its dataset already exists", "pool", pool.Name, "source", source)

		pools = append(pools, pool.Name)

		return true
	})

	if len(pools) == 0 {
		return
	}

	// Skip their volumes.
	preseed.StorageVolumes = slices.DeleteFunc(preseed.StorageVolumes, func(volume incusapi.InitStorageVolumesProjectPost) bool {
		return slices.Contains(pools, volume.Pool)
	})

	// Skip the profile devices using them.
	for _, profile := range preseed.Profiles {
		maps.DeleteFunc(profile.Devices, func(_ string, device map[string]string) bool {
			return device["type"] == "disk" && slices.Contains(pools, device["pool"])
		})
	}

	// Skip the server volumes using them.
	maps.DeleteFunc(preseed.Config, func(key string, value string) bool {
		pool, _, _ := strings.Cut(value, "/")

		return strings.HasPrefix(key, "storage.") && strings.HasSuffix(key, "_volume") && slices.Contains(pools, pool)
	})
}
