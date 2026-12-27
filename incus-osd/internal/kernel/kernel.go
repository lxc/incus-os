package kernel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lxc/incus/v7/shared/subprocess"
	"github.com/lxc/incus/v7/shared/units"
	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"

	"github.com/lxc/incus-os/incus-osd/api"
	"github.com/lxc/incus-os/incus-osd/internal/systemd"
)

// ApplyKernelConfiguration updates various parts of the kernel configuration. A reboot
// may be required to fully apply the changes.
func ApplyKernelConfiguration(ctx context.Context, config api.SystemKernelConfig) error {
	// Update the list of blacklisted kernel modules.
	err := updateBlacklistModules(config.BlacklistModules)
	if err != nil {
		return err
	}

	// Update network sysctl configuration.
	err = updateSysctlConfig(ctx, config.Network, config.Memory)
	if err != nil {
		return err
	}

	// Update the transparent hugepages mode and the GPU memory limit.
	gpuMemoryLimit := ""
	transparentHugepages := ""

	if config.Memory != nil {
		gpuMemoryLimit = config.Memory.GPUMemoryLimit
		transparentHugepages = config.Memory.TransparentHugepages
	}

	err = applyTransparentHugepages(transparentHugepages)
	if err != nil {
		return err
	}

	err = applyGPUMemoryLimit(gpuMemoryLimit)
	if err != nil {
		return err
	}

	// Update ZFS module configuration.
	err = updateZFSConfig(config.ZFS)
	if err != nil {
		return err
	}

	// Update the list of PCI(e) pass-throughs.
	if config.PCI != nil {
		err := updatePCIPassthroughs(config.PCI.Passthrough)
		if err != nil {
			return err
		}

		err = ApplySRIOV(config.PCI.SRIOV)
		if err != nil {
			return err
		}
	}

	// Enable zram swap, if configured.
	if config.Memory != nil {
		err := EnableZramSwap(ctx, config.Memory.ZramSwapSize)
		if err != nil {
			return err
		}
	}

	// Apply thermal protection setting for CPU, if configured.
	if config.CPU != nil {
		err = ApplyThermalProtection(!config.CPU.DisableThermalProtection)
		if err != nil {
			return err
		}
	}

	// Apply the interrupt balancing setting.
	return ApplyInterruptBalancing(ctx, config.CPU != nil && config.CPU.InterruptBalancing)
}

// sriovLinkUpDrivers lists the network drivers that require the physical link to be
// up before SR-IOV virtual functions can be created.
var sriovLinkUpDrivers = []string{"bnxt_en"}

// ApplySRIOV creates the requested number of SR-IOV virtual functions on each configured PCI device.
func ApplySRIOV(config []api.SystemKernelConfigPCISRIOV) error {
	for _, c := range config {
		if c.VFCount < 0 {
			return errors.New("SR-IOV virtual function count cannot be negative")
		}

		devicePath := filepath.Join("/sys/bus/pci/devices", c.PCIAddress)

		_, err := os.Stat(devicePath)
		if err != nil {
			return fmt.Errorf("PCI device %q not found", c.PCIAddress)
		}

		// Check SR-IOV support and the maximum number of virtual functions.
		totalVFs, err := os.ReadFile(filepath.Join(devicePath, "sriov_totalvfs"))
		if err != nil {
			return fmt.Errorf("PCI device %q doesn't support SR-IOV", c.PCIAddress)
		}

		maxVFs, err := strconv.Atoi(strings.TrimSpace(string(totalVFs)))
		if err != nil {
			return err
		}

		if c.VFCount > maxVFs {
			return fmt.Errorf("PCI device %q supports at most %d SR-IOV virtual functions", c.PCIAddress, maxVFs)
		}

		// Check the current number of virtual functions.
		currentVFs, err := os.ReadFile(filepath.Join(devicePath, "sriov_numvfs"))
		if err != nil {
			return err
		}

		if strings.TrimSpace(string(currentVFs)) == strconv.Itoa(c.VFCount) {
			err := applyEswitchMode(c.PCIAddress, c.Switchdev)
			if err != nil {
				return err
			}

			continue
		}

		// Some drivers refuse to create virtual functions while the physical link
		// is administratively down. For those, bring the link up first.
		driverPath, err := os.Readlink(filepath.Join(devicePath, "driver"))
		if err == nil && slices.Contains(sriovLinkUpDrivers, filepath.Base(driverPath)) {
			netDevs, err := os.ReadDir(filepath.Join(devicePath, "net"))
			if err == nil {
				for _, netDev := range netDevs {
					_, err := subprocess.RunCommand("ip", "link", "set", "dev", netDev.Name(), "up")
					if err != nil {
						return err
					}
				}
			}
		}

		// The number of virtual functions can only be changed from zero.
		if strings.TrimSpace(string(currentVFs)) != "0" {
			err := os.WriteFile(filepath.Join(devicePath, "sriov_numvfs"), []byte("0\n"), 0o644)
			if err != nil {
				return err
			}
		}

		err = os.WriteFile(filepath.Join(devicePath, "sriov_numvfs"), []byte(strconv.Itoa(c.VFCount)+"\n"), 0o644)
		if err != nil {
			return err
		}

		err = applyEswitchMode(c.PCIAddress, c.Switchdev)
		if err != nil {
			return err
		}
	}

	return nil
}

// applyEswitchMode switches the embedded switch of a PCI device between the legacy and switchdev modes.
func applyEswitchMode(pciAddress string, switchdev bool) error {
	mode := "legacy"
	if switchdev {
		mode = "switchdev"
	}

	dev, err := netlink.DevLinkGetDeviceByName("pci", pciAddress)
	if err != nil || dev.Attrs.Eswitch.Mode == "" {
		// Devices without an embedded switch can only operate in legacy mode.
		if !switchdev {
			return nil
		}

		return fmt.Errorf("PCI device %q doesn't support switchdev mode", pciAddress)
	}

	if dev.Attrs.Eswitch.Mode == mode {
		return nil
	}

	// The virtual functions must be unbound from their driver while changing mode.
	vfs, err := filepath.Glob(filepath.Join("/sys/bus/pci/devices", pciAddress, "virtfn*"))
	if err != nil {
		return err
	}

	vfDrivers := map[string]string{}

	for _, vf := range vfs {
		vfPath, err := filepath.EvalSymlinks(vf)
		if err != nil {
			return err
		}

		driverPath, err := filepath.EvalSymlinks(filepath.Join(vfPath, "driver"))
		if err != nil {
			continue
		}

		err = os.WriteFile(filepath.Join(driverPath, "unbind"), []byte(filepath.Base(vfPath)), 0o200)
		if err != nil {
			return err
		}

		vfDrivers[filepath.Base(vfPath)] = driverPath
	}

	modeErr := netlink.DevLinkSetEswitchMode(dev, mode)

	// Rebind the virtual functions regardless of the outcome.
	for vfAddress, driverPath := range vfDrivers {
		err := os.WriteFile(filepath.Join(driverPath, "bind"), []byte(vfAddress), 0o200)
		if err != nil && modeErr == nil {
			return err
		}
	}

	if modeErr != nil {
		return fmt.Errorf("failed to set PCI device %q to %s mode: %w", pciAddress, mode, modeErr)
	}

	return nil
}

// ApplyThermalProtection enables or disables the kernel's handling of thermal zone trip points.
func ApplyThermalProtection(enabled bool) error {
	mode := "enabled"
	if !enabled {
		mode = "disabled"
	}

	entries, err := filepath.Glob("/sys/class/thermal/thermal_zone*/mode")
	if err != nil {
		return err
	}

	for _, entry := range entries {
		current, err := os.ReadFile(entry)
		if err != nil {
			return err
		}

		if strings.TrimSpace(string(current)) == mode {
			continue
		}

		err = os.WriteFile(entry, []byte(mode+"\n"), 0o644)
		if err != nil {
			return err
		}
	}

	return nil
}

// EnableZramSwap enables zram-backed swap if the provided swapSize is greater than
// zero bytes. Out of the box, IncusOS only supports the zstd compression algorithm.
func EnableZramSwap(ctx context.Context, swapSize string) error {
	if swapSize == "" {
		return nil
	}

	// Convert the requested size to an integer number of bytes.
	capacity, err := units.ParseByteSizeString(swapSize)
	if err != nil {
		return err
	}

	// Ensure the kernel module is loaded.
	_, err = subprocess.RunCommandContext(ctx, "modprobe", "zram")
	if err != nil {
		return err
	}

	// Remove any existing zram device.
	_, err = os.Stat("/dev/zram0")
	if err == nil {
		// Check if swap is currently enabled for the zram device; if so, first turn it off.
		fd, err := os.Open("/proc/swaps")
		if err != nil {
			return err
		}
		defer fd.Close()

		contents, err := io.ReadAll(fd)
		if err != nil {
			return err
		}

		if strings.Contains(string(contents), "/dev/zram0") {
			_, err := subprocess.RunCommandContext(ctx, "swapoff", "/dev/zram0")
			if err != nil {
				return err
			}
		}

		_, err = runZramCmd(ctx, "--reset", "/dev/zram0")
		if err != nil {
			return err
		}
	}

	// If the requested capacity is zero, nothing to do after the zram device was removed.
	if capacity == 0 {
		return nil
	}

	// Create the zram device.
	_, err = runZramCmd(ctx, "--find")
	if err != nil {
		return err
	}

	// Configure the zram device.
	_, err = runZramCmd(ctx, "/dev/zram0", "--algorithm", "zstd", "--size", strconv.FormatInt(capacity, 10))
	if err != nil {
		return err
	}

	// Format zram as swap.
	_, err = subprocess.RunCommandContext(ctx, "mkswap", "/dev/zram0")
	if err != nil {
		return err
	}

	// Enable the zram-backed swap.
	_, err = subprocess.RunCommandContext(ctx, "swapon", "--priority", "100", "/dev/zram0")
	if err != nil {
		return err
	}

	return nil
}

// GetZramSwapStats updates the kernel state struct with current zram statistics.
func GetZramSwapStats(ctx context.Context, kernelState *api.SystemKernelState) error {
	// Check if the zram device exists.
	_, err := os.Stat("/dev/zram0")
	if err != nil {
		if !os.IsNotExist(err) {
			return err
		}

		return nil
	}

	// Get current zram swap stats.
	output, err := runZramCmd(ctx, "--bytes", "--noheadings", "--raw", "--output", "DISKSIZE,DATA,COMPR,TOTAL", "/dev/zram0")
	if err != nil {
		return err
	}

	values := strings.Split(strings.TrimSpace(output), " ")

	diskSize, err := strconv.Atoi(values[0])
	if err != nil {
		return err
	}

	uncompressedSize, err := strconv.Atoi(values[1])
	if err != nil {
		return err
	}

	compressedSize, err := strconv.Atoi(values[2])
	if err != nil {
		return err
	}

	totalMemoryUse, err := strconv.Atoi(values[3])
	if err != nil {
		return err
	}

	compressionRatio := float64(uncompressedSize) / float64(totalMemoryUse)

	if kernelState.Memory == nil {
		kernelState.Memory = new(api.SystemKernelStateMemory)
	}

	// Record the state.
	kernelState.Memory.ZramSwap = &api.SystemKernelStateMemoryZramSwap{
		Disksize:         diskSize,
		UncompressedSize: uncompressedSize,
		CompressedSize:   compressedSize,
		CompressionRatio: compressionRatio,
		TotalMemoryUse:   totalMemoryUse,
	}

	return nil
}

// GetClockSource updates the kernel state struct with the current and available clock sources.
func GetClockSource(kernelState *api.SystemKernelState) error {
	path := "/sys/devices/system/clocksource/clocksource0"

	current, err := os.ReadFile(filepath.Join(path, "current_clocksource"))
	if err != nil {
		return err
	}

	available, err := os.ReadFile(filepath.Join(path, "available_clocksource"))
	if err != nil {
		return err
	}

	kernelState.Clock = &api.SystemKernelStateClock{
		Source:           strings.TrimSpace(string(current)),
		AvailableSources: strings.Fields(string(available)),
	}

	return nil
}

// The zramctl command is a bit too flaky and frequently returns "Device or resource busy"
// errors. To handle this, try each command up to ten times with brief sleeps in between
// before fully failing.
func runZramCmd(ctx context.Context, args ...string) (string, error) {
	var output string

	var err error

	for range 10 {
		output, err = subprocess.RunCommandContext(ctx, "zramctl", args...)
		if err == nil {
			break
		}

		time.Sleep(100 * time.Millisecond)
	}

	return output, err
}

func updateBlacklistModules(modules []string) error {
	// Remove the existing configuration file, if it exists.
	err := os.Remove("/etc/modprobe.d/99-blacklist-modules.conf")
	if err != nil && !os.IsNotExist(err) {
		return err
	}

	// If no blacklisted modules are specified, there's nothing else to do.
	if len(modules) == 0 {
		return nil
	}

	// Ensure the modprobe.d directory exists.
	err = os.MkdirAll("/etc/modprobe.d/", 0o755)
	if err != nil {
		return err
	}

	// Create the new configuration file.
	fd, err := os.Create("/etc/modprobe.d/99-blacklist-modules.conf")
	if err != nil {
		return err
	}
	defer fd.Close()

	// Write the blacklist configuration and opportunistically unload each module.
	for _, module := range modules {
		if module == "" {
			continue
		}

		_, err := fd.WriteString("blacklist " + module + "\n")
		if err != nil {
			return err
		}

		// Ignore any errors encountered attempting to unload the module.
		_, _ = subprocess.RunCommand("/sbin/rmmod", module)
	}

	return nil
}

func updateZFSConfig(config *api.SystemKernelConfigZFS) error {
	// Initialize if nil.
	if config == nil {
		config = &api.SystemKernelConfigZFS{}
	}

	// Parse the requested ARC size limit.
	arcMax := int64(0)

	if config.ARCMaxSize != "" {
		var err error

		arcMax, err = units.ParseByteSizeString(config.ARCMaxSize)
		if err != nil {
			return err
		}

		if arcMax < 0 {
			return errors.New("ZFS ARC max size cannot be negative")
		}
	}

	// Check the requested queue depth limits against the ZFS minimum for each I/O class.
	queueLimits := []struct {
		name    string
		value   int
		minimum int
	}{
		{"vdev_async_read_max_active", config.VdevAsyncReadMaxActive, 1},
		{"vdev_async_write_max_active", config.VdevAsyncWriteMaxActive, 2},
		{"vdev_sync_read_max_active", config.VdevSyncReadMaxActive, 10},
		{"vdev_sync_write_max_active", config.VdevSyncWriteMaxActive, 10},
	}

	for _, limit := range queueLimits {
		if limit.value != 0 && limit.value < limit.minimum {
			return fmt.Errorf("ZFS %s cannot be lower than %d", limit.name, limit.minimum)
		}
	}

	// Apply to the running module (a value of 0 only restores the ZFS default on the next boot).
	err := os.WriteFile("/sys/module/zfs/parameters/zfs_arc_max", fmt.Appendf(nil, "%d\n", arcMax), 0o644)
	if err != nil && !os.IsNotExist(err) {
		return err
	}

	// The ZFS defaults may change over time, so only set the limits when asked to.
	for _, limit := range queueLimits {
		if limit.value == 0 {
			continue
		}

		err := os.WriteFile("/sys/module/zfs/parameters/zfs_"+limit.name, fmt.Appendf(nil, "%d\n", limit.value), 0o644)
		if err != nil && !os.IsNotExist(err) {
			return err
		}
	}

	return nil
}

func updateSysctlConfig(ctx context.Context, netConfig *api.SystemKernelConfigNetwork, memConfig *api.SystemKernelConfigMemory) error {
	// Initialize if nil.
	if memConfig == nil {
		memConfig = &api.SystemKernelConfigMemory{}
	}

	if netConfig == nil {
		netConfig = &api.SystemKernelConfigNetwork{}
	}

	// Perform simple validation checks.
	err := validateMemoryConfig(memConfig)
	if err != nil {
		return err
	}

	if netConfig.BufferSize < 0 {
		return errors.New("buffer size cannot be negative")
	}

	if netConfig.NetdevMaxBacklog < 0 {
		return errors.New("netdev max backlog cannot be negative")
	}

	if netConfig.TCPCongestionAlgorithm != "" {
		output, err := subprocess.RunCommand("sysctl", "-n", "net.ipv4.tcp_available_congestion_control")
		if err != nil {
			return err
		}

		output = strings.TrimSuffix(output, "\n")

		if !slices.Contains(strings.Split(output, " "), netConfig.TCPCongestionAlgorithm) {
			return fmt.Errorf("unsupported tcp_congestion_control value, must be one of %v", strings.Split(output, " "))
		}
	}

	// Remove the existing configuration files, if they exist.
	err = os.Remove("/etc/sysctl.d/99-local-sysctl.conf")
	if err != nil && !os.IsNotExist(err) {
		return err
	}

	// Ensure the sysctl.d directory exists.
	err = os.MkdirAll("/etc/sysctl.d/", 0o755)
	if err != nil {
		return err
	}

	// Create the new configuration file.
	fd, err := os.Create("/etc/sysctl.d/99-local-sysctl.conf")
	if err != nil {
		return err
	}
	defer fd.Close()

	// Write the file contents.
	_, err = fmt.Fprintf(fd, "vm.nr_hugepages = %d\n", memConfig.PersistentHugepages)
	if err != nil {
		return err
	}

	// Compressed swap is cheap and has no use for read-ahead.
	swappiness := 60
	pageCluster := 3

	if zramSwapEnabled(memConfig) {
		swappiness = 100
		pageCluster = 0
	}

	_, err = fmt.Fprintf(fd, "vm.swappiness = %d\nvm.page-cluster = %d\n", swappiness, pageCluster)
	if err != nil {
		return err
	}

	// Cap the writeback thresholds, the percentage based defaults are far too high on large memory systems.
	var info unix.Sysinfo_t

	err = unix.Sysinfo(&info)
	if err != nil {
		return err
	}

	memory := info.Totalram * uint64(info.Unit)

	_, err = fmt.Fprintf(fd, "vm.dirty_background_bytes = %d\nvm.dirty_bytes = %d\n", min(memory/10, 256<<20), min(memory/5, 1<<30))
	if err != nil {
		return err
	}

	// The kernel default depends on the system topology, so only set it when asked to.
	if memConfig.NUMABalancing != "" {
		balancing := 0
		if memConfig.NUMABalancing == "enabled" {
			balancing = 1
		}

		_, err = fmt.Fprintf(fd, "kernel.numa_balancing = %d\n", balancing)
		if err != nil {
			return err
		}
	}

	if netConfig.BufferSize != 0 {
		_, err := fmt.Fprintf(fd, "net.ipv4.tcp_rmem = 4096 65536 %d\nnet.ipv4.tcp_wmem = 4096 65536 %d\nnet.core.rmem_max = %d\nnet.core.wmem_max = %d\n", netConfig.BufferSize, netConfig.BufferSize, netConfig.BufferSize, netConfig.BufferSize)
		if err != nil {
			return err
		}
	}

	// Always write values so clearing the config resets to the kernel defaults.
	backlog := netConfig.NetdevMaxBacklog
	if backlog == 0 {
		backlog = 1000
	}

	_, err = fmt.Fprintf(fd, "net.core.netdev_max_backlog = %d\n", backlog)
	if err != nil {
		return err
	}

	mtuProbing := 0
	if netConfig.TCPMTUProbing {
		mtuProbing = 1
	}

	_, err = fmt.Fprintf(fd, "net.ipv4.tcp_mtu_probing = %d\n", mtuProbing)
	if err != nil {
		return err
	}

	if netConfig.QueuingDiscipline != "" {
		_, err := fd.WriteString("net.core.default_qdisc = " + netConfig.QueuingDiscipline + "\n")
		if err != nil {
			return err
		}
	}

	if netConfig.TCPCongestionAlgorithm != "" {
		_, err := fd.WriteString("net.ipv4.tcp_congestion_control = " + netConfig.TCPCongestionAlgorithm + "\n")
		if err != nil {
			return err
		}
	}

	// Restart the systemd-sysctl service to pickup changes.
	return systemd.RestartUnit(ctx, "systemd-sysctl.service")
}

func updatePCIPassthroughs(config []api.SystemKernelConfigPCIPassthrough) error {
	// Verify that Vendor and Device IDs look plausible.
	isHex := regexp.MustCompile(`^[0-9A-Fa-f]+$`)
	for _, c := range config {
		if !isHex.MatchString(c.VendorID) {
			return errors.New("Vendor ID '" + c.VendorID + "' is invalid")
		}

		if !isHex.MatchString(c.ProductID) {
			return errors.New("Product ID '" + c.ProductID + "' is invalid")
		}
	}

	// Remove the existing configuration file, if it exists.
	err := os.Remove("/etc/modprobe.d/99-local-device-passthrough.conf")
	if err != nil && !os.IsNotExist(err) {
		return err
	}

	// If no passthroughs are specified, there's nothing else to do.
	if len(config) == 0 {
		return nil
	}

	// Ensure the modprobe.d directory exists.
	err = os.MkdirAll("/etc/modprobe.d/", 0o755)
	if err != nil {
		return err
	}

	// Create the new configuration file.
	fd, err := os.Create("/etc/modprobe.d/99-local-device-passthrough.conf")
	if err != nil {
		return err
	}
	defer fd.Close()

	pciIDs := []string{}
	for _, c := range config {
		pciIDs = append(pciIDs, c.VendorID+":"+c.ProductID)

		// If a specific PCI address is provided, attempt to opportunistically unbind/bind that specific device.
		if c.PCIAddress != "" {
			// Unbind.
			oldFd, err := os.Open("/sys/bus/pci/devices/" + c.PCIAddress + "/driver/unbind")
			if err != nil {
				continue
			}
			defer oldFd.Close() //nolint:revive

			_, err = oldFd.WriteString(c.PCIAddress + "\n")
			if err != nil {
				continue
			}

			// Attempt to bind all VendorID:ProductID devices to vfio-pci.
			newFd, err := os.Open("/sys/bus/pci/drivers/vfio-pci/new_id")
			if err != nil {
				continue
			}
			defer newFd.Close() //nolint:revive

			_, err = newFd.WriteString(c.VendorID + " " + c.ProductID + "\n")
			if err != nil {
				continue
			}
		}
	}

	// Write the file contents.
	_, err = fd.WriteString("options vfio-pci ids=" + strings.Join(pciIDs, ",") + "\n")

	return err
}
