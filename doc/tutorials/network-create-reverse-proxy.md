# Creating a reverse proxy

IncusOS can deploy a reverse proxy in front of Incus and the services deployed alongside it. The proxy provides a single address to reach everything from, starting with a homepage linking to each service.

No DNS name is needed to get started. Each service is initially made available on its own port of the proxy address. A domain can be configured later, at which point each service moves to its own sub-domain.

The proxy is a [Traefik](https://traefik.io/traefik) container deployed from its official OCI image. A second small container serves the homepage.

## Requirements

* An IncusOS server or [IncusOS cluster](./incus-cluster.md) with:

   * A storage pool named `local` available to store the OCI images and configuration

   * An Incus-managed network used to reach internal services

   * An Incus-managed network attached to the network that clients connect from, for example one created by [directly attaching instances to the host network](./network-direct-attach.md)

   * The `internal` project to hold the containers

## Initializing the reverse proxy

The OCI images will be downloaded and the proxy container will be created with one network interface on the external network and one on the internal network.

```
incus admin os application action incus -d '{"action":"reverse-proxy-initialize","config":{"external_network":"enp5s0"}}'
```

Once done, the address of the homepage is reported in the state of the Incus application:

```
$ incus admin os application show incus
[...]
state:
  services:
    reverse_proxy:
      deployed: true
      url: https://192.0.2.10
      version: v3.8.3
```

The proxy needs a stable address. Unless static addresses are provided, the container configures itself through DHCP and SLAAC, in which case a DHCP reservation should be used. Refreshing the proxy applies any address change to its configuration.

### Configuration parameters

* `external_network`: The Incus network that clients will reach the proxy on.
* `network`: The Incus network used to reach internal services. If not specified, defaults to `meshbr0`.
* `server`: The Incus server to create the proxy on. If not specified, defaults to the server running the action.
* `external_ipv4_address`: A static IPv4 address in CIDR notation to use on the external network.
* `external_ipv4_gateway`: The IPv4 gateway to use with the static address.
* `external_ipv6_address`: A static IPv6 address in CIDR notation to use on the external network.
* `external_ipv6_gateway`: The IPv6 gateway to use with the static address.

## How services are exposed

| Service  | Without a domain             | With a domain                             |
| -------- | ---------------------------- | ----------------------------------------- |
| Homepage | Ports 80 and 443             | `example.net`, HTTP redirected to HTTPS   |
| Incus    | Port 8443                    | `incus.example.net` and port 8443         |
| SSO      | Port 9000                    | `sso.example.net`                         |

SSO is the optional [single sign-on service](./incus-single-sign-on.md).

Ports from 9000 are reserved for services which don't keep a port of their own once a domain is configured.

### Incus

Connections to Incus are passed through without being decrypted. As a result:

* The certificate presented to clients is the one configured in Incus, whether self-signed, issued through ACME or manually provided.
* Client certificate authentication keeps working through the proxy.
* In a cluster, connections are spread across all servers which are reachable.

The address of the client is passed to Incus using the PROXY protocol. The addresses of the proxy container are added to the Incus `core.https_trusted_proxy` server configuration key for this to be accepted.

With a domain configured, ACME `HTTP-01` challenges for `incus.example.net` are forwarded to Incus. This allows Incus to obtain its own certificate through ACME:

```
incus config set acme.domain=incus.example.net acme.email=admin@example.net acme.agree_tos=true
```

### Certificates

The homepage, along with any service which can't handle HTTPS by itself, uses the certificate of the proxy. That certificate can come from one of three sources:

* `internal`: The certificate is issued by a certificate authority specific to the deployment. It covers the addresses of the proxy, the domain and its sub-domains. The certificate of the authority can be downloaded from the homepage and added to a browser or system to trust the deployment.
* `acme`: The certificates are obtained from Let's Encrypt using the `TLS-ALPN-01` challenge. This requires a domain and for port 443 of the proxy to be reachable from the internet.
* `manual`: The provided certificate and key are used.

## Configuring a domain and certificate

The `reverse-proxy-configure` action sets both the domain and the certificate source. Options which aren't provided go back to their default, so running it without any configuration returns to one port per service and the `internal` certificate.

The domain and each sub-domain in use need a DNS record pointing at the address of the proxy on the external network.

```
incus admin os application action incus -d '{"action":"reverse-proxy-configure","config":{"domain":"example.net"}}'
incus admin os application action incus -d '{"action":"reverse-proxy-configure","config":{"domain":"example.net","certificate":"acme","acme_email":"admin@example.net"}}'
```

### Configuration parameters

* `domain`: The DNS name to serve the homepage on, with each service on its own sub-domain. If not specified, each service gets its own port.
* `certificate`: One of `internal`, `acme` or `manual`. If not specified, defaults to `internal`.
* `acme_email`: The email address to register with the ACME service, required with `acme`.
* `tls_certificate`: The PEM-encoded certificate, required with `manual`.
* `tls_key`: The PEM-encoded private key, required with `manual`.

## Updating the reverse proxy

Because the proxy is deployed using OCI images, it's easy to update. By default, IncusOS creates the proxy container using the `v3` tag which tracks the current Traefik 3 release. It is also possible to specify an explicit tag such as `v3.8.3` to pin to a specific version.

Refreshing the images also regenerates the proxy configuration, picking up any server added to or removed from the Incus cluster. The proxy is unavailable for a few seconds while its container gets rebuilt.

### Configuration parameters

* `oci_tag`: If specified, update the proxy container to use the specific OCI image tag. Otherwise, refresh the currently used OCI image and update the proxy container if a newer version is available.

```
incus admin os application action incus -d '{"action":"reverse-proxy-refresh-images"}'
incus admin os application action incus -d '{"action":"reverse-proxy-refresh-images","config":{"oci_tag":"v3.8.3"}}'
```

## Reverse proxy configuration and status

The proxy runs as the `reverse-proxy` container in the `internal` project, with the homepage served by the `reverse-proxy-homepage` container. Their configuration is generated by IncusOS and stored on the `reverse-proxy-data` and `reverse-proxy-homepage-data` storage volumes.

A minimal amount of configuration state is stored in Incus cluster-wide project configuration using keys with the `user.reverse-proxy.*` prefix. The certificate authority of the deployment is stored in the `user.pki.*` keys:

```
$ incus project show internal
config:
  user.pki.ca_cert: |
    -----BEGIN CERTIFICATE-----
    [...]
  user.reverse-proxy.certificate: internal
  user.reverse-proxy.domain: example.net
  user.reverse-proxy.network: meshbr0
```
