#!/bin/sh

# Print the root hash signature of a multipath /usr partition as a udev property.
# systemd only finds it by itself on regular partitions.
MP="${DM_NAME%-part*}"
ROOT_HASH_PREFIX=$(echo "$ID_PART_ENTRY_UUID" | tr -d "-")

if [ "$MP" = "" ] || [ "$ROOT_HASH_PREFIX" = "" ]; then
    exit
fi

# Go through sysfs as the links of the other partitions may not exist yet.
for SYS in /sys/class/block/dm-*; do
    case "$(cat "$SYS/dm/name" 2> /dev/null)" in
        "$MP"-part*) ;;
        *) continue ;;
    esac

    # Signature partitions are 16KiB.
    if [ "$(cat "$SYS/size")" != "32" ]; then
        continue
    fi

    # The partition UUID is the first half of the root hash.
    DATA=$(head -c 16384 "/dev/${SYS##*/}" | tr -d "\0")
    case "$DATA" in
        *"\"rootHash\":\"$ROOT_HASH_PREFIX"*) ;;
        *) continue ;;
    esac

    echo "ID_DISSECT_PART_ROOTHASH_SIG=$(echo "$DATA" | sed -n 's/.*"signature":"\([^"]*\)".*/\1/p')"

    break
done
