package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lxc/incus/v7/shared/subprocess"
	"golang.org/x/sys/unix"

	"github.com/lxc/incus-os/incus-osd/api"
)

// BlockDevices stores specific fields for each device reported by `lsblk`.
type BlockDevices struct {
	KName      string `json:"kname"`
	ID         string `json:"id-link"` //nolint:tagliatelle
	Size       int    `json:"size"`
	Subsystems string `json:"subsystems"`
	RM         bool   `json:"rm"`
	WWN        string `json:"wwn"`
}

// LsblkOutput stores the output of running `lsblk -J ...`.
type LsblkOutput struct {
	BlockDevices []BlockDevices `json:"blockdevices"`
}

// zpoolToScrubStateMap maps the scan states reported by zpool to the API states.
var zpoolToScrubStateMap = map[string]api.SystemStoragePoolScrubState{
	"SCANNING": api.SystemStoragePoolScrubInProgress,
	"FINISHED": api.SystemStoragePoolScrubFinished,
}

// ErrScrubAlreadyInProgress is returned if a scrub is requested for a pool that already has one in progress.
var ErrScrubAlreadyInProgress = errors.New("scrub already in progress")

// zpoolToTrimStateMap maps the vdev trim states reported by zpool to the API states.
var zpoolToTrimStateMap = map[string]api.SystemStoragePoolTrimState{
	"ACTIVE":    api.SystemStoragePoolTrimInProgress,
	"SUSPENDED": api.SystemStoragePoolTrimSuspended,
	"CANCELED":  api.SystemStoragePoolTrimCanceled,
	"COMPLETE":  api.SystemStoragePoolTrimFinished,
}

// ErrTrimAlreadyInProgress is returned if a trim is requested for a pool that already has one in progress.
var ErrTrimAlreadyInProgress = errors.New("trim already in progress")

// ErrTrimNotSupported is returned if a trim is requested for a pool whose devices don't support it.
var ErrTrimNotSupported = errors.New("trim not supported by any pool device")

// zpoolTrimStats holds the per-vdev trim statistics reported by "zpool status -t".
type zpoolTrimStats struct {
	TrimState  string `json:"trim_state"`
	Trimmed    int    `json:"trimmed"`
	ToTrim     int    `json:"to_trim"`
	TrimTime   int    `json:"trim_time"`
	TrimErrors int    `json:"trim_errors"`
	TrimNotSup int    `json:"trim_notsup"`
}

type zpoolScanStats struct {
	Function  string `json:"function"`
	State     string `json:"state"`
	StartTime int    `json:"start_time"`
	EndTime   int    `json:"end_time"`
	ToExamine int    `json:"to_examine"`
	Examined  int    `json:"examined"`
	Errors    int    `json:"errors"`
}

// zpoolVdev holds the fields of a "zpool status" vdev entry that we care about, at any nesting level.
type zpoolVdev struct {
	zpoolTrimStats

	Name       string               `json:"name"`
	VdevType   string               `json:"vdev_type"`
	State      string               `json:"state"`
	Path       string               `json:"path"`
	AllocSpace int                  `json:"alloc_space"`
	TotalSpace int                  `json:"total_space"`
	DefSpace   int                  `json:"def_space"`
	Vdevs      map[string]zpoolVdev `json:"vdevs,omitempty"`
}

type zpoolStatusPartialParse struct {
	Pools map[string]struct {
		State     string               `json:"state"`
		ScanStats zpoolScanStats       `json:"scan_stats"`
		Vdevs     map[string]zpoolVdev `json:"vdevs"`
		Logs      map[string]zpoolVdev `json:"logs"`
		L2Cache   map[string]zpoolVdev `json:"l2cache"`
		Special   map[string]zpoolVdev `json:"special"`
	} `json:"pools"`
}

// zpoolLayout holds the pool structure extracted from the "zpool status" output.
type zpoolLayout struct {
	poolType    string
	specialType string
	devices     map[string][]string
	allocSpace  int
	totalSpace  int
	defSpace    int
	trimStats   []zpoolTrimStats
}

type zfsGetPartialParse struct {
	Datasets map[string]struct {
		Properties map[string]struct {
			Value any `json:"value"`
		} `json:"properties"`
	} `json:"datasets"`
}

type zpoolGetPartialParse struct {
	Pools map[string]struct {
		Properties map[string]struct {
			Value any `json:"value"`
		} `json:"properties"`
	} `json:"pools"`
}

type smartOutput struct {
	err error

	Device struct {
		Type string `json:"type"`
	} `json:"device"`
	ModelFamily  string `json:"model_family"`
	ModelName    string `json:"model_name"`
	SCSIVendor   string `json:"scsi_vendor"`
	SCSIProduct  string `json:"scsi_product"`
	SerialNumber string `json:"serial_number"`
	WWN          struct {
		NAA int `json:"naa"`
		OUI int `json:"oui"`
		ID  int `json:"id"`
	} `json:"wwn"`
	SMARTSupport struct {
		Available bool `json:"available"`
		Enabled   bool `json:"enabled"`
	} `json:"smart_support"`
	SMARTStatus struct {
		Passed bool `json:"passed"`
	} `json:"smart_status"`
	PowerOnTime struct {
		Hours int `json:"hours"`
	} `json:"power_on_time"`
	Temperature struct {
		Current int `json:"current"`
	} `json:"temperature"`
	NVMESmartHealthInformationLog struct {
		DataUnitsRead    int `json:"data_units_read"`
		DataUnitsWritten int `json:"data_units_written"`
		AvailableSpare   int `json:"available_spare"`
		PercentageUsed   int `json:"percentage_used"`
		MediaErrors      int `json:"media_errors"`
		UnsafeShutdowns  int `json:"unsafe_shutdowns"`
	} `json:"nvme_smart_health_information_log"`
	ATASmartAttributes struct {
		Table []struct {
			Name  string `json:"name"`
			Value int    `json:"value"`
			Raw   struct {
				Value int `json:"value"`
			} `json:"raw"`
		} `json:"table"`
	} `json:"ata_smart_attributes"`
	ATADeviceStatistics struct {
		Pages []struct {
			Number int `json:"number"`
			Table  []struct {
				Offset int  `json:"offset"`
				Value  *int `json:"value"`
			} `json:"table"`
		} `json:"pages"`
	} `json:"ata_device_statistics"`
}

// ataEnduranceUsed returns the percentage used endurance indicator from the ATA device statistics.
func (s *smartOutput) ataEnduranceUsed() (int, bool) {
	for _, page := range s.ATADeviceStatistics.Pages {
		// The indicator lives at offset 8 of the solid state device statistics page.
		if page.Number != 7 {
			continue
		}

		for _, entry := range page.Table {
			if entry.Offset == 8 && entry.Value != nil {
				return *entry.Value, true
			}
		}
	}

	return 0, false
}

// status returns the SMART information of the drive, or nil if not supported.
func (s *smartOutput) status() *api.SystemStorageDriveSMART {
	if !s.SMARTSupport.Available {
		return nil
	}

	smartStatus := &api.SystemStorageDriveSMART{}

	smartStatus.Enabled = s.SMARTSupport.Enabled
	smartStatus.Passed = s.SMARTStatus.Passed

	if s.err != nil {
		smartStatus.Error = fmt.Sprintf("Bad SMART data from drive: %v", s.err)
	}

	if s.PowerOnTime.Hours > 0 {
		smartStatus.PowerOnHours = s.PowerOnTime.Hours
	}

	if s.Temperature.Current > 0 {
		smartStatus.TemperatureCelsius = s.Temperature.Current
	}

	// NVME handling.
	if s.NVMESmartHealthInformationLog.PercentageUsed > 0 {
		smartStatus.PercentageUsed = s.NVMESmartHealthInformationLog.PercentageUsed
	}

	if s.NVMESmartHealthInformationLog.DataUnitsRead > 0 {
		smartStatus.DataUnitsRead = s.NVMESmartHealthInformationLog.DataUnitsRead
	}

	if s.NVMESmartHealthInformationLog.DataUnitsWritten > 0 {
		smartStatus.DataUnitsWritten = s.NVMESmartHealthInformationLog.DataUnitsWritten
	}

	if s.NVMESmartHealthInformationLog.AvailableSpare > 0 {
		smartStatus.AvailableSpare = s.NVMESmartHealthInformationLog.AvailableSpare
	}

	if s.NVMESmartHealthInformationLog.MediaErrors > 0 {
		smartStatus.MediaErrors = s.NVMESmartHealthInformationLog.MediaErrors
	}

	if s.NVMESmartHealthInformationLog.UnsafeShutdowns > 0 {
		smartStatus.UnsafeShutdowns = s.NVMESmartHealthInformationLog.UnsafeShutdowns
	}

	// ATA handling.
	ataAttributes := map[string]int{}
	ataNormalized := map[string]int{}

	for _, attr := range s.ATASmartAttributes.Table {
		ataAttributes[attr.Name] = attr.Raw.Value
		ataNormalized[attr.Name] = attr.Value
	}

	if ataAttributes["Raw_Read_Error_Rate"] > 0 {
		smartStatus.RawReadErrorRate = ataAttributes["Raw_Read_Error_Rate"]
	}

	if ataAttributes["Seek_Error_Rate"] > 0 {
		smartStatus.SeekErrorRate = ataAttributes["Seek_Error_Rate"]
	}

	if ataAttributes["Reallocated_Sector_Ct"] > 0 {
		smartStatus.ReallocatedSectors = ataAttributes["Reallocated_Sector_Ct"]
	}

	// The names of the remaining attributes vary by vendor.
	for _, name := range []string{"Reported_Uncorrect", "Uncorrectable_Error_Cnt"} {
		if ataAttributes[name] > 0 {
			smartStatus.MediaErrors = ataAttributes[name]
		}
	}

	for _, name := range []string{"UDMA_CRC_Error_Count", "CRC_Error_Count"} {
		if ataAttributes[name] > 0 {
			smartStatus.CRCErrors = ataAttributes[name]
		}
	}

	for _, name := range []string{"POR_Recovery_Count", "Unsafe_Shutdown_Count", "Unexpect_Power_Loss_Ct"} {
		if ataAttributes[name] > 0 {
			smartStatus.UnsafeShutdowns = ataAttributes[name]
		}
	}

	// Prefer the standardized endurance indicator, as wear attributes vary by vendor.
	enduranceUsed, ok := s.ataEnduranceUsed()
	if ok {
		smartStatus.PercentageUsed = enduranceUsed

		return smartStatus
	}

	// The normalized value of the wear attributes is the percentage of life left.
	for _, name := range []string{"Wear_Leveling_Count", "Media_Wearout_Indicator", "Percent_Lifetime_Remain", "SSD_Life_Left"} {
		lifeLeft, ok := ataNormalized[name]
		if ok && lifeLeft > 0 && lifeLeft < 100 {
			smartStatus.PercentageUsed = 100 - lifeLeft
		}
	}

	return smartStatus
}

// GetUnderlyingDevice figures out and returns the underlying device that IncusOS is running from.
func GetUnderlyingDevice() (string, error) {
	// We need to find a file that's on a device mapper device and not on overlayfs.
	var rootDev string

	for _, filePath := range []string{"/usr/local/bin/incus-osd", "/etc/passwd"} {
		// Determine the device we're running from.
		s := unix.Stat_t{}

		// Check the backing device for the file.
		err := unix.Stat(filePath, &s)
		if err != nil {
			continue
		}

		major := unix.Major(s.Dev)
		minor := unix.Minor(s.Dev)

		// We want to see device mapper.
		if major != 252 {
			continue
		}

		rootDev = fmt.Sprintf("%d:%d\n", major, minor)

		break
	}

	if rootDev == "" {
		return "", errors.New("couldn't find a file on device mapper")
	}

	// Get a list of all the block devices.
	entries, err := os.ReadDir("/sys/class/block")
	if err != nil {
		return "", err
	}

	// Iterate through each of the block devices until we find the one for /usr.
	for _, entry := range entries {
		entryPath := filepath.Join("/sys/class/block", entry.Name())

		dev, err := os.ReadFile(filepath.Join(entryPath, "dev"))
		if err != nil {
			continue
		}

		// Skip anything but the mapped device.
		if string(dev) != rootDev {
			continue
		}

		// Get the underlying device.
		members, err := os.ReadDir(filepath.Join(entryPath, "slaves"))
		if err != nil {
			return "", err
		}

		// Read the symlink for the underlying device.
		path, err := os.Readlink(filepath.Join(entryPath, "slaves", members[0].Name()))
		if err != nil {
			return "", err
		}

		// We're running from a USB stick.
		if strings.HasPrefix(path, "../../../") {
			// Drop the last element of the path (the partition), then get the base of the resulting path (the actual device).
			parentDir, _ := filepath.Split(path)

			return filepath.Join("/dev/", filepath.Base(parentDir)), nil
		}

		// We're running from a multipath device, its partitions are device mapper devices themselves.
		if strings.HasPrefix(filepath.Base(path), "dm-") {
			members, err = os.ReadDir(filepath.Join("/sys/class/block", filepath.Base(path), "slaves"))
			if err != nil {
				return "", err
			}

			if len(members) == 0 {
				return "", errors.New("unable to determine underlying device")
			}

			return filepath.Join("/dev/", members[0].Name()), nil
		}

		// We're running from a CDROM, its partitions are exposed through a loop device.
		loopDevice := filepath.Base(filepath.Dir(path))

		backingFile, err := os.ReadFile(filepath.Join("/sys/class/block", loopDevice, "loop", "backing_file"))
		if err != nil {
			return "", err
		}

		// The backing file path is relative to the devtmpfs mount.
		return filepath.Join("/dev", filepath.Base(strings.TrimSpace(string(backingFile)))), nil
	}

	return "", errors.New("unable to determine underlying device")
}

// getFreeSpaceInGiB returns the amount of free space in GiB for the underlying filesystem of the given path.
func getFreeSpaceInGiB(path string) (float64, error) {
	var s unix.Statfs_t

	err := unix.Statfs(path, &s)
	if err != nil {
		return 0.0, err
	}

	return float64(s.Bsize*int64(s.Bfree)) / 1024.0 / 1024.0 / 1024.0, nil // #nosec G115
}

// CheckMinimumDiskSpace checks if a minimum amount of disk space exists. If less than 1 GiB,
// make some attempt to cleanup old logs and cached files.
func CheckMinimumDiskSpace(ctx context.Context, path string) error {
	freeSpace, err := getFreeSpaceInGiB(path)
	if err != nil {
		return err
	}

	if freeSpace < 1.0 {
		slog.ErrorContext(ctx, fmt.Sprintf("Only %.02fGiB free space available in "+path+", attempting emergency disk cleanup", freeSpace))

		err = CleanupRootPartition(ctx)
		if err != nil {
			return err
		}
	} else if freeSpace < 5.0 {
		slog.WarnContext(ctx, fmt.Sprintf("Only %.02fGiB free space available in "+path, freeSpace))
	}

	return nil
}

// CleanupRootPartition attempts to free up space on the root partition by
// clearing old journal entries and cached files.
func CleanupRootPartition(ctx context.Context) error {
	// Clear old journal entries.
	_, err := subprocess.RunCommandContext(ctx, "journalctl", "--vacuum-files=1")
	if err != nil {
		return err
	}

	// Clear anything in /var/cache/.
	cacheEntries, err := os.ReadDir("/var/cache/")
	if err != nil {
		return err
	}

	for _, entry := range cacheEntries {
		err := os.RemoveAll(filepath.Join("/var/cache", entry.Name()))
		if err != nil {
			return err
		}
	}

	return nil
}

// RescanSCSIBuses asks every SCSI host to scan for new devices and refreshes the existing ones.
func RescanSCSIBuses(ctx context.Context) error {
	// Scan for new devices on every SCSI host.
	hosts, err := filepath.Glob("/sys/class/scsi_host/host*/scan")
	if err != nil {
		return err
	}

	for _, host := range hosts {
		err := os.WriteFile(host, []byte("- - -"), 0o644)
		if err != nil {
			return err
		}
	}

	// Refresh existing devices to pick up capacity changes.
	devices, err := filepath.Glob("/sys/class/scsi_device/*/device/rescan")
	if err != nil {
		return err
	}

	for _, device := range devices {
		err := os.WriteFile(device, []byte("1"), 0o644)
		if err != nil {
			return err
		}
	}

	// Wait for udev to process any new devices.
	_, err = subprocess.RunCommandContext(ctx, "udevadm", "settle")

	return err
}

// DeviceToID takes a device path like /dev/sda and determines its "by-id" mapping, for example /dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_incus_root.
func DeviceToID(ctx context.Context, device string, physical bool) (string, error) {
	if device == "" {
		return "", errors.New("empty string provided for device path")
	}

	// If the device is already mapped, no need to do anything else.
	if strings.HasPrefix(device, "/dev/disk/by-id/") {
		return device, nil
	}

	output, err := subprocess.RunCommandContext(ctx, "udevadm", "info", "-q", "symlink", device)
	if err != nil {
		return "", err
	}

	// Resolve the device so links shared with another device can be told apart.
	resolvedDevice, err := filepath.EvalSymlinks(device)
	if err != nil {
		return "", err
	}

	// Sort the list of returned symlinks so we consistently return the same symlink.
	candidates := strings.Split(output, " ")
	slices.Sort(candidates)

	for _, dev := range candidates {
		// For LVM devices, skip the uglier UUID symlink in favor of a human-readable one that should include drive's the serial number.
		if strings.HasPrefix(dev, "disk/by-id/lvm-pv-uuid-") {
			continue
		}

		dev = strings.TrimSuffix(dev, "\n")
		devPath := "/dev/" + dev

		// Skip drives mapped to a device mapper (not real target).
		target, err := filepath.EvalSymlinks(devPath)
		if err != nil {
			continue
		}

		if physical && strings.HasPrefix(target, "/dev/dm-") {
			continue
		}

		// Skip links claimed by another drive, as happens with USB bridges reporting identical serials.
		if target != resolvedDevice && !strings.HasPrefix(target, "/dev/dm-") {
			continue
		}

		if strings.HasPrefix(devPath, "/dev/disk/by-id/") || strings.HasPrefix(devPath, "/dev/disk/by-path/") {
			return devPath, nil
		}
	}

	return "", errors.New("unable to determine device ID for " + device)
}

// PoolExists checks if a given ZFS pool exists.
func PoolExists(ctx context.Context, zpoolName string) bool {
	_, err := subprocess.RunCommandContext(ctx, "zpool", "status", zpoolName)

	return err == nil
}

// DatasetExists checks if a given ZFS dataset exists.
func DatasetExists(ctx context.Context, datasetName string) bool {
	_, err := subprocess.RunCommandContext(ctx, "zfs", "list", datasetName)

	return err == nil
}

// GetZpoolMembers returns an instantiated SystemStoragePool struct for the specified storage pool.
// Logically it makes more sense for this to be in the zfs package, but that would cause an import loop.
func GetZpoolMembers(ctx context.Context, zpoolName string) (api.SystemStoragePool, error) {
	output, err := subprocess.RunCommandContext(ctx, "zpool", "status", zpoolName, "-jpt", "--json-int")
	if err != nil {
		return api.SystemStoragePool{}, err
	}

	return getZpoolMembersHelper(ctx, []byte(output), zpoolName)
}

func getZpoolMembersHelper(ctx context.Context, rawJSONContent []byte, zpoolName string) (api.SystemStoragePool, error) { //nolint:revive
	zpoolJSON := zpoolStatusPartialParse{}

	err := json.Unmarshal(rawJSONContent, &zpoolJSON)
	if err != nil {
		return api.SystemStoragePool{}, err
	}

	// Get the ashift value.
	zpoolGetOutput, err := subprocess.RunCommandContext(ctx, "zpool", "get", "ashift", zpoolName, "-j", "--json-int")
	if err != nil {
		return api.SystemStoragePool{}, err
	}

	zpoolProperties := zpoolGetPartialParse{}

	err = json.Unmarshal([]byte(zpoolGetOutput), &zpoolProperties)
	if err != nil {
		return api.SystemStoragePool{}, err
	}

	zpoolAshift, ok := zpoolProperties.Pools[zpoolName].Properties["ashift"].Value.(float64)
	if !ok {
		return api.SystemStoragePool{}, errors.New("bad type for ashift field")
	}

	// Get the encryption key status.
	zfsGetOutput, err := subprocess.RunCommandContext(ctx, "zfs", "get", "keystatus", zpoolName, "-j")
	if err != nil {
		return api.SystemStoragePool{}, err
	}

	zfsProperties := zfsGetPartialParse{}

	err = json.Unmarshal([]byte(zfsGetOutput), &zfsProperties)
	if err != nil {
		return api.SystemStoragePool{}, err
	}

	zpoolKeyStatus, ok := zfsProperties.Datasets[zpoolName].Properties["keystatus"].Value.(string)
	if !ok {
		return api.SystemStoragePool{}, errors.New("bad type for keystatus field")
	}

	// When no encryption key is available, a single dash is reported. This can be
	// unclear, so override the value to NONE in this case.
	if zpoolKeyStatus == "-" {
		zpoolKeyStatus = "NONE"
	}

	layout, err := parseZpoolStatus(zpoolJSON, zpoolName)
	if err != nil {
		return api.SystemStoragePool{}, err
	}

	zpoolDevices := layout.devices

	// Get ZFS datasets and fill in volumes.
	zfsListOutput, err := subprocess.RunCommandContext(ctx, "zfs", "list", "-r", "-d1", zpoolName, "-o", "name,quota,used,incusos:use", "-j", "--json-int")
	if err != nil {
		return api.SystemStoragePool{}, err
	}

	zfsDatasets := zfsGetPartialParse{}

	err = json.Unmarshal([]byte(zfsListOutput), &zfsDatasets)
	if err != nil {
		return api.SystemStoragePool{}, err
	}

	zpoolVolumes := []api.SystemStoragePoolVolume{}

	for entryName, entry := range zfsDatasets.Datasets {
		if entryName == zpoolName {
			continue
		}

		vol := api.SystemStoragePoolVolume{Name: strings.TrimPrefix(entryName, zpoolName+"/")}

		for propName, prop := range entry.Properties {
			switch propName {
			case "quota":
				val, ok := prop.Value.(float64)
				if ok {
					vol.QuotaInBytes = int(val)
				}
			case "incusos:use":
				val, ok := prop.Value.(string)
				if ok {
					vol.Use = val
				}
			case "used":
				val, ok := prop.Value.(float64)
				if ok {
					vol.UsageInBytes = int(val)
				}
			default:
			}
		}

		zpoolVolumes = append(zpoolVolumes, vol)
	}

	// Get the scrub status, if it exists.
	var scrubStatus *api.SystemStoragePoolScrubStatus

	if zpoolJSON.Pools[zpoolName].ScanStats.StartTime != 0 {
		scrubState, ok := zpoolToScrubStateMap[zpoolJSON.Pools[zpoolName].ScanStats.State]
		if !ok {
			scrubState = api.SystemStoragePoolScrubUnknown
		}

		scrubStatus = &api.SystemStoragePoolScrubStatus{
			State:     scrubState,
			StartTime: time.Unix(int64(zpoolJSON.Pools[zpoolName].ScanStats.StartTime), 0),
			EndTime:   time.Unix(int64(zpoolJSON.Pools[zpoolName].ScanStats.EndTime), 0),
			Progress:  calculateScrubProgress(zpoolJSON.Pools[zpoolName].ScanStats),
			Errors:    zpoolJSON.Pools[zpoolName].ScanStats.Errors,
		}
	}

	trimStatus := calculateTrimStatus(layout.trimStats)

	var specialVdevInfo *api.SystemStoragePoolSpecial
	if len(zpoolDevices["special"]) > 0 || len(zpoolDevices["special_degraded"]) > 0 {
		specialVdevInfo = new(api.SystemStoragePoolSpecial)
		specialVdevInfo.Type = layout.specialType
		specialVdevInfo.Devices = zpoolDevices["special"]

		smallBlockSize, err := subprocess.RunCommandContext(ctx, "zfs", "get", "special_small_blocks", "-H", "-o", "value", zpoolName)
		if err != nil {
			return api.SystemStoragePool{}, err
		}

		smallBlockSizeInt, err := strconv.Atoi(strings.TrimSuffix(strings.TrimSuffix(smallBlockSize, "\n"), "K"))
		if err != nil {
			return api.SystemStoragePool{}, err
		}

		specialVdevInfo.SpecialSmallBlocksSizeInKB = smallBlockSizeInt
	}

	// Determine if this zpool is manged by IncusOS.
	_, isManaged := os.Stat("/var/lib/incus-os/keys/zpool." + zpoolName + ".key")
	if isManaged != nil && !errors.Is(isManaged, os.ErrNotExist) {
		return api.SystemStoragePool{}, isManaged
	}

	return api.SystemStoragePool{
		Name:                      zpoolName,
		Managed:                   isManaged == nil,
		State:                     zpoolJSON.Pools[zpoolName].State,
		LastScrub:                 scrubStatus,
		LastTrim:                  trimStatus,
		EncryptionKeyStatus:       zpoolKeyStatus,
		Type:                      layout.poolType,
		Alignment:                 1 << int(zpoolAshift),
		Devices:                   zpoolDevices["devices"],
		Log:                       zpoolDevices["log"],
		Cache:                     zpoolDevices["cache"],
		Special:                   specialVdevInfo,
		DevicesDegraded:           zpoolDevices["devices_degraded"],
		LogDegraded:               zpoolDevices["log_degraded"],
		CacheDegraded:             zpoolDevices["cache_degraded"],
		SpecialDegraded:           zpoolDevices["special_degraded"],
		RawPoolSizeInBytes:        layout.totalSpace,
		UsablePoolSizeInBytes:     layout.defSpace,
		PoolAllocatedSpaceInBytes: layout.allocSpace,
		Volumes:                   zpoolVolumes,
	}, nil
}

// calculateScrubProgress calculates the scrub progress for a given zpool and returns it in a formatted percentage string.
func calculateScrubProgress(stats zpoolScanStats) string {
	return formatProgress(stats.Examined, stats.ToExamine, stats.State == "FINISHED")
}

// calculateTrimStatus aggregates the trim statistics of the leaf vdevs into a pool trim status.
// Returns nil if no vdev supporting trim was ever trimmed.
func calculateTrimStatus(leaves []zpoolTrimStats) *api.SystemStoragePoolTrimStatus {
	// Vdev states in order of precedence for the pool-wide state.
	statePrecedence := []api.SystemStoragePoolTrimState{api.SystemStoragePoolTrimInProgress, api.SystemStoragePoolTrimSuspended, api.SystemStoragePoolTrimCanceled, api.SystemStoragePoolTrimUnknown, api.SystemStoragePoolTrimFinished}

	states := map[api.SystemStoragePoolTrimState]bool{}
	status := &api.SystemStoragePoolTrimStatus{}
	trimmed := 0
	toTrim := 0
	supported := 0

	for _, leaf := range leaves {
		if leaf.TrimNotSup != 0 {
			continue
		}

		supported++

		if leaf.TrimState == "" || leaf.TrimState == "UNTRIMMED" {
			continue
		}

		state, ok := zpoolToTrimStateMap[leaf.TrimState]
		if !ok {
			state = api.SystemStoragePoolTrimUnknown
		}

		states[state] = true
		trimmed += leaf.Trimmed
		toTrim += leaf.ToTrim
		status.Errors += leaf.TrimErrors

		if int64(leaf.TrimTime) > status.LastActionTime.Unix() {
			status.LastActionTime = time.Unix(int64(leaf.TrimTime), 0)
		}
	}

	// Report pools where no device can be trimmed.
	if len(leaves) > 0 && supported == 0 {
		status.State = api.SystemStoragePoolTrimUnsupported

		return status
	}

	if len(states) == 0 {
		return nil
	}

	for _, state := range statePrecedence {
		if states[state] {
			status.State = state

			break
		}
	}

	status.Progress = formatProgress(trimmed, toTrim, status.State == api.SystemStoragePoolTrimFinished)

	return status
}

// formatProgress returns the progress as a formatted percentage string.
func formatProgress(done int, total int, finished bool) string {
	// If we know the operation is finished, the progress is 100%.
	if finished {
		return "100.00%"
	}

	// If no bytes were reported to process, fallback to 0%.
	if total == 0 {
		return "0.00%"
	}

	progress := (float64(done) / float64(total)) * 100

	// Handle progress overflow for live pools if the state is not reported as finished.
	if progress > 100 {
		return "99.99%"
	}

	return fmt.Sprintf("%.2f%%", progress)
}

// GetStorageInfo returns current SMART data for each drive and the status of each local zpool.
func GetStorageInfo(ctx context.Context) (api.SystemStorageState, []api.SystemStoragePool, error) {
	ret := api.SystemStorageState{}
	retPools := []api.SystemStoragePool{}

	type zpoolStatusRaw struct {
		Pools map[string]json.RawMessage `json:"pools"`
	}

	// Get the status of the zpool(s).
	zpoolOutput, err := subprocess.RunCommandContext(ctx, "zpool", "status", "-jpt", "--json-int")
	if err != nil {
		return ret, retPools, err
	}

	zpools := zpoolStatusRaw{}

	err = json.Unmarshal([]byte(zpoolOutput), &zpools)
	if err != nil {
		return ret, retPools, err
	}

	// Populate the Config.State struct, sorting the pools for a stable result.
	for _, zpoolName := range slices.Sorted(maps.Keys(zpools.Pools)) {
		poolConfig, err := getZpoolMembersHelper(ctx, []byte(zpoolOutput), zpoolName)
		if err != nil {
			return ret, retPools, err
		}

		retPools = append(retPools, poolConfig)
	}

	// Get a list of all local drives.
	// Note that while we can get the VENDOR field from lsblk, it seems to return generic values like "ATA" which isn't useful.
	// Exclude devices with major numbers 1 (RAM disk), 2 (floppy disks), 7 (loopback), 43 (NBD), 147 (DRBD), 230 (zvols), 251 (Ceph RBD)
	output, err := subprocess.RunCommandContext(ctx, "lsblk", "-JMpdb", "-e", "1,2,7,43,147,230,251", "-o", "KNAME,ID_LINK,SIZE,SUBSYSTEMS,RM,WWN")
	if err != nil {
		return ret, retPools, err
	}

	drives := LsblkOutput{}

	err = json.Unmarshal([]byte(output), &drives)
	if err != nil {
		return ret, retPools, err
	}

	bootDevice, err := GetUnderlyingDevice()
	if err != nil {
		return ret, retPools, err
	}

	// Get SMART data and populate struct for each drive.
	for _, drive := range drives.BlockDevices {
		// Skip devices that don't have a link ID, such as mmcblk0boot0.
		if drive.ID == "" {
			continue
		}

		// Skip BMC virtual devices.
		if IsBMC(drive) {
			continue
		}

		// Ignore error here, since smartctl returns non-zero if the device doesn't support SMART, such as a QEMU virtual drive.
		smart := smartOutput{}

		output, _ := subprocess.RunCommandContext(ctx, "smartctl", "-aj", "-l", "devstat", drive.KName)
		if output != "" {
			err = json.Unmarshal([]byte(output), &smart)
			if err != nil {
				smart.SMARTSupport.Available = true
				smart.err = err
			}
		}

		// Fix typo in smartctl JSON output.
		if smart.Device.Type == "sat" {
			smart.Device.Type = "sata"
		}

		// Determine if this is a remote device (NVMEoTCP, FC, etc).
		isRemote, err := IsRemoteDevice(drive.KName)
		if err != nil {
			return ret, retPools, err
		}

		// If model_family or model_name are empty, try to populate values by looking at SCSI fields.
		modelFamily := smart.ModelFamily
		if modelFamily == "" {
			modelFamily = smart.SCSIVendor
		}

		modelName := smart.ModelName
		if modelName == "" {
			modelName = smart.SCSIProduct
		}

		// Handle devices with WWN.
		var (
			wwn   string
			wwnID string
		)

		if strings.HasPrefix(drive.WWN, "0x") {
			wwn = drive.WWN
			wwnID = "/dev/disk/by-id/wwn-" + drive.WWN

			// Ignore WWNs claimed by another drive, as happens with enclosures reporting placeholder values.
			target, err := filepath.EvalSymlinks(wwnID)
			if err == nil && target != drive.KName && !strings.HasPrefix(target, "/dev/dm-") {
				wwn = ""
				wwnID = ""
			}
		} else if drive.WWN != "" && strings.HasPrefix(filepath.Base(drive.KName), "nvme") {
			// NVME devices expose their unique identifier (eui, uuid or nvme) through a by-id symlink.
			path := "/dev/disk/by-id/nvme-" + drive.WWN

			_, err := os.Stat(path)
			if err == nil {
				wwn = drive.WWN
				wwnID = path
			}
		}

		// Resolve the device name to a more stable by-id symlink.
		deviceID, err := DeviceToID(ctx, drive.KName, true)
		if err != nil {
			return ret, retPools, err
		}

		// Check if the drive belongs to a zpool.
		driveZpool := ""

		for zpoolName := range zpools.Pools {
			poolConfig, err := getZpoolMembersHelper(ctx, []byte(zpoolOutput), zpoolName)
			if err != nil {
				return ret, retPools, err
			}

			if isMemberDrive(poolConfig.Devices, deviceID) || isMemberDrive(poolConfig.Log, deviceID) || isMemberDrive(poolConfig.Cache, deviceID) || (poolConfig.Special != nil && isMemberDrive(poolConfig.Special.Devices, deviceID)) ||
				isMemberDrive(poolConfig.DevicesDegraded, deviceID) || isMemberDrive(poolConfig.LogDegraded, deviceID) || isMemberDrive(poolConfig.CacheDegraded, deviceID) || isMemberDrive(poolConfig.SpecialDegraded, deviceID) {
				driveZpool = zpoolName

				break
			}

			if zpoolName == "local" {
				if isMemberDrive(poolConfig.Devices, deviceID+"-part11") || isMemberDrive(poolConfig.DevicesDegraded, deviceID+"-part11") {
					driveZpool = zpoolName

					break
				}
			}
		}

		// Check if the drive is encrypted (and we have a key).
		var (
			encrypted   bool
			encryptedID string
		)

		keyName := luksKeyName(deviceID, wwnID)
		if keyName != "" {
			encrypted = true
			encryptedID = "/dev/mapper/luks-" + keyName
		}

		ret.Drives = append(ret.Drives, api.SystemStorageDrive{
			ID:              deviceID,
			ModelFamily:     modelFamily,
			ModelName:       modelName,
			SerialNumber:    smart.SerialNumber,
			Bus:             smart.Device.Type,
			CapacityInBytes: drive.Size,
			Boot:            isBootDevice(ctx, drive.KName, bootDevice),
			Multipath:       IsMultipathDevice(ctx, drive.KName),
			Removable:       drive.RM,
			Remote:          isRemote,
			Transport:       driveTransport(filepath.Base(drive.KName)),
			Queue:           getDriveQueue(filepath.Base(drive.KName)),
			WWN:             wwn,
			WWNID:           wwnID,
			SMART:           smart.status(),
			MemberPool:      driveZpool,
			Encrypted:       encrypted,
			EncryptedID:     encryptedID,
		})
	}

	// Sort the list of returned drives by the device's ID. This ensures a
	// consistent ordering, which is useful for some tests.
	slices.SortFunc(ret.Drives, func(a, b api.SystemStorageDrive) int {
		return strings.Compare(a.ID, b.ID)
	})

	// Get usage information for the root ("/") partition.
	fs := unix.Statfs_t{}

	err = unix.Statfs("/", &fs)
	if err != nil {
		return ret, retPools, err
	}

	blockSize := int(fs.Bsize)

	ret.RootPartition = api.SystemStorageRootPartition{
		SizeInBytes:      int(fs.Blocks) * blockSize, //nolint:gosec
		AvailableInBytes: int(fs.Bavail) * blockSize, //nolint:gosec
	}

	return ret, retPools, nil
}

// parseZpoolStatus extracts the pool layout and member devices from the "zpool status" output.
func parseZpoolStatus(zpoolJSON zpoolStatusPartialParse, zpoolName string) (zpoolLayout, error) {
	layout := zpoolLayout{devices: map[string][]string{}}

	pool, ok := zpoolJSON.Pools[zpoolName]
	if !ok {
		return layout, errors.New("zpool '" + zpoolName + "' not found in status output")
	}

	for vdevName, vdev := range pool.Vdevs[zpoolName].Vdevs {
		// Replacing and spare vdevs sit where the disk they stand in for was.
		switch vdev.VdevType {
		case "disk", "replacing", "spare":
			layout.poolType = "zfs-raid0"
		case "file":
		case "mirror":
			// The ordering of vdevs is random, a second mirror makes this raid10.
			if layout.poolType == "" {
				layout.poolType = "zfs-raid1"
			} else {
				layout.poolType = "zfs-raid10"
			}
		case "raidz":
			layout.poolType = "zfs-" + strings.SplitN(vdevName, "-", 2)[0]
		default:
			return layout, fmt.Errorf("got unexpected zpool type '%s' in zpool '%s'", vdevName, zpoolName)
		}

		vdev.appendLeafDevices(vdevName, layout.devices, "devices", "devices_degraded")

		layout.allocSpace += vdev.AllocSpace
		layout.totalSpace += vdev.TotalSpace
		layout.defSpace += vdev.DefSpace
	}

	for vdevName, vdev := range pool.Logs {
		vdev.appendLeafDevices(vdevName, layout.devices, "log", "log_degraded")
	}

	for vdevName, vdev := range pool.Special {
		switch vdev.VdevType {
		case "disk", "replacing", "spare":
			layout.specialType = "zfs-raid0"
		case "mirror":
			if layout.specialType == "" {
				layout.specialType = "zfs-raid1"
			} else {
				layout.specialType = "zfs-raid10"
			}
		case "raidz":
			layout.specialType = "zfs-" + strings.SplitN(vdevName, "-", 2)[0]
		default:
			return layout, fmt.Errorf("got unexpected special device type '%s' in zpool '%s'", vdevName, zpoolName)
		}

		vdev.appendLeafDevices(vdevName, layout.devices, "special", "special_degraded")
	}

	for vdevName, vdev := range pool.L2Cache {
		vdev.appendLeafDevices(vdevName, layout.devices, "cache", "cache_degraded")
	}

	// Get the trim status from the leaf vdevs (cache devices aren't trimmed).
	for _, group := range []map[string]zpoolVdev{pool.Vdevs[zpoolName].Vdevs, pool.Logs, pool.Special} {
		for _, vdev := range group {
			layout.trimStats = vdev.appendLeafTrimStats(layout.trimStats)
		}
	}

	// Sort each list of devices to ensure consistent ordering of device names.
	for key := range layout.devices {
		slices.Sort(layout.devices[key])
	}

	return layout, nil
}

// appendLeafDevices records the leaf devices below a vdev, looking through mirror, replacing and spare vdevs.
func (v zpoolVdev) appendLeafDevices(name string, devices map[string][]string, onlineKey string, degradedKey string) {
	if len(v.Vdevs) > 0 {
		for childName, child := range v.Vdevs {
			child.appendLeafDevices(childName, devices, onlineKey, degradedKey)
		}

		return
	}

	if v.State != "ONLINE" {
		devices[degradedKey] = append(devices[degradedKey], strings.TrimSuffix(v.Path, "-part1"))

		return
	}

	if v.VdevType == "file" {
		devices[onlineKey] = append(devices[onlineKey], v.Path)

		return
	}

	// Installs predating the storage API created the "local" pool using partition labels rather than IDs.
	parentDir := "/dev/disk/by-id/"
	if name == "local-data" {
		parentDir = "/dev/disk/by-partlabel/"
	}

	devices[onlineKey] = append(devices[onlineKey], parentDir+name)
}

// appendLeafTrimStats collects the trim statistics of the leaf vdevs below a vdev.
func (v zpoolVdev) appendLeafTrimStats(stats []zpoolTrimStats) []zpoolTrimStats {
	if len(v.Vdevs) == 0 {
		return append(stats, v.zpoolTrimStats)
	}

	for _, child := range v.Vdevs {
		stats = child.appendLeafTrimStats(stats)
	}

	return stats
}

// Helper function that checks if a given drive is a member of the provided list of drives.
// Because multiple symlinks can point to the same underlying drive, we resolve the symlinks
// before checking if the drive matches one of the drives in the provided list.
func isMemberDrive(list []string, drive string) bool {
	// Resolve drive's symlink.
	deviceDst, err := os.Readlink(drive)
	if err != nil {
		return false
	}

	// Update the path we're checking for.
	drive = filepath.Join(filepath.Dir(drive), deviceDst)

	// Iterate through each of the drives in the list and see if it's the same as the one we're searching for.
	for _, dev := range list {
		devDst, err := os.Readlink(dev)
		if err != nil {
			continue
		}

		if filepath.Join(filepath.Dir(dev), devDst) == drive {
			return true
		}
	}

	return false
}

// IsRemoteDevice determines if a given device is remote (NVMEoTCP, FC, etc).
func IsRemoteDevice(deviceName string) (bool, error) {
	// We might be given a symlink, such as /dev/disk/by-id/....; if so, first resolve it to the actual device.
	symlink, err := os.Readlink(deviceName)
	if err == nil {
		deviceName = filepath.Join(deviceName, symlink)
	}

	device := filepath.Base(deviceName)

	// Check if we have been given a partition; if so, get the device it belongs to.
	_, err = os.Stat("/sys/class/block/" + device + "/partition")
	if err == nil {
		symlink, err := os.Readlink("/sys/class/block/" + device)
		if err == nil {
			device = filepath.Base(filepath.Join(symlink, ".."))
		}
	}

	// SATA or FC.
	if strings.HasPrefix(device, "sd") {
		link, err := os.Readlink("/sys/class/block/" + device)
		if err != nil {
			return false, err
		}

		// If the symlink contains "/rport-", it's a remote FC device, otherwise it's local.
		return strings.Contains(link, "/rport-"), nil
	}

	// NVME.
	if strings.HasPrefix(device, "nvme") {
		re := regexp.MustCompile(`n\d+$`)
		nvmeDevice := re.ReplaceAllString(device, "")

		// Attempt to read the specific symlink for the underlying device. This may not exist
		// on some systems, and if so we'll fallback to directly considering the device's symlink.
		link, err := os.Readlink("/sys/class/block/" + device + "/device/" + nvmeDevice)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				return false, err
			}

			// Try the actual device symlink.
			link, err = os.Readlink("/sys/class/block/" + device)
			if err != nil {
				return false, err
			}
		}

		// If the symlink contains "/pci", it's local, otherwise it's remote.
		return !strings.Contains(link, "/pci"), nil
	}

	// QEMU drive.
	if strings.HasPrefix(device, "vd") {
		return false, nil
	}

	// Default to saying the device is local.
	return false, nil
}

// IsMultipathDevice determines if a given device is a member of a multipath device.
func IsMultipathDevice(ctx context.Context, deviceName string) bool {
	// Check for NVME native multipathing.
	if strings.HasPrefix(filepath.Base(deviceName), "nvme") && nvmePathCount(deviceName) > 1 {
		return true
	}

	// Check for device mapper multipathing.
	_, err := subprocess.RunCommandContext(ctx, "multipath", "-c", deviceName)

	return err == nil
}

// nvmePathCount returns the number of controllers (paths) backing an NVME namespace device.
func nvmePathCount(deviceName string) int {
	device := filepath.Base(deviceName)

	// Resolve the device to its sysfs entry.
	sysPath, err := filepath.EvalSymlinks("/sys/class/block/" + device)
	if err != nil {
		return 0
	}

	// Devices not backed by an NVME subsystem only ever have a single path.
	if !strings.Contains(sysPath, "/nvme-subsystem/") {
		return 1
	}

	// Extract the controller prefix and namespace suffix from the device name.
	fields := regexp.MustCompile(`^(nvme\d+)(n\d+)$`).FindStringSubmatch(device)
	if fields == nil {
		return 0
	}

	// Count the per-controller namespace entries within the subsystem.
	paths, err := filepath.Glob(filepath.Join(filepath.Dir(sysPath), "nvme*", fields[1]+"c*"+fields[2]))
	if err != nil {
		return 0
	}

	return len(paths)
}

func isBootDevice(ctx context.Context, deviceName string, bootDevice string) bool {
	// If the boot device isn't mapped, we can rely on simple exact string comparison.
	if !strings.HasPrefix(bootDevice, "/dev/dm-") {
		return deviceName == bootDevice
	}

	// When the boot device is multipath, more than one device may be the boot device.
	output, err := subprocess.RunCommandContext(ctx, "dmsetup", "deps", "-o", "blkdevname", bootDevice)
	if err != nil {
		return false
	}

	return strings.Contains(output, "("+filepath.Base(deviceName)+")")
}

// WipeDrive will wipe all data on the given drive, unless it is the boot device,
// a remote device, or currently a member of a storage pool.
//
// If the device is a LUKS-encrypted drive, first attempt to close the LUKS mapping
// and then remove the corresponding encryption key.
func WipeDrive(ctx context.Context, drive string, secure bool) error {
	// Get a list of all drives.
	drives, _, err := GetStorageInfo(ctx)
	if err != nil {
		return err
	}

	for _, d := range drives.Drives {
		if d.ID == drive { //nolint:nestif
			if d.Boot {
				return errors.New("cannot wipe boot drive")
			} else if d.MemberPool != "" {
				return errors.New("cannot wipe drive belonging to pool '" + d.MemberPool + "'")
			}

			// Check if this is a LUKS-encrypted drive, and if so attempt to close the
			// mapping and remove its key file before wiping the underlying device.
			devName := filepath.Base(drive)
			keyfilePath := "/var/lib/incus-os/keys/luks." + devName + ".key"

			_, err := os.Stat(keyfilePath)
			if err == nil {
				_, err := os.Stat("/dev/mapper/luks-" + devName)
				if err == nil {
					err := lockDrive(ctx, drive)
					if err != nil {
						return err
					}
				}

				err = os.Remove(keyfilePath)
				if err != nil {
					return err
				}
			}

			// Deactivate unused LVM volume groups left behind on the drive.
			deactivateDriveVolumeGroups(ctx, drive)

			// Refuse to wipe a drive that still has devices stacked on it, such as an active LVM volume group.
			holders, err := driveHolders(drive)
			if err != nil {
				return err
			}

			if len(holders) > 0 {
				return errors.New("cannot wipe drive in use by '" + strings.Join(holders, "', '") + "'")
			}

			// Wipe the drive.
			return ClearBlock(ctx, drive, 0, secure)
		}
	}

	return errors.New("drive '" + drive + "' doesn't exist")
}

// deactivateDriveVolumeGroups deactivates the LVM volume groups backed by the given drive, volumes still in use are left alone.
func deactivateDriveVolumeGroups(ctx context.Context, drive string) {
	target, err := filepath.EvalSymlinks(drive)
	if err != nil {
		return
	}

	output, err := subprocess.RunCommandContext(ctx, "pvs", "--noheadings", "--separator", ":", "-o", "pv_name,vg_name")
	if err != nil {
		return
	}

	partitionRegex := regexp.MustCompile("^" + regexp.QuoteMeta(target) + "p?[0-9]*$")

	for line := range strings.SplitSeq(output, "\n") {
		pvName, vgName, ok := strings.Cut(strings.TrimSpace(line), ":")
		if !ok || vgName == "" || !partitionRegex.MatchString(pvName) {
			continue
		}

		_, _ = subprocess.RunCommandContext(ctx, "vgchange", "-an", vgName)
	}
}

// driveHolders returns the names of the devices stacked on top of the given drive or its partitions.
func driveHolders(drive string) ([]string, error) {
	target, err := filepath.EvalSymlinks(drive)
	if err != nil {
		return nil, err
	}

	device := filepath.Base(target)
	sysPath := filepath.Join("/sys/class/block", device)
	paths := []string{sysPath}

	// Partitions show up as sub-directories of their parent device.
	entries, err := os.ReadDir(sysPath)
	if err != nil {
		return nil, err
	}

	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), device) {
			paths = append(paths, filepath.Join(sysPath, entry.Name()))
		}
	}

	holders := []string{}

	for _, path := range paths {
		entries, err := os.ReadDir(filepath.Join(path, "holders"))
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}

			return nil, err
		}

		for _, entry := range entries {
			name := entry.Name()

			// Use the device mapper name when there is one.
			dmName, err := os.ReadFile(filepath.Join("/sys/class/block", name, "dm", "name"))
			if err == nil {
				name = strings.TrimSpace(string(dmName))
			}

			holders = append(holders, name)
		}
	}

	return holders, nil
}

// IsBMC checks whether the provided block device is a BMC virtual device.
func IsBMC(entry BlockDevices) bool {
	if strings.HasPrefix(entry.ID, "usb-Linux_Virtual_") {
		// Virtual BMC devices on DELL servers.
		return true
	}

	if strings.HasPrefix(entry.ID, "usb-Generic-_SD_MMC_CRW") {
		// Virtual BMC devices on HP servers.
		return true
	}

	if strings.HasPrefix(entry.ID, "usb-Cisco_") {
		// Virtual BMC devices on Cisco servers.
		return true
	}

	if strings.HasPrefix(entry.ID, "usb-AMI_Virtual_") {
		// Virtual BMC devices on Asus servers.
		return true
	}

	if strings.HasPrefix(entry.ID, "usb-iDRAC_Virtual_") {
		// Virtual BMC devices on Dell servers.
		return true
	}

	return false
}

// ExpandLocalPool attempts to auto-expand the "local" pool when we detect the underlying storage
// device has increased its capacity. This only really happens when IncusOS is running in a VM and
// its root device is expanded. We only perform the pool expansion if it consists of a single
// device and is configured as RAID0.
func ExpandLocalPool(ctx context.Context) error {
	p, err := GetZpoolMembers(ctx, "local")
	if err != nil {
		return err
	}

	// We only support automatically growing the local pool if it exists of a single vdev.
	if p.Type != "zfs-raid0" || len(p.Devices) != 1 {
		return nil
	}

	slog.InfoContext(ctx, "Expanding 'local' pool to utilize new disk capacity")

	// Enable autoexpand.
	_, err = subprocess.RunCommandContext(ctx, "zpool", "set", "autoexpand=on", "local")
	if err != nil {
		return err
	}

	// Trigger the local pool expansion.
	_, err = subprocess.RunCommandContext(ctx, "zpool", "online", "-e", "local", p.Devices[0])

	return err
}
