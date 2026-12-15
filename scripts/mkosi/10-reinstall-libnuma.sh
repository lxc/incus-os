#!/bin/sh -eu

[ "$1" = "final" ] || exit 0

# Reinstall libnuma1 (added to base) so applications keep working on an older base, remove after March 2027.
mkosi-reinstall libnuma1
