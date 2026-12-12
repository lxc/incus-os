#!/bin/sh
# shellcheck disable=SC1083

# Prevent rebalancing while the containers get rebuilt.
if ! ceph osd dump | grep -q '^flags .*noout'; then
    ceph osd set noout
    ceph config-key set incusos/refresh/noout 1
fi

# The remaining steps only apply to major version changes.
ceph config-key rm incusos/refresh/major

TARGET_MAJOR="{{.TARGET_MAJOR}}"
CURRENT_MAJOR="$(ceph --version | cut -d' ' -f3 | cut -d. -f1)"
if [ -z "${TARGET_MAJOR}" ] || [ "${TARGET_MAJOR}" = "${CURRENT_MAJOR}" ]; then
    exit 0
fi

ceph config-key set incusos/refresh/major 1

# Have each file system run a single active MDS without standby-replay.
for fs in $(ceph fs ls -f json | python3 -c 'import json, sys; print("\n".join(f["name"] for f in json.load(sys.stdin)))'); do
    info="$(ceph fs get "${fs}")"

    if ! echo "${info}" | grep -q '^max_mds[[:space:]]*1$'; then
        echo "File system ${fs} must be reduced to max_mds 1 before a major version change" >&2

        exit 1
    fi

    if echo "${info}" | grep -q '^flags.*allow_standby_replay'; then
        ceph fs set "${fs}" allow_standby_replay false
        ceph config-key set "incusos/refresh/standby-replay/${fs}" 1
    fi
done
