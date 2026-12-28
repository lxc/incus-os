# Kernel

IncusOS exposes a limited set of configuration knobs for adjusting kernel-level settings. A system reboot may be required for changes to fully take effect.

## Configuration options

Configuration fields are defined in the [`SystemKernelConfig` struct](https://github.com/lxc/incus-os/blob/main/incus-osd/api/system_kernel.go).

The following configuration options can be set:

* `blacklist_modules`: A list of one or more kernel modules to blacklist. Typically useful when passing through PCI devices to virtual machines.

* `console`: A list of additional console devices used by the IncusOS terminal user interface. Changes apply on the next boot.
   * `device`: The path of the console device, such as `/dev/ttyS1`.
   * `baud_rate`: Optional; the speed to configure on that console device.

* `cpu`: Change CPU-specific settings.
   * `disable_thermal_protection`: Optional; when true, the kernel stops acting on thermal zone trip points and thermal management is left to the firmware. Useful on boards such as the Raspberry Pi 4 where the firmware already throttles the processor but the critical trip point it exposes to the kernel triggers a shutdown.
   * `interrupt_balancing`: Optional; when true, the `irqbalance` daemon is started to spread device interrupts across CPUs based on load. The kernel already spreads the interrupts of most storage and network devices on its own, so this is only useful when [the interrupt distribution](../debugging.md#interrupts) shows a few CPUs handling most of them. IncusOS will immediately apply this change without requiring a reboot.

* `memory`: Change `sysctl` values or other settings that impact the system's memory configuration
   * `gpu_memory_limit`: Optional; a human-readable string such as "96GiB" that defines how much system memory the GPU drivers may allocate, which matters on systems where the GPU shares the system memory. When unset or "0", the kernel default of half of the system memory is used. Memory handed to the GPU is no longer available to the rest of the system, so leave enough for IncusOS and its instances. A reboot is required for this change to take effect.
   * `numa_balancing`: Optional; `enabled` or `disabled` to control the automatic migration of memory towards the NUMA node of the tasks using it. Disabling it avoids the latency of the page scanning it relies on, which mostly makes sense when instances are pinned to NUMA nodes. When unset, the kernel default is used, which is to enable it on systems with more than one NUMA node. Removing it only takes effect on the next boot.
   * `persistent_hugepages`: Optional; number of persistent hugepages to allocate.
   * `transparent_hugepages`: Optional; one of `always`, `madvise` or `never` to control when the kernel backs memory with transparent hugepages. Defaults to `madvise`, which already covers virtual machine memory.
   * `zram_swap_size`: Optional; a human-readable string such as "4GiB" that defines the size of the zram-backed swap device to create. While such a device is configured, IncusOS also raises `vm.swappiness` to `100` and disables swap read-ahead. A value of "0" will disable any existing zram-backed swap that may exist. IncusOS will attempt to immediately apply this change without requiring a reboot.

* `network`: Change `sysctl` values that impact the system's network configuration.
   * `buffer_size`: Optional; configure the maximum buffer size used when setting the `net.ipv4.tcp_rmem`, `net.ipv4.tcp_wmem`, `net.core.rmem_max`, and `net.core.wmem_max` `sysctl` fields.

   * `netdev_max_backlog`: Optional; configure the value of the `net.core.netdev_max_backlog` `sysctl` field, defaults to `1000`.

   * `queuing_discipline`: Optional; configure the value of the `net.core.default_qdisc` `sysctl` field.

   * `tcp_congestion_algorithm`: Optional; configure the TCP congestion algorithm used by the system, defaults to `bbr`.

   * `tcp_mtu_probing`: Optional; if `true`, enable TCP MTU probing through the `net.ipv4.tcp_mtu_probing` `sysctl` field.

* `pci`: Change PCI device configuration.
   * `passthrough`: Configure one or more PCI devices for pass-through to a virtual machine:
      * `vendor_id`: The PCI vendor ID
      * `product_id`: The PCI product ID
      * `pci_address`: Optional; if specified the system will attempt to unbind the given PCI device from its existing driver and configure it for passing though to a virtual machine without requiring a reboot.
   * `sriov`: Configure the number of SR-IOV virtual functions to create on one or more PCI devices. IncusOS will attempt to immediately apply this change without requiring a reboot.
      * `pci_address`: The PCI address of the device.
      * `vf_count`: The number of virtual functions to create, which can't exceed the maximum supported by the device.
      * `switchdev`: Optional and only valid for network devices with an embedded switch. If `true`, the embedded switch is set to `switchdev` mode, which is needed for features such as live-migration of virtual functions. When unset or `false`, a network device found in `switchdev` mode is switched back to `legacy` mode. Setting it to `true` on any other kind of SR-IOV device is an error.

* `zfs`: Change ZFS-specific settings.
   * `arc_max_size`: Optional; a human-readable string such as "8GiB" that defines the maximum size of the ZFS ARC. When unset or "0", the ZFS default is used. IncusOS will attempt to immediately apply this change without requiring a reboot. Removing it or setting it to "0" only takes effect on the next boot.
   * `vdev_async_read_max_active`: Optional; the maximum number of asynchronous reads, such as read-ahead, that ZFS issues to each drive at once. Must be at least `1`. When unset, the ZFS default is used. Removing it only takes effect on the next boot.
   * `vdev_async_write_max_active`: Optional; the maximum number of asynchronous writes, such as buffered writes, that ZFS issues to each drive at once. Must be at least `2`. When unset, the ZFS default is used. Removing it only takes effect on the next boot.
   * `vdev_sync_read_max_active`: Optional; the maximum number of synchronous reads that ZFS issues to each drive at once. Must be at least `10`. When unset, the ZFS default is used. Removing it only takes effect on the next boot.
   * `vdev_sync_write_max_active`: Optional; the maximum number of synchronous writes that ZFS issues to each drive at once. Must be at least `10`. When unset, the ZFS default is used. Removing it only takes effect on the next boot.

## State

The following state is reported alongside the configuration:

* `clock`: The kernel timekeeping clock source.
   * `source`: The clock source currently in use, for example `tsc` or `kvm-clock`.
   * `available_sources`: The clock sources the kernel can switch to.

* `memory`: Memory-related state.
   * `numa_balancing`: Whether automatic NUMA balancing is `enabled` or `disabled`.
   * `transparent_hugepages`: The current transparent hugepages mode.
   * `zram_swap`: Statistics about the zram-backed swap device, if one is configured. All sizes are in bytes.
