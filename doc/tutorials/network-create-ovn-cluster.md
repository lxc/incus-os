# Creating an OVN cluster

IncusOS can automate the process of deploying an OVN control plane. Utilizing OCI container images, IncusOS can self-host a resilient and fault-tolerant set of OVN central services.

## Requirements

* An [IncusOS cluster](./incus-cluster.md) consisting of at least three servers:

   * Each server should have a storage pool named `local` available to store the OVN OCI image and databases

   * An Incus-managed common network accessible to all cluster servers with IPv6 connectivity, ideally only available to cluster servers

   * The `internal` project to hold the OVN containers

* Neither Incus nor the IncusOS [OVN service](../reference/services/ovn.md) may already be configured to use another OVN deployment.

An IncusOS cluster deployed by Operations Center should meet all of these requirements out of the box.

## Initializing the OVN control plane

The OVN OCI image will be downloaded and three OVN containers will be created, each on a different Incus cluster server. Each container runs the northbound and southbound databases as well as `ovn-northd`. The databases are clustered across the three containers, so the control plane keeps working when one of them is unavailable.

The initialization logic then configures Incus to use the new control plane and enables the OVN service on each member of the Incus cluster.

```
incus admin os application action incus -d '{"action":"ovn-initialize","config":{"control_servers":"server01,server02,server03"}}'
```

### Configuration parameters

* `control_servers`: A comma-separated list of three Incus servers to use when initially deploying the OVN control plane. If not specified, defaults to the first three Incus cluster servers as reported via the Incus API.
* `network`: The Incus network that should be utilized by the OVN control plane. If not specified, defaults to `meshbr0`.

## Certificates

All connections to the OVN databases use TLS. IncusOS generates a dedicated certificate authority when initializing the control plane and uses it to issue:

* A server certificate for each of the OVN containers
* A single client certificate used by Incus on all cluster servers
* A single client certificate used by the IncusOS OVN service on all cluster servers

Each OVN container holds a copy of the certificate authority, including its private key, in `/etc/ovn`. Additional certificates can therefore still be issued after losing some of the containers.

Because the same client certificates are used across the cluster, the Incus and OVN service configuration of an existing server can be copied as is when adding servers to the cluster.

## Updating deployed OVN version

Because OVN is deployed using OCI images, it's easy to update or change the running version of OVN. By default, IncusOS creates the OVN containers using the `latest` tag. Refreshing and rebuilding the OVN containers will then automatically pick up the current OVN release. It is also possible to specify an explicit tag such as `26.09` to track a series of OVN releases, or `26.09.0` to pin to a specific version.

The OVN containers are rebuilt one at a time. Before each container is stopped, IncusOS waits for the databases of all three containers to be part of a healthy cluster. The schema of each database is upgraded by the first container running the new version.

OVN expects the servers to be updated before the control plane, so IncusOS should be updated on all cluster servers before moving to a newer series of OVN releases.

### Configuration parameters

* `oci_tag`: If specified, update the OVN containers to use the specific OCI image tag. Otherwise, refresh the currently used OCI image and update the OVN containers if a newer version is available.
* `force`: If `true`, don't wait for the OVN databases to be healthy before rebuilding a container. This is needed when one of the containers is unavailable.

```
incus admin os application action incus -d '{"action":"ovn-refresh-images"}'
incus admin os application action incus -d '{"action":"ovn-refresh-images","config":{"oci_tag":"26.09"}}'
```

## OVN configuration and status

After the OVN control plane is initialized, the IncusOS `ovn` service of each server is pointed at the southbound databases:

```
$ incus admin os service show ovn
WARNING: The IncusOS API and configuration is subject to change

config:
  database: ssl:[fd42:98b5:52c7:673d:1266:6aff:fefa:2cca]:6642,ssl:[fd42:98b5:52c7:673d:1266:6aff:fe4b:2007]:6642,ssl:[fd42:98b5:52c7:673d:1266:6aff:fe0a:310f]:6642
  enabled: true

[snip]


```

Incus itself is pointed at the northbound databases through its `network.ovn.*` server configuration keys.

The state of the databases can be checked from within any of the OVN containers:

```
incus exec --project internal ovn-central01 -- ovs-appctl -t /run/ovn/ovnnb_db.ctl cluster/status OVN_Northbound
incus exec --project internal ovn-central01 -- ovs-appctl -t /run/ovn/ovnsb_db.ctl cluster/status OVN_Southbound
```

A minimal amount of configuration state is stored in Incus cluster-wide project configuration using keys with the `user.ovn.*` prefix:

```
$ incus project show internal
config:
  user.ovn.network: meshbr0
```
