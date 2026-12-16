# Incus Linstor

The Incus Linstor (`incus-linstor`) application installs Linstor satellite support for Incus deployments needing to use [Linstor storage](../services/linstor.md).

## Version compatibility

Linstor refuses to work with satellites running a different version than its controller, even for a minor update.

The satellite shipped by IncusOS comes from the `trixie` suite of the public [Linstor package repository](https://packages.linbit.com/public/), which targets Debian 13. Running the controller on Debian 13 with packages from that same suite makes it possible to keep both at the same version.

As IncusOS updates may bring in a newer satellite, the controller needs to be updated alongside the IncusOS servers. The application can also be [pinned](shared-api.md#pinning-current-versions) to hold back the satellite version until the controller has been updated.
