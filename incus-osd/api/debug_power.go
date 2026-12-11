package api

// DebugPowerIdleState represents the use of a CPU idle state across all CPUs.
// The time is in microseconds and the share is the percentage of the total CPU time spent in the state.
type DebugPowerIdleState struct {
	Name        string  `json:"name"         yaml:"name"`
	Description string  `json:"description"  yaml:"description"`
	ExitLatency int     `json:"exit_latency" yaml:"exit_latency"`
	Disabled    bool    `json:"disabled"     yaml:"disabled"`
	Entries     uint64  `json:"entries"      yaml:"entries"`
	Time        uint64  `json:"time"         yaml:"time"`
	Share       float64 `json:"share"        yaml:"share"`
}

// DebugPowerFrequency represents the current CPU frequencies in kHz.
type DebugPowerFrequency struct {
	Minimum int `json:"minimum" yaml:"minimum"`
	Maximum int `json:"maximum" yaml:"maximum"`
	Average int `json:"average" yaml:"average"`
}

// DebugPower represents CPU power management debug information for the system.
// Idle state use covers the requested duration, or the time since boot when it is zero.
//
// swagger:model
type DebugPower struct {
	Duration     int                   `json:"duration"            yaml:"duration"`
	CPUs         int                   `json:"cpus"                yaml:"cpus"`
	IdleDriver   string                `json:"idle_driver"         yaml:"idle_driver"`
	IdleGovernor string                `json:"idle_governor"       yaml:"idle_governor"`
	IdleStates   []DebugPowerIdleState `json:"idle_states"         yaml:"idle_states"`
	Frequency    *DebugPowerFrequency  `json:"frequency,omitempty" yaml:"frequency,omitempty"`
}
