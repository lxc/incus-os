# Power

IncusOS supports `reboot`, `poweroff` and `suspend` through the API. IncusOS also supports changing power management configuration such as CPU scaling governor and energy performance preference.

## Actions

### Rebooting IncusOS

IncusOS can be rebooted via

```
incus admin os system reboot
```

By default, IncusOS will boot into the newest installed version of the operating system. The `reboot` and `poweroff` commands support an optional `next_boot_version` parameter that can be set to "newest", "current", or "oldest" to select what version of IncusOS to boot when the system next powers on.

To reboot into the prior installed version of IncusOS automatically, run

```
incus admin os system reboot -d '{"next_boot_version":"oldest"}'
```

### Powering off IncusOS

IncusOS can be safely powered off via

```
incus admin os system poweroff
```

### Suspending IncusOS

IncusOS can be safely suspended via

```
incus admin os system suspend
```

## Configuration options

Power management configuration can be viewed and changed with:

```
incus admin os system power show
incus admin os system power edit
```

Configuration fields are defined in the [`SystemPowerConfig` struct](https://github.com/lxc/incus-os/blob/main/incus-osd/api/system_power.go). Changes are applied immediately and re-applied every boot. Removing an option doesn't reset it right away; the current value stays active until the next reboot, after which the kernel default is used.

The following configuration options can be set:

* `cpu`: Change CPU-specific power management configuration.
   * `scaling_governor`: Optional; the CPU frequency scaling governor to use, must be one of the governors supported by the kernel.
   * `energy_performance_preference`: Optional; the CPU energy performance preference to use, must be one of the preferences supported by the kernel. Only available with drivers that support it. When `scaling_governor` is `performance`, this must be unset or set to `performance` as well.
   * `frequency_boosting`: Optional; `enabled` or `disabled` to control CPU frequency boosting, such as Intel Turbo Boost or AMD Core Performance Boost. Only available on systems that support it, in which case the current setting is shown in the state.
   * `max_idle_state`: Optional; the deepest idle state the CPUs may enter, must be one of the idle states listed in `available_idle_states`. Deeper states are disabled, which lowers wake-up latency at the cost of a higher idle power draw.
   * `halt_polling`: Optional; how long, in microseconds, an idle virtual CPU is polled for before its thread is put to sleep, between `0` and `10000`. The kernel default (`200` on `x86_64`, `500` on `aarch64`) is used when unset. A higher value lowers the wake-up latency of virtual machines which wait on short I/O, at the cost of host CPU time. `0` disables polling. Only available on systems that support virtualization, in which case the current value is shown in the state.
* `pci`: Change the power management configuration of specific PCI devices. Each entry has the following fields:
   * `pci_address`: The full address of the PCI device, such as `0000:80:1b.4`. The device must be present.
   * `runtime_power_management`: `enabled` to let the kernel suspend the device when it is idle, or `disabled` to keep it powered on at all times. The current setting and runtime status of each configured device are shown in the state.
* `screen`: Change screen related power management configuration.
   * `blank_timeout`: Optional; the number of minutes without keyboard input, after which the console screen is turned off; can only be set between 0 and 60. Pressing a key turns the screen back on. Setting it to 0 disables blanking.

The supported values for the running system can be found with `incus admin os system power show`.

### Examples
Use the `powersave` governor with `balance_power` energy performance preference:

```yaml
config:
  cpu:
    scaling_governor: "powersave"
    energy_performance_preference: "balance_power"
```

Run all the CPUs at full performance:

```yaml
config:
  cpu:
    scaling_governor: "performance"
```

Keep the CPUs out of idle states deeper than `C1`:

```yaml
config:
  cpu:
    max_idle_state: "C1"
```

Keep a PCI root port powered on at all times, as can be needed when a device behind it reports errors on wake-up:

```yaml
config:
  pci:
    - pci_address: "0000:80:1b.4"
      runtime_power_management: "disabled"
```

Turn off the screen after 10 minutes without keyboard input:

```yaml
config:
  screen:
    blank_timeout: 10
```
