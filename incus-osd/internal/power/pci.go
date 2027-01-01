package power

import (
	"fmt"
	"path/filepath"
	"regexp"

	"github.com/lxc/incus-os/incus-osd/api"
)

const pciDevicesPath = "/sys/bus/pci/devices"

var pciAddressRegex = regexp.MustCompile(`^[0-9a-f]{4}:[0-9a-f]{2}:[0-9a-f]{2}\.[0-7]$`)

// pciRuntimePMValues maps the runtime power management setting to the value of the power/control file.
var pciRuntimePMValues = map[string]string{
	"enabled":  "auto",
	"disabled": "on",
}

// pciRuntimePMPath returns the runtime power management control file of a PCI device.
func pciRuntimePMPath(pciAddress string) string {
	return filepath.Join(pciDevicesPath, pciAddress, "power", "control")
}

// validatePowerConfigurationPCI validates power configuration for PCI devices.
func validatePowerConfigurationPCI(config []api.SystemPowerConfigPCI) error {
	seen := map[string]bool{}

	for _, c := range config {
		if !pciAddressRegex.MatchString(c.PCIAddress) {
			return fmt.Errorf("%w: invalid PCI address %q", ErrInvalidConfig, c.PCIAddress)
		}

		if seen[c.PCIAddress] {
			return fmt.Errorf("%w: duplicate PCI address %q", ErrInvalidConfig, c.PCIAddress)
		}

		seen[c.PCIAddress] = true

		_, ok := pciRuntimePMValues[c.RuntimePowerManagement]
		if !ok {
			return fmt.Errorf("%w: runtime power management of PCI device %q must be \"enabled\" or \"disabled\"", ErrInvalidConfig, c.PCIAddress)
		}

		current, err := readSysfsString(pciRuntimePMPath(c.PCIAddress))
		if err != nil {
			return err
		}

		if current == "" {
			return fmt.Errorf("%w: PCI device %q not found", ErrInvalidConfig, c.PCIAddress)
		}
	}

	return nil
}

// applyPowerConfigurationPCI sets the runtime power management of the configured PCI devices.
func applyPowerConfigurationPCI(config []api.SystemPowerConfigPCI) error {
	for _, c := range config {
		err := writeSysfs(pciRuntimePMPath(c.PCIAddress), pciRuntimePMValues[c.RuntimePowerManagement])
		if err != nil {
			return err
		}
	}

	return nil
}

// getPowerStatePCI returns the current power management state of the configured PCI devices.
func getPowerStatePCI(config []api.SystemPowerConfigPCI) ([]api.SystemPowerStatePCI, error) {
	state := make([]api.SystemPowerStatePCI, 0, len(config))

	for _, c := range config {
		control, err := readSysfsString(pciRuntimePMPath(c.PCIAddress))
		if err != nil {
			return nil, err
		}

		// Skip devices which are no longer present.
		if control == "" {
			continue
		}

		runtimeStatus, err := readSysfsString(filepath.Join(pciDevicesPath, c.PCIAddress, "power", "runtime_status"))
		if err != nil {
			return nil, err
		}

		runtimePM := "enabled"
		if control == "on" {
			runtimePM = "disabled"
		}

		state = append(state, api.SystemPowerStatePCI{
			PCIAddress:             c.PCIAddress,
			RuntimePowerManagement: runtimePM,
			RuntimeStatus:          runtimeStatus,
		})
	}

	return state, nil
}
