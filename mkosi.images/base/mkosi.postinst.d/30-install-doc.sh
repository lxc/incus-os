#!/bin/sh
set -eu

# Ship the rendered documentation so it can be served by incus-osd.
mkdir -p "${BUILDROOT}/usr/share/incus-os/"
cp -r "${SRCDIR}/doc/html" "${BUILDROOT}/usr/share/incus-os/doc"
rm -rf "${BUILDROOT}/usr/share/incus-os/doc/404" "${BUILDROOT}/usr/share/incus-os/doc/_sources" "${BUILDROOT}/usr/share/incus-os/doc/.buildinfo"
