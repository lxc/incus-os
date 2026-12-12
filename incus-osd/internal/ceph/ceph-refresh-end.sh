#!/bin/sh
# shellcheck disable=SC1083

REFRESH_FAILED="{{.REFRESH_FAILED}}"

# Allow rebalancing again if it was prevented by the refresh.
if ceph config-key exists incusos/refresh/noout; then
    ceph osd unset noout
    ceph config-key rm incusos/refresh/noout
fi

# Leave the rest in place after a failed refresh.
if [ "${REFRESH_FAILED}" = "true" ]; then
    exit 0
fi

ceph config-key rm incusos/refresh/major

# Restore standby-replay on the file systems which had it.
for key in $(ceph config-key ls | python3 -c 'import json, sys; print("\n".join(k for k in json.load(sys.stdin) if k.startswith("incusos/refresh/standby-replay/")))'); do
    ceph fs set "${key##*/}" allow_standby_replay true
    ceph config-key rm "${key}"
done

# Complete a major version change once all daemons run the same version.
RELEASE="$(ceph --version | cut -d' ' -f5)"

ATTEMPT=0
until [ "$(ceph versions -f json | python3 -c 'import json, sys; print(len(json.load(sys.stdin)["overall"]))')" = "1" ]; do
    ATTEMPT=$((ATTEMPT + 1))
    if [ "${ATTEMPT}" -ge 30 ]; then
        echo "Timed out waiting for all Ceph daemons to run the same version" >&2

        exit 1
    fi

    sleep 10
done

if ! ceph osd dump | grep -q "^require_osd_release ${RELEASE}\$"; then
    ceph osd require-osd-release "${RELEASE}"
fi
