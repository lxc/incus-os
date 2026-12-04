#!/bin/sh

# shellcheck disable=SC2028

# If a physical TPM is present, verify that the PE binaries involved in boot (systemd-boot, UKI) match the TPM event log and are properly signed by a trusted certificate.
if [ -e /sys/class/tpm/tpm0/tpm_version_major ]; then
    peBinaryStatus=$(/usr/bin/initrd-utils validate-pe-binaries 2>&1)
    if [ "$peBinaryStatus" != "" ]; then
        for TTY in $TTYS; do
            echo "\033[31m$NAME failed to verify PE binaries: $peBinaryStatus\033[0m" > "$TTY" || true
        done

        secure_boot_state=0
        if [ -e /sys/firmware/efi/efivars/SecureBoot-8be4df61-93ca-11d2-aa0d-00e098032b8c ]; then
            raw_secure_boot_state=$(tail -c 1 /sys/firmware/efi/efivars/SecureBoot-8be4df61-93ca-11d2-aa0d-00e098032b8c)
            secure_boot_state=$(printf "%d" "'$raw_secure_boot_state")
        fi

        # The firmware already validated the PE binaries when SecureBoot is enabled, so only warn.
        if [ "$secure_boot_state" = 1 ]; then
            sleep 60
            exit 0
        fi

        sleep 3600
        exit 1
    fi
fi
