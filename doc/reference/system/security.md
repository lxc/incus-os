# Security

IncusOS has a fairly robust [security setup](../security.md) that is enforced on all systems. Under normal operation, IncusOS relies on the TPM to automatically unlock the main system drive, which in turn holds the encryption keys for any [storage pools](storage.md).

As part of its first boot, IncusOS generates a strong recovery key that can be used to decrypt the main system drive in recovery scenarios, such accidental TPM reset or needing to perform offline data recovery. Additional recovery keys can be added if desired. It is imperative to protect the recovery key(s) in a manner consistent with the importance of data stored on the corresponding IncusOS system.

The recovery key(s) can be retrieved by running

```
incus admin os system security show
```

```{note}
IncusOS will report a warning about needing to retrieve encryption recovery keys until they are explicitly marked as retrieved by running `incus admin os system security retrieved`.
```

## Configuration options

Configuration fields are defined in the [`SystemSecurityConfig` struct](https://github.com/lxc/incus-os/blob/main/incus-osd/api/system_security.go).

The following configuration options can be set:

* `custom_ca_certs`: An array of PEM encoded X509 certificates to add to the system as additional certificate authorities
* `encryption_recovery_keys`: An array of one or more encryption recovery keys for the IncusOS main system drive. At least one recovery key must always be provided. Any existing recovery key(s) not present in the array will be removed, and any new key(s) will be added. A very simple complexity policy is enforced by IncusOS:
   * At least 15 characters long
   * Contain at least one special character
   * Consist of at least five unique characters
   * Some other simple complexity checks are applied, and any encryption recovery key that doesn't pass will be rejected with an error

```{note}
For changes to the certificate authorities to be effective, all applications must be restarted.
This is best achieved by doing a full system restart following changes to the setting.
```

## TPM status

The `tpm_status` field in the output of `incus admin os system security show` reports one of

* `ok`: The TPM state matches the Secure Boot configuration
* `pending reboot`: A Secure Boot update was applied since the system booted and takes effect on the next reboot
* `pcr mismatch`: The TPM state doesn't match the Secure Boot configuration for another reason
* `swtpm`: The system relies on a `swtpm`-backed TPM

## Resetting TPM bindings

If IncusOS fails to automatically unlock the main system drive, after booting using a recovery key, it is possible to forcefully reset the TPM bindings:

```
incus admin os system security tpm-rebind
```

## Secure Boot updates rejected by the firmware

Some firmware refuses any change to the Secure Boot variables made from the running system. On such systems, the update check fails with `Failed to check for Secure Boot key updates` and no application or OS update gets applied.

The certificates of every Secure Boot key update are stored in the `keys` directory of the EFI system partition. To complete the update, enroll the matching file from the firmware setup:

* `secureboot-DB-*.der` files are appended to the `db` variable
* `secureboot-DBX-*.der` files are appended to the `dbx` variable

IncusOS notices the enrolled certificate on the next update check and carries on with any remaining update.

A manual update check can [skip the Secure Boot key updates](update.md#skipping-secure-boot-key-updates) to keep installing application and OS updates in the meantime.

```{warning}
Never enroll a certificate in `dbx` before the system has been updated and rebooted into an IncusOS version signed by a newer certificate, as the firmware would then refuse to boot it.
```

## Secure Boot updates dropped by the firmware

Some firmware, typically on single-board computers, accepts a Secure Boot variable update at runtime but doesn't keep it across a reboot. IncusOS detects this on the next boot, stops retrying the update and logs a warning on every boot until the certificate has been enrolled manually.

The details needed for the enrollment are reported under `secure_boot_pending_enrollment` in the output of

```
incus admin os system security show
```

* `type`: The Secure Boot variable to update, such as `db` or `dbx`
* `file`: The certificate to enroll, stored in the `keys` directory of the EFI system partition
* `signature_guid`: The Signature GUID to enter in the firmware setup

Once the certificate has been enrolled from the firmware setup, IncusOS will complete the update on the following boot and carry on with any remaining Secure Boot update.

```{warning}
Until a `db` certificate has been enrolled, the system won't be able to install any IncusOS update signed by that certificate. IncusOS refuses such updates rather than risk a system that fails to boot, so the system stops receiving OS updates once the signing certificate changes.
```

```{note}
If the certificate is enrolled with a different Signature GUID, a recovery key will be needed to boot the system and the TPM bindings will then need to be reset as described above.
```
