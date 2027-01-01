package power

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/lxc/incus/v7/shared/revert"

	"github.com/lxc/incus-os/incus-osd/api"
)

const (
	cpu0FreqPath     = "/sys/devices/system/cpu/cpu0/cpufreq/"
	noTurboPath      = "/sys/devices/system/cpu/intel_pstate/no_turbo"
	cpufreqBoostPath = "/sys/devices/system/cpu/cpufreq/boost"
)

// frequencyBoostingControl describes a sysfs file controlling CPU frequency boosting and its enabled/disabled values.
type frequencyBoostingControl struct {
	path          string
	disabledValue string
	enabledValue  string
}

// frequencyBoostingControls lists the possible frequency boosting controls in order of preference.
var frequencyBoostingControls = []frequencyBoostingControl{
	{path: noTurboPath, disabledValue: "1", enabledValue: "0"},
	{path: cpufreqBoostPath, disabledValue: "0", enabledValue: "1"},
}

const cpu0IdlePath = "/sys/devices/system/cpu/cpu0/cpuidle/"

const haltPollPath = "/sys/module/kvm/parameters/halt_poll_ns"

// ErrInvalidConfig is returned when the configuration doesn't pass the validation check.
var ErrInvalidConfig = errors.New("invalid power configuration")

// ApplyPowerConfiguration sets power management related configuration for the system.
func ApplyPowerConfiguration(ctx context.Context, config api.SystemPowerConfig) error {
	// Validate the configuration.
	err := validatePowerConfiguration(config)
	if err != nil {
		return err
	}

	// Revert the configuration if this call fails.
	reverter := revert.New()
	defer reverter.Fail()

	// Get the current power management state before applying the configuration.
	currentState, err := GetPowerState(ctx, config)
	if err != nil {
		return err
	}

	// Only touch the blank timeout when it changes, as setting it wakes the screen.
	screenConfigChanged := config.Screen != nil && config.Screen.BlankTimeout != currentState.Screen.BlankTimeout

	// Revert the governor before epp as it controls what epp is valid.
	reverter.Add(func() {
		_ = applyCPUScalingGovernor(currentState.CPU.ScalingGovernor)
		_ = applyCPUEnergyPerformancePreference(currentState.CPU.EnergyPerformancePreference)
		_ = applyCPUMaxIdleState(currentState.CPU.MaxIdleState)
		_ = applyHaltPolling(currentState.CPU.HaltPolling)

		if screenConfigChanged {
			_ = applyScreenBlankTimeout(currentState.Screen.BlankTimeout)
		}

		_ = applyCPUFrequencyBoosting(currentState.CPU.FrequencyBoosting)

		for _, device := range currentState.PCI {
			_ = applyPowerConfigurationPCI([]api.SystemPowerConfigPCI{{PCIAddress: device.PCIAddress, RuntimePowerManagement: device.RuntimePowerManagement}})
		}
	})

	// Apply the power configuration for CPU, an empty one restores what has a known default.
	cpuConfig := api.SystemPowerConfigCPU{}
	if config.CPU != nil {
		cpuConfig = *config.CPU
	}

	err = applyPowerConfigurationCPU(cpuConfig)
	if err != nil {
		return err
	}

	// Apply the power configuration for the PCI devices.
	err = applyPowerConfigurationPCI(config.PCI)
	if err != nil {
		return err
	}

	// Apply the power configuration for the console screen.
	if screenConfigChanged {
		err := applyScreenBlankTimeout(config.Screen.BlankTimeout)
		if err != nil {
			return err
		}
	}

	// Clear revert functions.
	reverter.Success()

	return nil
}

// validatePowerConfiguration validates the power configuration.
func validatePowerConfiguration(config api.SystemPowerConfig) error {
	if config.CPU != nil {
		err := validatePowerConfigurationCPU(*config.CPU)
		if err != nil {
			return err
		}
	}

	err := validatePowerConfigurationPCI(config.PCI)
	if err != nil {
		return err
	}

	if config.Screen != nil {
		err := validatePowerConfigurationScreen(*config.Screen)
		if err != nil {
			return err
		}
	}

	return nil
}

// validatePowerConfigurationCPU validates power configuration for CPU.
func validatePowerConfigurationCPU(config api.SystemPowerConfigCPU) error {
	err := validateSysfsString("scaling governor", config.ScalingGovernor, cpu0FreqPath+"scaling_available_governors")
	if err != nil {
		return err
	}

	err = validateSysfsString("energy performance preference", config.EnergyPerformancePreference, cpu0FreqPath+"energy_performance_available_preferences")
	if err != nil {
		return err
	}

	err = validateCPUMaxIdleState(config.MaxIdleState)
	if err != nil {
		return err
	}

	err = validateHaltPolling(config.HaltPolling)
	if err != nil {
		return err
	}

	// Check against the running governor when the configuration doesn't set one.
	if config.ScalingGovernor == "" && config.EnergyPerformancePreference != "" {
		runningScalingGovernor, err := readSysfsString(cpu0FreqPath + "scaling_governor")
		if err != nil {
			return err
		}

		config.ScalingGovernor = runningScalingGovernor
	}

	// Energy performance preference can only be "performance" when scaling governor is "performance".
	if config.ScalingGovernor == "performance" && config.EnergyPerformancePreference != "" && config.EnergyPerformancePreference != "performance" {
		return fmt.Errorf("%w: energy performance preference %q can't be used with the \"performance\" scaling governor", ErrInvalidConfig, config.EnergyPerformancePreference)
	}

	// Check the frequency boosting value and whether the system supports it.
	if config.FrequencyBoosting != "" {
		if config.FrequencyBoosting != "enabled" && config.FrequencyBoosting != "disabled" {
			return fmt.Errorf("%w: frequency boosting must be \"enabled\" or \"disabled\"", ErrInvalidConfig)
		}

		control, err := getFrequencyBoostingControl()
		if err != nil {
			return err
		}

		if control == nil {
			return fmt.Errorf("%w: frequency boosting is not available on this system", ErrInvalidConfig)
		}
	}

	return nil
}

// applyPowerConfigurationCPU sets power management related configuration for the CPU of the system.
func applyPowerConfigurationCPU(config api.SystemPowerConfigCPU) error {
	// Apply CPU scaling governor config.
	err := applyCPUScalingGovernor(config.ScalingGovernor)
	if err != nil {
		return err
	}

	// Apply CPU energy performance preference config.
	err = applyCPUEnergyPerformancePreference(config.EnergyPerformancePreference)
	if err != nil {
		return err
	}

	// Apply frequency boosting config.
	err = applyCPUFrequencyBoosting(config.FrequencyBoosting)
	if err != nil {
		return err
	}

	// Apply CPU max idle state config.
	err = applyCPUMaxIdleState(config.MaxIdleState)
	if err != nil {
		return err
	}

	// Apply the virtual CPU halt polling config.
	return applyHaltPolling(config.HaltPolling)
}

// validateHaltPolling returns an error if the provided halt polling time in microseconds isn't usable.
func validateHaltPolling(value string) error {
	if value == "" {
		return nil
	}

	current, err := readSysfsString(haltPollPath)
	if err != nil {
		return err
	}

	if current == "" {
		return fmt.Errorf("%w: halt polling is not available on this system", ErrInvalidConfig)
	}

	duration, err := strconv.ParseUint(value, 10, 32)
	if err != nil || duration > 10000 {
		return fmt.Errorf("%w: halt polling must be between 0 and 10000 microseconds", ErrInvalidConfig)
	}

	return nil
}

// applyHaltPolling sets how long an idle virtual CPU is polled for before its thread is put to sleep.
func applyHaltPolling(value string) error {
	current, err := readSysfsString(haltPollPath)
	if err != nil || current == "" {
		return err
	}

	// Restore the kernel default when unset.
	if value == "" {
		value = "200"
		if runtime.GOARCH == "arm64" {
			value = "500"
		}
	}

	duration, err := strconv.ParseUint(value, 10, 32)
	if err != nil {
		return err
	}

	return writeSysfs(haltPollPath, strconv.FormatUint(duration*1000, 10))
}

// getHaltPolling returns the virtual CPU halt polling time in microseconds, or empty if unavailable.
func getHaltPolling() (string, error) {
	value, err := readSysfsString(haltPollPath)
	if err != nil || value == "" {
		return "", err
	}

	duration, err := strconv.ParseUint(value, 10, 64)
	if err != nil {
		return "", err
	}

	return strconv.FormatUint(duration/1000, 10), nil
}

// getCPUIdleStates returns the idle states of the first CPU, shallowest first.
func getCPUIdleStates() ([]string, error) {
	states := []string{}

	for i := 0; ; i++ {
		name, err := readSysfsString(fmt.Sprintf("%sstate%d/name", cpu0IdlePath, i))
		if err != nil {
			return nil, err
		}

		if name == "" {
			break
		}

		states = append(states, name)
	}

	return states, nil
}

// getCPUMaxIdleState returns the deepest enabled idle state of the first CPU.
func getCPUMaxIdleState(states []string) (string, error) {
	maxState := ""

	for i, name := range states {
		disabled, err := readSysfsString(fmt.Sprintf("%sstate%d/disable", cpu0IdlePath, i))
		if err != nil {
			return "", err
		}

		if disabled == "0" {
			maxState = name
		}
	}

	return maxState, nil
}

// validateCPUMaxIdleState returns an error if the provided idle state isn't available.
func validateCPUMaxIdleState(state string) error {
	if state == "" {
		return nil
	}

	states, err := getCPUIdleStates()
	if err != nil {
		return err
	}

	if len(states) == 0 {
		return fmt.Errorf("%w: max idle state is not available on this system", ErrInvalidConfig)
	}

	if !slices.Contains(states, state) {
		return fmt.Errorf("%w: max idle state %q is not available (available: %s)", ErrInvalidConfig, state, strings.Join(states, ", "))
	}

	return nil
}

// applyCPUMaxIdleState disables the idle states deeper than the provided one on all CPUs.
func applyCPUMaxIdleState(state string) error {
	if state == "" {
		return nil
	}

	states, err := getCPUIdleStates()
	if err != nil {
		return err
	}

	disable := "0"

	for i, name := range states {
		err := writeSysfs(fmt.Sprintf("/sys/devices/system/cpu/cpu*/cpuidle/state%d/disable", i), disable)
		if err != nil {
			return err
		}

		if name == state {
			disable = "1"
		}
	}

	return nil
}

// applyCPUScalingGovernor sets the provided scaling governor on all CPUs.
func applyCPUScalingGovernor(governor string) error {
	if governor == "" {
		return nil
	}

	// Apply the governor to every CPU.
	err := writeSysfs("/sys/devices/system/cpu/cpu*/cpufreq/scaling_governor", governor)
	if err != nil {
		return err
	}

	return nil
}

// applyCPUEnergyPerformancePreference sets the provided energy performance preference on all CPUs.
func applyCPUEnergyPerformancePreference(epp string) error {
	if epp == "" {
		return nil
	}

	// Apply the EPP to every CPU.
	err := writeSysfs("/sys/devices/system/cpu/cpu*/cpufreq/energy_performance_preference", epp)
	if err != nil {
		if errors.Is(err, syscall.EBUSY) {
			return fmt.Errorf("energy performance preference %q can't be set while using the current scaling governor", epp)
		}

		return err
	}

	return nil
}

// applyCPUFrequencyBoosting enables or disables frequency boosting.
func applyCPUFrequencyBoosting(option string) error {
	if option == "" {
		return nil
	}

	control, err := getFrequencyBoostingControl()
	if err != nil {
		return err
	}

	if control == nil {
		return fmt.Errorf("%w: frequency boosting is not available on this system", ErrInvalidConfig)
	}

	value := control.enabledValue
	if option == "disabled" {
		value = control.disabledValue
	}

	err = writeSysfs(control.path, value)
	if err != nil {
		// The kernel refuses to enable boosting when the firmware has it disabled.
		if option == "enabled" && errors.Is(err, syscall.EPERM) {
			return fmt.Errorf("%w: frequency boosting can't be enabled as it is disabled in the firmware", ErrInvalidConfig)
		}

		return err
	}

	return nil
}

// GetPowerState returns current power management related settings from the running system.
func GetPowerState(_ context.Context, config api.SystemPowerConfig) (api.SystemPowerState, error) {
	cpuState, err := getPowerStateCPU()
	if err != nil {
		return api.SystemPowerState{}, err
	}

	pciState, err := getPowerStatePCI(config.PCI)
	if err != nil {
		return api.SystemPowerState{}, err
	}

	screenState, err := getPowerStateScreen()
	if err != nil {
		return api.SystemPowerState{}, err
	}

	return api.SystemPowerState{
		CPU:    cpuState,
		PCI:    pciState,
		Screen: screenState,
	}, nil
}

// getPowerStateCPU returns current power management related state for CPU.
func getPowerStateCPU() (api.SystemPowerStateCPU, error) {
	scalingDriver, err := readSysfsString(cpu0FreqPath + "scaling_driver")
	if err != nil {
		return api.SystemPowerStateCPU{}, err
	}

	scalingGovernor, err := readSysfsString(cpu0FreqPath + "scaling_governor")
	if err != nil {
		return api.SystemPowerStateCPU{}, err
	}

	scalingAvailableGovernors, err := readSysfsList(cpu0FreqPath + "scaling_available_governors")
	if err != nil {
		return api.SystemPowerStateCPU{}, err
	}

	energyPerformancePreference, err := readSysfsString(cpu0FreqPath + "energy_performance_preference")
	if err != nil {
		return api.SystemPowerStateCPU{}, err
	}

	energyPerformanceAvailablePreferences, err := readSysfsList(cpu0FreqPath + "energy_performance_available_preferences")
	if err != nil {
		return api.SystemPowerStateCPU{}, err
	}

	// Left empty when the system has no frequency boosting control.
	frequencyBoosting := ""

	control, err := getFrequencyBoostingControl()
	if err != nil {
		return api.SystemPowerStateCPU{}, err
	}

	if control != nil {
		value, err := readSysfsString(control.path)
		if err != nil {
			return api.SystemPowerStateCPU{}, err
		}

		frequencyBoosting = "enabled"
		if value == control.disabledValue {
			frequencyBoosting = "disabled"
		}
	}

	availableIdleStates, err := getCPUIdleStates()
	if err != nil {
		return api.SystemPowerStateCPU{}, err
	}

	maxIdleState, err := getCPUMaxIdleState(availableIdleStates)
	if err != nil {
		return api.SystemPowerStateCPU{}, err
	}

	haltPolling, err := getHaltPolling()
	if err != nil {
		return api.SystemPowerStateCPU{}, err
	}

	return api.SystemPowerStateCPU{
		ScalingDriver:                         scalingDriver,
		ScalingGovernor:                       scalingGovernor,
		ScalingAvailableGovernors:             scalingAvailableGovernors,
		EnergyPerformancePreference:           energyPerformancePreference,
		EnergyPerformanceAvailablePreferences: energyPerformanceAvailablePreferences,
		FrequencyBoosting:                     frequencyBoosting,
		MaxIdleState:                          maxIdleState,
		AvailableIdleStates:                   availableIdleStates,
		HaltPolling:                           haltPolling,
	}, nil
}

// readSysfsString returns whitespace trimmed content of a sysfs file, or an empty string if the path doesn't exist.
func readSysfsString(path string) (string, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", nil
		}

		return "", err
	}

	return strings.TrimSpace(string(content)), nil
}

// readSysfsList returns a list of strings for a sysfs file, or empty if the path doesn't exist.
func readSysfsList(path string) ([]string, error) {
	content, err := readSysfsString(path)
	if err != nil {
		return nil, err
	}

	return strings.Fields(content), nil
}

// validateSysfsString returns an error if the provided value is not found in the sysfs path or there's no available value.
func validateSysfsString(name string, value string, path string) error {
	// Skip checking on unset/default value.
	if value == "" {
		return nil
	}

	available, err := readSysfsList(path)
	if err != nil {
		return err
	}

	if len(available) == 0 {
		return fmt.Errorf("%w: %s is not available on this system", ErrInvalidConfig, name)
	}

	if !slices.Contains(available, value) {
		return fmt.Errorf("%w: %s %q is not available (available: %s)", ErrInvalidConfig, name, value, strings.Join(available, ", "))
	}

	return nil
}

// writeSysfs writes the value to all matching paths based on the pattern.
func writeSysfs(pattern string, value string) error {
	entries, err := filepath.Glob(pattern)
	if err != nil {
		return err
	}

	for _, entry := range entries {
		err := os.WriteFile(entry, []byte(value+"\n"), 0o644)
		if err != nil {
			return err
		}
	}

	return nil
}

// getFrequencyBoostingControl returns the frequency boosting control of the system, or nil if it has none.
func getFrequencyBoostingControl() (*frequencyBoostingControl, error) {
	for _, control := range frequencyBoostingControls {
		value, err := readSysfsString(control.path)
		if err != nil {
			return nil, err
		}

		if value != "" {
			return &control, nil
		}
	}

	return nil, nil //nolint:nilnil
}
