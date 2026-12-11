package storage

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/lxc/incus-os/incus-osd/api"
)

// blockPath is the sysfs directory listing the block devices.
var blockPath = "/sys/class/block"

// driveTransports lists the transports reported for drives.
var driveTransports = []string{"fc", "iscsi", "nvme", "nvme-fc", "nvme-rdma", "nvme-tcp", "sas", "sata", "scsi", "usb", "virtio"}

// queueSchedulers lists the I/O schedulers which can be set through a device rule.
var queueSchedulers = []string{"none", "mq-deadline", "kyber", "bfq"}

// readDriveValue returns the trimmed content of a sysfs file of a drive, or empty if missing.
func readDriveValue(device string, name string) string {
	value, err := os.ReadFile(filepath.Join(blockPath, device, name))
	if err != nil {
		return ""
	}

	return strings.TrimSpace(string(value))
}

// driveTransport returns the transport a drive is reached through, or empty if unknown.
func driveTransport(device string) string {
	switch {
	case strings.HasPrefix(device, "nvme"):
		// Namespaces of a subsystem sit above their controllers rather than below one.
		transport := readDriveValue(device, "device/transport")
		if transport == "" {
			transports, _ := filepath.Glob(filepath.Join(blockPath, device, "device/nvme*/transport"))
			if len(transports) > 0 {
				value, _ := os.ReadFile(transports[0])
				transport = strings.TrimSpace(string(value))
			}
		}

		switch transport {
		case "":
			return ""
		case "pcie":
			return "nvme"
		default:
			return "nvme-" + transport
		}

	case strings.HasPrefix(device, "vd"):
		return "virtio"

	case strings.HasPrefix(device, "sd"):
		link, err := filepath.EvalSymlinks(filepath.Join(blockPath, device))
		if err != nil {
			return ""
		}

		switch {
		case strings.Contains(link, "/rport-"):
			return "fc"
		case strings.Contains(link, "/session"):
			return "iscsi"
		case strings.Contains(link, "/usb"):
			return "usb"
		case strings.Contains(link, "/end_device-"):
			return "sas"
		case strings.Contains(link, "/ata"):
			return "sata"
		case strings.Contains(link, "/virtio"):
			return "virtio"
		default:
			return "scsi"
		}

	default:
		return ""
	}
}

// nvmePathRegex matches the per-controller devices of a multipath NVMe namespace.
var nvmePathRegex = regexp.MustCompile(`^nvme[0-9]+c[0-9]+n[0-9]+$`)

// nvmePaths returns the per-controller devices of a multipath NVMe namespace.
func nvmePaths(device string) []string {
	prefix, namespace, ok := strings.Cut(strings.TrimPrefix(device, "nvme"), "n")
	if !ok || !strings.HasPrefix(device, "nvme") || strings.Contains(prefix, "c") {
		return nil
	}

	matches, _ := filepath.Glob(filepath.Join(blockPath, "nvme"+prefix+"c*n"+namespace))

	paths := make([]string, 0, len(matches))
	for _, match := range matches {
		paths = append(paths, filepath.Base(match))
	}

	return paths
}

// getDriveQueue returns the request queue settings of a drive, or nil if it has none.
func getDriveQueue(device string) *api.SystemStorageDriveQueue {
	if readDriveValue(device, "queue/write_cache") == "" {
		return nil
	}

	// Multipath NVMe namespaces only have a request queue on their paths.
	queueDevice := device

	paths := nvmePaths(device)
	if len(paths) > 0 {
		queueDevice = paths[0]
	}

	scheduler := readDriveValue(queueDevice, "queue/scheduler")

	// The active scheduler is the one within brackets.
	for entry := range strings.FieldsSeq(scheduler) {
		if strings.HasPrefix(entry, "[") {
			scheduler = strings.Trim(entry, "[]")
		}
	}

	number := func(name string) int {
		value, _ := strconv.Atoi(readDriveValue(device, name))

		return value
	}

	pathNumber := func(name string) int {
		value, _ := strconv.Atoi(readDriveValue(queueDevice, name))

		return value
	}

	return &api.SystemStorageDriveQueue{
		Scheduler:    scheduler,
		WriteCache:   readDriveValue(device, "queue/write_cache"),
		FUA:          number("queue/fua") == 1,
		Rotational:   number("queue/rotational") == 1,
		RqAffinity:   pathNumber("queue/rq_affinity"),
		NrRequests:   pathNumber("queue/nr_requests"),
		MaxSectorsKB: number("queue/max_sectors_kb"),
		QueueDepth:   number("device/queue_depth"),
	}
}

// ValidateDeviceRules checks the device rules of the storage configuration.
func ValidateDeviceRules(rules []api.SystemStorageDeviceRule) error {
	for i, rule := range rules {
		if rule.Match == (api.SystemStorageDeviceRuleMatch{}) {
			return fmt.Errorf("device rule %d doesn't match on anything", i)
		}

		if rule.Match.Transport != "" && !slices.Contains(driveTransports, rule.Match.Transport) {
			return fmt.Errorf("device rule %d has an unsupported transport, must be one of %v", i, driveTransports)
		}

		for _, pattern := range []string{rule.Match.Vendor, rule.Match.Model} {
			_, err := path.Match(pattern, "")
			if err != nil {
				return fmt.Errorf("device rule %d has an invalid pattern %q", i, pattern)
			}
		}

		if rule.Scheduler != "" && !slices.Contains(queueSchedulers, rule.Scheduler) {
			return fmt.Errorf("device rule %d has an unsupported scheduler, must be one of %v", i, queueSchedulers)
		}

		if rule.WriteCache != "" && rule.WriteCache != "write back" && rule.WriteCache != "write through" {
			return fmt.Errorf("device rule %d has an unsupported write cache mode, must be \"write back\" or \"write through\"", i)
		}

		if rule.NrRequests < 0 || rule.MaxSectorsKB < 0 || rule.QueueDepth < 0 {
			return fmt.Errorf("device rule %d has a negative value", i)
		}
	}

	return nil
}

// deviceRuleMatches returns whether a device rule applies to a drive.
func deviceRuleMatches(match api.SystemStorageDeviceRuleMatch, device string) bool {
	if match.Transport != "" && match.Transport != driveTransport(device) {
		return false
	}

	if match.Vendor != "" {
		ok, _ := path.Match(match.Vendor, readDriveValue(device, "device/vendor"))
		if !ok {
			return false
		}
	}

	if match.Model != "" {
		ok, _ := path.Match(match.Model, readDriveValue(device, "device/model"))
		if !ok {
			return false
		}
	}

	if match.WWNPrefix != "" {
		// NVMe drives expose their identifier directly, others through their SCSI device.
		wwn := readDriveValue(device, "wwid")
		if wwn == "" {
			wwn = readDriveValue(device, "device/wwid")
		}

		wwn = strings.TrimPrefix(strings.TrimPrefix(wwn, "naa."), "eui.")
		if !strings.HasPrefix(wwn, strings.TrimPrefix(match.WWNPrefix, "0x")) {
			return false
		}
	}

	return true
}

// writeDriveValue updates a sysfs file of a drive when its value differs.
func writeDriveValue(device string, name string, value string) error {
	current := readDriveValue(device, name)

	// The scheduler file lists all the schedulers with the active one within brackets.
	if current == value || strings.Contains(current, "["+value+"]") {
		return nil
	}

	return os.WriteFile(filepath.Join(blockPath, device, name), []byte(value), 0o644)
}

// applyDriveRules applies the matching device rules to a single drive.
func applyDriveRules(rules []api.SystemStorageDeviceRule, device string) error {
	if !strings.HasPrefix(device, "sd") && !strings.HasPrefix(device, "vd") && !strings.HasPrefix(device, "nvme") {
		return nil
	}

	// Skip partitions.
	_, err := os.Stat(filepath.Join(blockPath, device, "partition"))
	if err == nil {
		return nil
	}

	errs := []error{}

	set := func(target string, name string, value string) {
		// Not all devices have all the settings.
		if readDriveValue(target, name) == "" {
			return
		}

		err := writeDriveValue(target, name, value)
		if err != nil {
			errs = append(errs, fmt.Errorf("failed to set %s on %s: %w", name, target, err))
		}
	}

	// The paths of a multipath NVMe namespace hold its request queue and don't get their own events.
	targets := append([]string{device}, nvmePaths(device)...)

	for _, rule := range rules {
		if !deviceRuleMatches(rule.Match, device) {
			continue
		}

		for _, target := range targets {
			if rule.Scheduler != "" {
				set(target, "queue/scheduler", rule.Scheduler)
			}

			if rule.NrRequests > 0 {
				set(target, "queue/nr_requests", strconv.Itoa(rule.NrRequests))
			}

			if rule.MaxSectorsKB > 0 {
				set(target, "queue/max_sectors_kb", strconv.Itoa(rule.MaxSectorsKB))
			}

			if rule.QueueDepth > 0 {
				set(target, "device/queue_depth", strconv.Itoa(rule.QueueDepth))
			}

			if rule.WriteCache != "" {
				set(target, "queue/write_cache", rule.WriteCache)
			}
		}

		if rule.WriteCache != "" {
			// Multipath devices only pick up the mode of their paths when created.
			holders, _ := os.ReadDir(filepath.Join(blockPath, device, "holders"))
			for _, holder := range holders {
				if strings.HasPrefix(readDriveValue(holder.Name(), "dm/uuid"), "mpath-") {
					set(holder.Name(), "queue/write_cache", rule.WriteCache)
				}
			}
		}
	}

	return errors.Join(errs...)
}

// ApplyDeviceRules applies the device rules to all the current drives.
func ApplyDeviceRules(rules []api.SystemStorageDeviceRule) error {
	if len(rules) == 0 {
		return nil
	}

	devices, err := os.ReadDir(blockPath)
	if err != nil {
		return err
	}

	errs := []error{}

	for _, device := range devices {
		// Paths are handled along with their namespace.
		if nvmePathRegex.MatchString(device.Name()) {
			continue
		}

		err := applyDriveRules(rules, device.Name())
		if err != nil {
			errs = append(errs, err)
		}
	}

	return errors.Join(errs...)
}

// WatchDeviceRules applies the current device rules to drives as they show up, until the context is done.
func WatchDeviceRules(ctx context.Context, rules func() []api.SystemStorageDeviceRule, logError func(error)) error {
	// Listen to the events sent by udev once done with its own rules.
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.NETLINK_KOBJECT_UEVENT)
	if err != nil {
		return err
	}

	err = unix.Bind(fd, &unix.SockaddrNetlink{Family: unix.AF_NETLINK, Groups: 2})
	if err != nil {
		_ = unix.Close(fd)

		return err
	}

	go func() {
		<-ctx.Done()

		_ = unix.Close(fd)
	}()

	go func() {
		buf := make([]byte, 65536)

		for {
			n, _, err := unix.Recvfrom(fd, buf, 0)
			if err != nil {
				if errors.Is(err, unix.EINTR) {
					continue
				}

				return
			}

			device := udevBlockDevice(buf[:n])
			if device == "" {
				continue
			}

			err = applyDriveRules(rules(), device)
			if err != nil {
				logError(err)
			}
		}
	}()

	return nil
}

// udevBlockDevice returns the name of the disk a udev event is about, or empty for any other event.
func udevBlockDevice(message []byte) string {
	// The properties follow a binary header which records their offset.
	if len(message) < 20 || !bytes.HasPrefix(message, []byte("libudev\x00")) {
		return ""
	}

	offset := int(binary.NativeEndian.Uint32(message[16:20]))
	if offset > len(message) {
		return ""
	}

	properties := map[string]string{}

	for entry := range bytes.SplitSeq(message[offset:], []byte{0}) {
		key, value, ok := strings.Cut(string(entry), "=")
		if ok {
			properties[key] = value
		}
	}

	if properties["SUBSYSTEM"] != "block" || properties["DEVTYPE"] != "disk" {
		return ""
	}

	if properties["ACTION"] != "add" && properties["ACTION"] != "change" {
		return ""
	}

	return filepath.Base(properties["DEVNAME"])
}
