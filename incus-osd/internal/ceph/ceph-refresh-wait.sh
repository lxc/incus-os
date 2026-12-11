#!/bin/sh
# shellcheck disable=SC1083

INST_NAME="{{.INST_NAME}}"

# Report whether Ceph tolerates this container going down.
ok_to_stop() {
    case "${INST_NAME}" in
        ceph-osd-*)
            OSDS=""
            for d in /var/lib/ceph/osd/ceph-*; do
                [ -d "${d}" ] || continue
                OSDS="${OSDS} ${d##*ceph-}"
            done

            [ -n "${OSDS}" ] || return 0

            # shellcheck disable=SC2086
            timeout 60 ceph osd ok-to-stop ${OSDS}
            ;;
        *)
            timeout 60 ceph mon ok-to-stop "${INST_NAME}"
            ;;
    esac
}

ATTEMPT=0
until ok_to_stop; do
    ATTEMPT=$((ATTEMPT + 1))
    if [ "${ATTEMPT}" -ge 180 ]; then
        echo "Timed out waiting for Ceph to allow stopping ${INST_NAME}" >&2

        exit 1
    fi

    sleep 10
done
