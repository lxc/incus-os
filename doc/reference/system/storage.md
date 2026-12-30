# Storage

IncusOS allows for the configuration of complex ZFS storage pools. Each pool is automatically encrypted with a randomly generated key to protect data stored in the pool. The encryption keys can be retrieved from the system's security state.

When creating a storage pool, IncusOS can use local devices, or remote devices made available via a [service](../services.md), such as iSCSI.

To maintain data integrity, IncusOS automatically performs a weekly scrub of all storage pools in the system. The scrub schedule defaults to Sunday at 04:00, but can be configured by the user. It is also possible to manually trigger a scrub of any given pool.

To keep SSD write performance and endurance from degrading, IncusOS also performs a weekly trim (discard of unused blocks) of all storage pools. The trim schedule defaults to Saturday at 04:00, but can be configured by the user. It is also possible to manually trigger a trim of any given pool. Pools whose devices don't support trim, such as spinning disks, report an `UNSUPPORTED` trim state and are skipped.

It is also possible to add, remove, and replace devices from an existing storage pool. This is accomplished by getting the current pool configuration, making the necessary changes in the relevant struct, then submitting the results back to IncusOS.

Devices that have failed, whether they have been physically removed or are still attached but faulted, are reported in the `devices_degraded`, `cache_degraded`, `log_degraded` and `special_degraded` fields rather than in the regular device lists. To replace such a device, add a new device to the corresponding list and IncusOS will use it to replace the degraded device instead of expanding the pool.

## Configuration options

Configuration fields are defined in the [`SystemStorageConfig` struct](https://github.com/lxc/incus-os/blob/main/incus-osd/api/system_storage.go).

The following system-wide configuration options can be set:

* `device_rules`: An array of zero or more [device rules](#tuning-drive-request-queues) overriding the request queue settings of matching drives.
* `pools`: An array of zero or more user-defined storage pool definitions.
* `scrub_schedule`: A cron expression with five fields defining when to perform an automatic scrub of all the storage pools. Defaults to `0 4 * * 0`.
* `trim_schedule`: A cron expression with five fields defining when to perform an automatic trim of all the storage pools. Defaults to `0 4 * * 6`.

User-defined storage pools are defined in the [`SystemStoragePool` struct](https://github.com/lxc/incus-os/blob/main/incus-osd/api/system_storage.go), which has the following options:

* `name`: The name of the storage pool.
* `type`: The type of the storage pool, which must be one of `zfs-raid0`, `zfs-raid1`, `zfs-raid10`, `zfs-raidz1`, `zfs-raidz2`, or `zfs-raidz3`.
* `allow_mixed_dev_sizes`: If true, allow creation of a storage pool with devices of different sizes. Note that in most cases this will result in a storage pool whose total available capacity will be constrained by the smallest device size.
* `alignment`: Optional, if specified sets the default sector alignment size for the pool; must be a power of two.
* `devices`, `cache`, `log,` and `special`: Used to assign various storage devices to the pool in different roles.

```{warning}
When specifying devices for a pool, order is important. IncusOS will always return a sorted list which it will use when comparing the list of devices it receives via the API to determine what device(s) to add, remove, or replace in the pool. Put another way, `"devices": ["/dev/sda", "/dev/sdb"]` != `"devices": ["/dev/sdb", "/dev/sda"]`.

Always start from the current pool configuration, keep the existing devices at their current position and add new devices at the end of the list. IncusOS rejects an update which lists an existing device at a different position.
```

```{warning}
When creating a storage pool with a custom sector alignment value, be aware of the potential for significant performance degradation due to write amplification if the alignment value is smaller than that of the underlying physical device(s). For example, setting an alignment of 512 bytes for a storage pool on a drive with 4KiB sectors will result in write amplification of approximately 8x compared to using an alignment of 4096 bytes.

IncusOS defaults to an alignment value of 4096 bytes, which works well for drives with either 512 byte or 4KiB sector sizes.
```

The following read-only fields are also reported for each storage pool:

* `managed`: Whether the encryption key of the storage pool is managed by IncusOS.
* `state`: The state of the storage pool as reported by ZFS, such as `ONLINE` or `DEGRADED`.
* `encryption_key_status`: The status of the encryption key as reported by ZFS, or `NONE` for an unencrypted storage pool.
* `devices_degraded`, `cache_degraded`, `log_degraded` and `special_degraded`: The devices of the storage pool that have failed.
* `raw_pool_size_in_bytes`, `usable_pool_size_in_bytes` and `pool_allocated_space_in_bytes`: The raw size, usable size and allocated space of the storage pool.
* `last_scrub`: The status of the last scrub, with its `state` (`UNKNOWN`, `IN_PROGRESS` or `FINISHED`), `start_time`, `end_time`, `progress` and number of `errors`.
* `last_trim`: The status of the last trim, with its `state` (`UNKNOWN`, `IN_PROGRESS`, `SUSPENDED`, `CANCELED`, `FINISHED` or `UNSUPPORTED`), `last_action_time`, `progress` and number of `errors`.
* `volumes`: The [volumes](#managing-volumes) of the storage pool, each with its `name`, `use`, `usage_in_bytes` and `quota_in_bytes`.

### Examples

Create a storage pool `mypool` as ZFS raidz1 with four devices, one cache device, and one log device, setting the automatic scrub to run every Saturday at 00:00 and the automatic trim every Friday at 00:00:

```yaml
config:
  pools:
  - name: "mypool"
    type: "zfs-raidz1"

    devices:
    - "/dev/sdb"
    - "/dev/sdc"
    - "/dev/sdd"
    - "/dev/sde"

    cache:
    - "/dev/sdf"

    log:
    - "/dev/sdg"
  scrub_schedule: "0 0 * * 6"
  trim_schedule: "0 0 * * 5"
```

Replace device `/dev/sdb` in the above example with `/dev/sdh`, while `/dev/sdb` is still a healthy member of the pool:

```yaml
config:
  pools:
  - name: "mypool"
    type: "zfs-raidz1"

    devices:
    - "/dev/sdh"
    - "/dev/sdc"
    - "/dev/sdd"
    - "/dev/sde"

    cache:
    - "/dev/sdf"

    log:
    - "/dev/sdg"
  scrub_schedule: "0 0 * * 6"
```

Replace device `/dev/sdb` in the original example with `/dev/sdh` after `/dev/sdb` has failed. The failed device is then reported in `devices_degraded` rather than in `devices`, so the new device gets added at the end of the list:

```yaml
config:
  pools:
  - name: "mypool"
    type: "zfs-raidz1"

    devices:
    - "/dev/sdc"
    - "/dev/sdd"
    - "/dev/sde"
    - "/dev/sdh"

    cache:
    - "/dev/sdf"

    log:
    - "/dev/sdg"
  scrub_schedule: "0 0 * * 6"
```

Create a storage pool `mypool` as ZFS raidz1 with three spinning devices, and a special vdev backed by three NVME devices also in a raidz1 configuration:

```yaml
config:
  pools:
  - name: "mypool"
    type: "zfs-raidz1"

    devices:
    - "/dev/sdb"
    - "/dev/sdc"
    - "/dev/sdd"

    special:
      type: "zfs-raidz1"
      special_small_blocks_size_in_kb: 128
      devices:
      - "/dev/nvme0n1"
      - "/dev/nvme1n1"
      - "/dev/nvme2n1"
  scrub_schedule: "0 4 * * 0"
```

Get the pool encryption keys for safe storage (base64 encoded):

```
$ incus admin os system security show
[snip]
state:
  pool_recovery_keys:
    local: vIAKUWSxK5GrNrkn60kjEXh2M4WZdtX+hcyhx0W8q7U=
    mypool: zh9gkAgGsKenO48y7dwNg6aBFaD6OoedgSlSsivEq0Q=
```

## Converting a single device pool to a mirrored pool

It is possible to convert a singe device storage pool to a mirrored pool with two storage devices. The new device to be used for mirroring the data must be at least as large as the original device.

Given an existing storage pool:

```yaml
config:
  pools:
  - name: "mypool"
    type: "zfs-raid0"

    devices:
    - "/dev/sdb"
  scrub_schedule: "0 4 * * 0"
```

IncusOS can convert this to a mirrored storage pool using new device `/dev/sdc` with the following configuration. Note the change of pool type from `zfs-raid0` to `zfs-raid1`.

```yaml
config:
  pools:
  - name: "mypool"
    type: "zfs-raid1"

    devices:
    - "/dev/sdb"
    - "/dev/sdc"
  scrub_schedule: "0 4 * * 0"
```

IncusOS does not support other forms of in-place storage pool conversions.

## Deleting a storage pool

```{warning}
Deleting a storage pool will result in the unrecoverable loss of all data in that pool.
```

Delete the storage pool `mypool` by running

```
incus admin os system storage delete-pool -d '{"name":"mypool"}'
```

A storage pool which was removed in any other way, for example by wiping or
detaching its drives, leaves its encryption key behind. Run the same command
once the pool is gone to remove that key, which is required before its name
can be used for a new pool.

## Scrubbing a storage pool

Start a scrub for the storage pool `mypool` by running

```
incus admin os system storage scrub-pool -d '{"name":"mypool"}'
```

## Trimming a storage pool

Start a trim for the storage pool `mypool` by running

```
incus admin os system storage trim-pool -d '{"name":"mypool"}'
```

## Wiping a drive

```{warning}
Wiping a drive will result in the unrecoverable loss of all data on that drive.
```

Wipe drive `scsi-0QEMU_QEMU_HARDDISK_incus_disk`, which must be specified by its ID, by running

```
./incus admin os system storage wipe-drive -d '{"id":"/dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_incus_disk"}'
```

By default, wiping a drive will attempt to use `blkdiscard` to quickly wipe a drive. However, for drives that do not support this operation, or to explicitly zero the entire device, you can include the `"secure_wipe":true` parameter when issuing the wipe command. Be aware that for large, spinning disks this may take a significant amount of time to complete.

## Detecting new SCSI devices

Newly mapped SCSI devices are not always detected automatically. Ask every SCSI host to scan for new devices and refresh the existing ones by running

```
incus admin os system storage rescan-scsi
```

## Cleaning up the root partition

The size and available space of the root partition are reported in the `root_partition` field of the storage state. Should it be running low on space, IncusOS can clear old log entries and cached files by running

```
incus admin os system storage cleanup-root
```

## Importing an existing pool

When importing an existing encrypted storage pool, IncusOS needs to be informed of its encryption key before the data can be made available. Because there is no way to prompt for an encryption passphrase, only ZFS pools using a raw encryption key can be imported. Specify the raw base64 encoded encryption key when importing storage pool `mypool` by running

```
incus admin os system storage import-storage-pool -d '{"name":"mypool","type":"zfs","encryption_key":"THp6YZ33zwAEXiCWU71/l7tY8uWouKB5TSr/uKXCj2A="}'
```

If the storage pool was previously used on another system or was not cleanly exported, you can add `"force":true` to force the import:

```
incus admin os system storage import-storage-pool -d '{"name":"mypool","type":"zfs","encryption_key":"THp6YZ33zwAEXiCWU71/l7tY8uWouKB5TSr/uKXCj2A=","force":true}'
```

```{warning}
IncusOS can import an unencrypted ZFS storage pool, but this is **strongly** discouraged. Use of unencrypted storage risks accidental leakage of sensitive data from an encrypted pool to an unencrypted one.

An unencrypted storage pool should only be imported to facilitate migration of data into an encrypted storage pool.

IncusOS will not manage an unencrypted storage pool, and the unencrypted storage pool must be manually imported after each boot via the storage API.

To import an unencrypted ZFS storage pool, simply omit the `encryption_key` parameter from the API call.
```

## Managing volumes

It's possible to create and delete volumes within a storage pool.

Each volume has its own:

* Name
* Quota (in bytes, a zero value means unrestricted)
* Use (`incus` or `linstor`)

The list of volumes are visible directly in the storage configuration data.

Creating and deleting volumes can be done through the command line with:

```
incus admin os system storage create-volume -d '{"pool":"local","name":"my-volume","use":"linstor"}'
incus admin os system storage delete-volume -d '{"pool":"local","name":"my-volume"}'
```

```{note}
IncusOS automatically creates a new `incus` volume when setting up the `local` storage pool.
```

## Tuning drive request queues

Each drive listed in the storage state reports its `transport` (such as `nvme`, `nvme-tcp`, `fc`, `iscsi`, `sas` or `sata`) along with its request queue settings under `queue`:

* `scheduler`: The I/O scheduler in use.
* `write_cache`: Either `write back` when the kernel sends cache flushes to the drive, or `write through` when it doesn't.
* `fua`: Whether the drive supports writes with forced unit access.
* `rotational`: Whether the drive reports itself as a spinning disk.
* `rq_affinity`, `nr_requests`, `max_sectors_kb` and `queue_depth`: The matching kernel queue settings.

IncusOS picks these settings on its own. Solid state drives and drives reached over Fibre Channel or iSCSI don't use an I/O scheduler, and cache flushes aren't sent to drives which report having no volatile write cache.

Those can be overridden through `device_rules`. Each rule has a `match` section and the settings to apply to the drives it matches. Rules are applied in order, both to the current drives and to those showing up later, with unset settings left alone.

A drive has to match all the fields set in `match`:

* `transport`: The transport of the drive, as shown in the storage state.
* `vendor` and `model`: Shell patterns matched against the vendor and model of the drive.
* `wwn_prefix`: The start of the WWN of the drive.

The following settings can be overridden:

* `scheduler`: One of `none`, `mq-deadline`, `kyber` or `bfq`.
* `write_cache`: Either `write back` or `write through`. A rule matching the paths of a multipath device also applies this to the multipath device itself.
* `nr_requests`, `max_sectors_kb` and `queue_depth`: The matching kernel queue settings.

```{warning}
Only set `write_cache` to `write through` for storage which is guaranteed to keep acknowledged writes on power loss, such as an array with a battery or flash protected cache. On anything else, this leads to data loss.
```

For example, stop sending cache flushes to all the Fibre Channel volumes of a given array model and raise their queue depth:

```yaml
config:
  device_rules:
    - match:
        transport: fc
        vendor: DellEMC
        model: PowerStore
      write_cache: write through
      queue_depth: 64
```

Removing a rule doesn't reset the settings it applied, those remain until the drive is detached or the system is restarted.

## Raw drive encryption

IncusOS supports encrypting disks that aren't part of one of its pools.
This may be useful when providing a container or virtual-machine with full block devices.

IncusOS will generate a random key, use it to encrypt the drive using LUKS and then automatically unlocking the drive on boot.
Existing encrypted drives can also be added to the system by providing IncusOS with their encryption key.

Wipe and encrypt drive `scsi-0QEMU_QEMU_HARDDISK_incus_disk` by running:

```
./incus admin os system storage encrypt-drive -d '{"id":"/dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_incus_disk"}'
```

Import and decrypt an existing drive by running:

```
./incus admin os system storage import-encrypted-drive -d '{"id":"/dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_incus_disk", "key": "BASE64-OF-KEYFILE"}'
```

Encrypted drives that are managed by IncusOS get two additional properties in `incus admin os system storage show`:

* Encrypted (indicates whether the drive is encrypted)
* Encrypted ID (provides the path to the decrypted block device)
