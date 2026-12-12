#!/bin/sh
# shellcheck disable=SC1083

OSD_TRIM="{{.OSD_TRIM}}"

# Remove the trim helper when disabled.
if [ "${OSD_TRIM}" != "true" ]; then
    rm -f /etc/systemd/system/ceph-osd@.service.d/trim.conf /usr/local/sbin/ceph-osd-trim
    systemctl daemon-reload

    exit 0
fi

# Have each OSD trim its free space on its first start since boot.
mkdir -p /usr/local/sbin /etc/systemd/system/ceph-osd@.service.d

cat > /usr/local/sbin/ceph-osd-trim << 'EOF'
#!/bin/sh
set -eu

mkdir -p /run/ceph-osd-trim
[ ! -e "/run/ceph-osd-trim/${1}" ] || exit 0
touch "/run/ceph-osd-trim/${1}"

# Trimming is only safe on a consistent OSD.
OSD="/var/lib/ceph/osd/ceph-${1}"
runuser -u ceph -- timeout 900 ceph-bluestore-tool fsck --path "${OSD}"
runuser -u ceph -- timeout 300 ceph-bluestore-tool trim --path "${OSD}" --yes-i-really-really-mean-it
EOF

chmod +x /usr/local/sbin/ceph-osd-trim

cat > /etc/systemd/system/ceph-osd@.service.d/trim.conf << 'EOF'
[Service]
ExecStartPre=-/usr/local/sbin/ceph-osd-trim %i
TimeoutStartSec=30min
EOF

systemctl daemon-reload
