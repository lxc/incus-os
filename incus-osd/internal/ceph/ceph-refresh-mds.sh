#!/bin/sh
# shellcheck disable=SC1083

# Only needed for major version changes.
ceph config-key exists incusos/refresh/major || exit 0

# Stop standby MDS daemons so an old version can't take over from a new one.
if ! ceph fs dump -f json | python3 -c 'import json, sys; sys.exit(0 if sys.argv[1] in [i["name"] for f in json.load(sys.stdin)["filesystems"] for i in f["mdsmap"]["info"].values() if i["state"] == "up:active"] else 1)' "{{.INST_NAME}}"; then
    systemctl stop "ceph-mds@{{.INST_NAME}}.service"
fi
