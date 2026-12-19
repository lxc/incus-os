#!/bin/sh

# Check that a database is part of a cluster which has a leader.
db_ready() {
    STATUS="$(ovs-appctl --timeout=10 -t "/run/ovn/$1.ctl" cluster/status "$2" 2>/dev/null)" || return 1

    echo "${STATUS}" | grep -q '^Status: cluster member$' || return 1

    ! echo "${STATUS}" | grep -q '^Leader: unknown$'
}

ATTEMPT=0
until db_ready ovnnb_db OVN_Northbound && db_ready ovnsb_db OVN_Southbound; do
    ATTEMPT=$((ATTEMPT + 1))
    if [ "${ATTEMPT}" -ge 60 ]; then
        echo "Timed out waiting for the OVN databases to join the cluster" >&2

        exit 1
    fi

    sleep 5
done
