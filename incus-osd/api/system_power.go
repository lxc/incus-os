package api

// SystemPowerConfig holds power management related configuration for the system.
type SystemPowerConfig struct {
	CPU    *SystemPowerConfigCPU    `json:"cpu,omitempty"    yaml:"cpu,omitempty"`
	PCI    []SystemPowerConfigPCI   `json:"pci,omitempty"    yaml:"pci,omitempty"`
	Screen *SystemPowerConfigScreen `json:"screen,omitempty" yaml:"screen,omitempty"`
}

// SystemPowerConfigCPU holds power management related configuration for CPU.
type SystemPowerConfigCPU struct {
	ScalingGovernor             string `json:"scaling_governor,omitempty"              yaml:"scaling_governor,omitempty"`
	EnergyPerformancePreference string `json:"energy_performance_preference,omitempty" yaml:"energy_performance_preference,omitempty"`
	FrequencyBoosting           string `json:"frequency_boosting,omitempty"            yaml:"frequency_boosting,omitempty"`
	MaxIdleState                string `json:"max_idle_state,omitempty"                yaml:"max_idle_state,omitempty"`
	HaltPolling                 string `json:"halt_polling,omitempty"                  yaml:"halt_polling,omitempty"`
}

// SystemPowerConfigPCI holds power management related configuration for a PCI device.
type SystemPowerConfigPCI struct {
	PCIAddress             string `json:"pci_address"              yaml:"pci_address"`
	RuntimePowerManagement string `json:"runtime_power_management" yaml:"runtime_power_management"`
}

// SystemPowerConfigScreen holds power management related configuration for screen.
type SystemPowerConfigScreen struct {
	BlankTimeout int `json:"blank_timeout,omitempty" yaml:"blank_timeout,omitempty"`
}

// SystemPowerState represents state for the system's power management configuration.
type SystemPowerState struct {
	CPU    SystemPowerStateCPU    `json:"cpu"           yaml:"cpu"`
	PCI    []SystemPowerStatePCI  `json:"pci,omitempty" yaml:"pci,omitempty"`
	Screen SystemPowerStateScreen `json:"screen"        yaml:"screen"`
}

// SystemPowerStateCPU represents state for the system's CPU related power management configuration.
type SystemPowerStateCPU struct {
	ScalingDriver                         string   `json:"scaling_driver"                           yaml:"scaling_driver"`
	ScalingGovernor                       string   `json:"scaling_governor"                         yaml:"scaling_governor"`
	ScalingAvailableGovernors             []string `json:"scaling_available_governors"              yaml:"scaling_available_governors"`
	EnergyPerformancePreference           string   `json:"energy_performance_preference"            yaml:"energy_performance_preference"`
	EnergyPerformanceAvailablePreferences []string `json:"energy_performance_available_preferences" yaml:"energy_performance_available_preferences"`
	FrequencyBoosting                     string   `json:"frequency_boosting"                       yaml:"frequency_boosting"`
	MaxIdleState                          string   `json:"max_idle_state"                           yaml:"max_idle_state"`
	AvailableIdleStates                   []string `json:"available_idle_states"                    yaml:"available_idle_states"`
	HaltPolling                           string   `json:"halt_polling,omitempty"                   yaml:"halt_polling,omitempty"`
}

// SystemPowerStatePCI represents state for the power management of a configured PCI device.
type SystemPowerStatePCI struct {
	PCIAddress             string `json:"pci_address"              yaml:"pci_address"`
	RuntimePowerManagement string `json:"runtime_power_management" yaml:"runtime_power_management"`
	RuntimeStatus          string `json:"runtime_status"           yaml:"runtime_status"`
}

// SystemPowerStateScreen represents state for the system's screen related power management configuration.
type SystemPowerStateScreen struct {
	BlankTimeout int `json:"blank_timeout" yaml:"blank_timeout"`
}

// SystemPower defines a struct to hold information about the system's power management configuration and its state.
//
// swagger:model
type SystemPower struct {
	Config SystemPowerConfig `json:"config" yaml:"config"`
	State  SystemPowerState  `incusos:"-"   json:"state"  yaml:"state"`
}
