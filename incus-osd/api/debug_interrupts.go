package api

// DebugInterrupt represents a device interrupt and where it gets handled.
type DebugInterrupt struct {
	ID                int            `json:"id"                 yaml:"id"`
	Chip              string         `json:"chip"               yaml:"chip"`
	Devices           []string       `json:"devices"            yaml:"devices"`
	Affinity          string         `json:"affinity"           yaml:"affinity"`
	EffectiveAffinity string         `json:"effective_affinity" yaml:"effective_affinity"`
	NUMANode          int            `json:"numa_node"          yaml:"numa_node"`
	Count             uint64         `json:"count"              yaml:"count"`
	CPUs              map[int]uint64 `json:"cpus"               yaml:"cpus"`
}

// DebugInterruptsCPU represents the device interrupts handled by a CPU.
type DebugInterruptsCPU struct {
	ID    int    `json:"id"    yaml:"id"`
	Count uint64 `json:"count" yaml:"count"`
}

// DebugInterrupts represents the distribution of device interrupts across CPUs.
// Counts cover the requested duration, or the time since boot when it is zero.
//
// swagger:model
type DebugInterrupts struct {
	Duration   int                  `json:"duration"   yaml:"duration"`
	Balancing  bool                 `json:"balancing"  yaml:"balancing"`
	CPUs       []DebugInterruptsCPU `json:"cpus"       yaml:"cpus"`
	Interrupts []DebugInterrupt     `json:"interrupts" yaml:"interrupts"`
}
