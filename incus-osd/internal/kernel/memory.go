package kernel

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/lxc/incus/v7/shared/units"

	"github.com/lxc/incus-os/incus-osd/api"
)

const (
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

	return nil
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
