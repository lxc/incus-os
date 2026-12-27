package kernel

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/lxc/incus/v7/shared/units"
	"golang.org/x/sys/unix"

	"github.com/lxc/incus-os/incus-osd/api"
)

const (
	gpuMemoryLimitPath       = "/etc/modprobe.d/99-local-gpu-memory.conf"
	numaBalancingPath        = "/proc/sys/kernel/numa_balancing"
	transparentHugepagesPath = "/sys/kernel/mm/transparent_hugepage/enabled"
)

// transparentHugepagesModes lists the supported transparent hugepages modes.
var transparentHugepagesModes = []string{"always", "madvise", "never"}

// validateMemoryConfig checks the memory configuration.
func validateMemoryConfig(config *api.SystemKernelConfigMemory) error {
	if config.PersistentHugepages < 0 {
		return errors.New("persistent hugepages count cannot be negative")
	}

	if config.TransparentHugepages != "" && !slices.Contains(transparentHugepagesModes, config.TransparentHugepages) {
		return fmt.Errorf("unsupported transparent_hugepages value, must be one of %v", transparentHugepagesModes)
	}

	if config.NUMABalancing != "" && config.NUMABalancing != "enabled" && config.NUMABalancing != "disabled" {
		return errors.New("unsupported numa_balancing value, must be enabled or disabled")
	}

	_, err := parseGPUMemoryLimit(config.GPUMemoryLimit)

	return err
}

// parseGPUMemoryLimit returns the GPU memory limit in pages, 0 means the kernel default.
func parseGPUMemoryLimit(limit string) (int64, error) {
	if limit == "" {
		return 0, nil
	}

	size, err := units.ParseByteSizeString(limit)
	if err != nil {
		return 0, err
	}

	if size < 0 {
		return 0, errors.New("GPU memory limit cannot be negative")
	}

	var info unix.Sysinfo_t

	err = unix.Sysinfo(&info)
	if err != nil {
		return 0, err
	}

	if uint64(size) > info.Totalram*uint64(info.Unit) {
		return 0, errors.New("GPU memory limit cannot exceed the system memory")
	}

	return size / int64(os.Getpagesize()), nil
}

// applyGPUMemoryLimit sets the memory limit of the kernel GPU memory manager for the next boot.
func applyGPUMemoryLimit(limit string) error {
	pages, err := parseGPUMemoryLimit(limit)
	if err != nil {
		return err
	}

	// Without a limit, the kernel default applies.
	if pages == 0 {
		err = os.Remove(gpuMemoryLimitPath)
		if err != nil && !os.IsNotExist(err) {
			return err
		}

		return nil
	}

	err = os.MkdirAll("/etc/modprobe.d/", 0o755)
	if err != nil {
		return err
	}

	return os.WriteFile(gpuMemoryLimitPath, fmt.Appendf(nil, "options ttm pages_limit=%d\n", pages), 0o644)
}

// applyTransparentHugepages sets the transparent hugepages mode, an empty mode restores the default.
func applyTransparentHugepages(mode string) error {
	if mode == "" {
		mode = "madvise"
	}

	err := os.WriteFile(transparentHugepagesPath, []byte(mode), 0o644)
	if err != nil && !os.IsNotExist(err) {
		return err
	}

	return nil
}

// zramSwapEnabled returns whether the configuration asks for a zram-backed swap device.
func zramSwapEnabled(config *api.SystemKernelConfigMemory) bool {
	if config.ZramSwapSize == "" {
		return false
	}

	capacity, err := units.ParseByteSizeString(config.ZramSwapSize)

	return err == nil && capacity > 0
}

// RefreshMemoryState updates the kernel state struct with the current memory management settings.
func RefreshMemoryState(kernelState *api.SystemKernelState) {
	if kernelState.Memory == nil {
		kernelState.Memory = new(api.SystemKernelStateMemory)
	}

	kernelState.Memory.NUMABalancing = ""
	kernelState.Memory.TransparentHugepages = ""

	// The active mode is the one within brackets.
	value, err := os.ReadFile(transparentHugepagesPath)
	if err == nil {
		for mode := range strings.FieldsSeq(string(value)) {
			if strings.HasPrefix(mode, "[") {
				kernelState.Memory.TransparentHugepages = strings.Trim(mode, "[]")
			}
		}
	}

	value, err = os.ReadFile(numaBalancingPath)
	if err == nil {
		kernelState.Memory.NUMABalancing = "enabled"
		if strings.TrimSpace(string(value)) == "0" {
			kernelState.Memory.NUMABalancing = "disabled"
		}
	}
}
