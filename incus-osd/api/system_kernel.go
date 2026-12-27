package api

// SystemKernelConfig holds the kernel-level configuration data.
type SystemKernelConfig struct {
	Console          []SystemKernelConfigConsole `json:"console,omitempty"           yaml:"console,omitempty"`
	BlacklistModules []string                    `json:"blacklist_modules,omitempty" yaml:"blacklist_modules,omitempty"`
	CPU              *SystemKernelConfigCPU      `json:"cpu,omitempty"               yaml:"cpu,omitempty"`
	Memory           *SystemKernelConfigMemory   `json:"memory,omitempty"            yaml:"memory,omitempty"`
	Network          *SystemKernelConfigNetwork  `json:"network,omitempty"           yaml:"network,omitempty"`
	PCI              *SystemKernelConfigPCI      `json:"pci,omitempty"               yaml:"pci,omitempty"`
	ZFS              *SystemKernelConfigZFS      `json:"zfs,omitempty"               yaml:"zfs,omitempty"`
}

// SystemKernelConfigZFS holds ZFS-specific kernel configuration.
type SystemKernelConfigZFS struct {
	ARCMaxSize              string `json:"arc_max_size,omitempty"                yaml:"arc_max_size,omitempty"`
	VdevAsyncReadMaxActive  int    `json:"vdev_async_read_max_active,omitempty"  yaml:"vdev_async_read_max_active,omitempty"`
	VdevAsyncWriteMaxActive int    `json:"vdev_async_write_max_active,omitempty" yaml:"vdev_async_write_max_active,omitempty"`
	VdevSyncReadMaxActive   int    `json:"vdev_sync_read_max_active,omitempty"   yaml:"vdev_sync_read_max_active,omitempty"`
	VdevSyncWriteMaxActive  int    `json:"vdev_sync_write_max_active,omitempty"  yaml:"vdev_sync_write_max_active,omitempty"`
}

// SystemKernelConfigCPU holds CPU-specific kernel configuration.
type SystemKernelConfigCPU struct {
	DisableThermalProtection bool `json:"disable_thermal_protection,omitempty" yaml:"disable_thermal_protection,omitempty"`
	InterruptBalancing       bool `json:"interrupt_balancing,omitempty"        yaml:"interrupt_balancing,omitempty"`
}

// SystemKernelConfigConsole holds console-specific kernel configuration.
type SystemKernelConfigConsole struct {
	Device   string `json:"device"              yaml:"device"`
	BaudRate int    `json:"baud_rate,omitempty" yaml:"baud_rate,omitempty"`
}

// SystemKernelConfigMemory holds memory-specific kernel configuration.
type SystemKernelConfigMemory struct {
	GPUMemoryLimit       string `json:"gpu_memory_limit,omitempty"      yaml:"gpu_memory_limit,omitempty"`
	NUMABalancing        string `json:"numa_balancing,omitempty"        yaml:"numa_balancing,omitempty"`
	PersistentHugepages  int    `json:"persistent_hugepages"            yaml:"persistent_hugepages"`
	TransparentHugepages string `json:"transparent_hugepages,omitempty" yaml:"transparent_hugepages,omitempty"`
	ZramSwapSize         string `json:"zram_swap_size"                  yaml:"zram_swap_size"`
}

// SystemKernelConfigNetwork holds network-specific kernel configuration.
type SystemKernelConfigNetwork struct {
	BufferSize             int    `json:"buffer_size,omitempty"              yaml:"buffer_size,omitempty"`
	NetdevMaxBacklog       int    `json:"netdev_max_backlog,omitempty"       yaml:"netdev_max_backlog,omitempty"`
	QueuingDiscipline      string `json:"queuing_discipline,omitempty"       yaml:"queuing_discipline,omitempty"`
	TCPCongestionAlgorithm string `json:"tcp_congestion_algorithm,omitempty" yaml:"tcp_congestion_algorithm,omitempty"`
	TCPMTUProbing          bool   `json:"tcp_mtu_probing,omitempty"          yaml:"tcp_mtu_probing,omitempty"`
}

// SystemKernelConfigPCI holds PCI-specific kernel configuration.
type SystemKernelConfigPCI struct {
	Passthrough []SystemKernelConfigPCIPassthrough `json:"passthrough,omitempty" yaml:"passthrough,omitempty"`
	SRIOV       []SystemKernelConfigPCISRIOV       `json:"sriov,omitempty"       yaml:"sriov,omitempty"`
}

// SystemKernelConfigPCISRIOV defines the number of SR-IOV virtual functions to create on a PCI device.
type SystemKernelConfigPCISRIOV struct {
	PCIAddress string `json:"pci_address"         yaml:"pci_address"`
	Switchdev  bool   `json:"switchdev,omitempty" yaml:"switchdev,omitempty"`
	VFCount    int    `json:"vf_count"            yaml:"vf_count"`
}

// SystemKernelConfigPCIPassthrough defines a specific PCI device that should be made available for passthrough to a VM.
type SystemKernelConfigPCIPassthrough struct {
	VendorID   string `json:"vendor_id"             yaml:"vendor_id"`
	ProductID  string `json:"product_id"            yaml:"product_id"`
	PCIAddress string `json:"pci_address,omitempty" yaml:"pci_address,omitempty"`
}

// SystemKernelState represents state for the system's kernel-level configuration.
type SystemKernelState struct {
	Clock  *SystemKernelStateClock  `json:"clock,omitempty"  yaml:"clock,omitempty"`
	Memory *SystemKernelStateMemory `json:"memory,omitempty" yaml:"memory,omitempty"`
}

// SystemKernelStateClock reports the kernel timekeeping clock source.
type SystemKernelStateClock struct {
	Source           string   `json:"source"            yaml:"source"`
	AvailableSources []string `json:"available_sources" yaml:"available_sources"`
}

// SystemKernelStateMemory represents state for the system's kernel-level memory configuration.
type SystemKernelStateMemory struct {
	NUMABalancing        string                           `json:"numa_balancing,omitempty"        yaml:"numa_balancing,omitempty"`
	TransparentHugepages string                           `json:"transparent_hugepages,omitempty" yaml:"transparent_hugepages,omitempty"`
	ZramSwap             *SystemKernelStateMemoryZramSwap `json:"zram_swap,omitempty"             yaml:"zram_swap,omitempty"`
}

// SystemKernelStateMemoryZramSwap reports statistics about the configured zram-backed swap device, if present.
// Reported sizes are in bytes.
type SystemKernelStateMemoryZramSwap struct {
	Disksize         int     `json:"disk_size"         yaml:"disk_size"`
	UncompressedSize int     `json:"uncompressed_size" yaml:"uncompressed_size"`
	CompressedSize   int     `json:"compressed_size"   yaml:"compressed_size"`
	CompressionRatio float64 `json:"compression_ratio" yaml:"compression_ratio"`
	TotalMemoryUse   int     `json:"total_memory_use"  yaml:"total_memory_use"`
}

// SystemKernel defines a struct to hold information about the system's kernel-level configuration.
//
// swagger:model
type SystemKernel struct {
	Config SystemKernelConfig `json:"config" yaml:"config"`
	State  SystemKernelState  `incusos:"-"   json:"state"  yaml:"state"`
}
