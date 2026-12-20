# Update

IncusOS will check the configured [provider](providers.md) for stable updates at each boot and then by default every six hours thereafter, unless `check_frequency` is set to `never`. The check at boot can be turned off on its own with `skip_startup_check`. When an update is available, IncusOS will download it, update/restart any applications, and stage the OS update for next boot. Occasionally a Secure Boot key update may also be published, which will be automatically applied before any other available updates.

Updates to the `stable` channel are normally published once a week to pick up the latest stable bug fix release of the Linux kernel as well as any relevant security issues, while the `testing` channel may see more frequent updates as new features are developed. It is generally recommended to remain on the `stable` channel.
In addition, a `daily` channel is also available which features completely automated and untested daily builds, those should only be used by developers.

When an OS update is installed, IncusOS will display a message on the console that a reboot is required to finish applying the update. It will also report this via the REST API update state when queried.

Application updates are applied immediately while OS updates only take effect on reboot. Systems are expected to be updated and rebooted regularly, as applications may stop working if the running OS is more than three months older than the applications.

## Update state

The update state reports the result of the last update check:

* `in_progress`: `true` while IncusOS is checking for, downloading or applying updates.

* `os_status`: The update status of the OS.

* `application_status`: The update status of each installed application.

* `needs_reboot`: `true` when a reboot is required to finish applying an update.

The update status is one of:

* `up_to_date`: The latest available version is in use.

* `update_pending`: A newer version is available but isn't installed yet. This is reported while an update is being downloaded, and remains when the update can't be applied, for example because the application version is pinned.

* `needs_reboot`: A newer version is installed and takes effect on reboot.

Both `os_status` and `application_status` are empty until the first update check following a boot.

## Configuration options

Configuration fields are defined in the [`SystemUpdateConfig` struct](https://github.com/lxc/incus-os/blob/main/incus-osd/api/system_update.go).

The following configuration options can be set:

* `auto_reboot`: If `true`, IncusOS will automatically restart itself after applying an update. Note that this will cause some period of service interruption for any applications running on that server while it reboots. (IncusOS will always automatically reboot if it applies an update on system boot.)

* `channel`: `stable`, `testing`, `daily`, ...

* `check_frequency`: A string that is parsable as a duration by Go's `time.ParseDuration()` or the special value `never`. Controls the frequency that IncusOS will use when checking for updates. Setting to `never` disables any automatic updates; this is typically discouraged as the system will be dependent on manual update checks to receive any security updates.

* `maintenance_windows`: An optional list of maintenance windows.

* `skip_startup_check`: If `true`, IncusOS won't check for updates at boot, with the first check instead happening once the `check_frequency` interval has elapsed. This is useful when the network isn't usable until the instances have started, for example when they provide DNS or routing. (IncusOS will always check for updates at boot when no primary application is installed.)

## Maintenance windows

IncusOS supports defining maintenance windows that limit when the system will check for and apply updates. This can be useful to prevent updates from being installed during normal business hours or other inconvenient times. Each maintenance window consists of a start time and an end time (assumed to be in the system's configured timezone) and an optional start day of week and end day of week.

### Examples

Allow updates daily each night between 10pm - 6am:

```yaml
config:
  maintenance_windows:
  - start_hour: 22
    start_minute: 0
    end_hour: 6
    end_minute: 0
```

Allow updates only on the weekend:

```yaml
config:
  maintenance_windows:
  - start_day_of_week: "Saturday"
    start_hour: 0
    start_minute: 0
    end_day_of_week: "Sunday"
    end_hour: 23
    end_minute: 59
```

## Manually checking for an update

You can instruct IncusOS to check for an update at any time by running

```
incus admin os system update check
```

### Skipping Secure Boot key updates

A Secure Boot key update which the firmware refuses stops the rest of the update check. Until the certificate has been [enrolled manually](security.md#secure-boot-updates-rejected-by-the-firmware), the Secure Boot part of a manual check can be skipped with

```
incus admin os system update check -d '{"skip_secure_boot": true}'
```

Automatic update checks always include Secure Boot key updates.
