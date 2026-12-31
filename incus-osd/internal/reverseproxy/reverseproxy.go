package reverseproxy

import (
	"bytes"
	"context"
	"crypto/tls"
	"embed"
	"errors"
	htmltemplate "html/template"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"text/template"
	"time"

	incus "github.com/lxc/incus/v7/client"
	incusapi "github.com/lxc/incus/v7/shared/api"

	"github.com/lxc/incus-os/incus-osd/api"
	"github.com/lxc/incus-os/incus-osd/internal/pki"
)

//go:embed *.tmpl
var embeddedTemplates embed.FS

var dockerHost = "ghcr.io"

var proxyDockerImage = "traefik/traefik:v3"

var homepageDockerImage = "static-web-server/static-web-server:2"

var proxyContainerName = "reverse-proxy"

var homepageContainerName = "reverse-proxy-homepage"

var projectName = "internal"

var incusPort = "8443"

var domainRegexp = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]*[a-z0-9])?\.)+[a-z]{2,}$`)

// deployment handles the reverse proxy containers.
type deployment struct {
	// Client for server-wide requests.
	server incus.InstanceServer

	// Client for the project holding the containers.
	client incus.InstanceServer
}

// service is something made available through the proxy.
type service struct {
	// Identifier, used for the sub-domain, container and backend certificate.
	ID string

	// Name and description shown on the homepage.
	Name        string
	Description string

	// Port used on the proxy until a domain is configured.
	Port string

	// Port the container listens on for HTTPS.
	BackendPort string

	// Values computed for the current deployment.
	URL     string
	Backend string
}

// proxiedServices lists the services which have their HTTPS terminated by the proxy.
var proxiedServices = []service{
	{ID: "sso", Name: "Single sign-on", Description: "Manage users and how they authenticate.", Port: "9000", BackendPort: "8443"},
}

// Info describes how the proxy currently exposes services.
type Info struct {
	// Domain is empty when each service gets its own port.
	Domain string

	// Certificate is the source of the proxy certificate.
	Certificate string

	// Network is the internal network of the proxy.
	Network string

	// External and Internal hold the addresses of the proxy on each of its networks.
	External []string
	Internal []string

	// Incus holds the public host and port of each way to reach Incus.
	Incus []string

	// Authority is the PEM-encoded certificate authority of the deployment.
	Authority string

	services map[string]string
}

// Host returns the public host and port of a service.
func (i *Info) Host(id string) string {
	return i.services[id]
}

// settings holds the values used to render the proxy configuration and homepage.
type settings struct {
	Domain      string
	Certificate string
	Backends    []string
	Homepage    string
	Services    []service
	Proxied     []service
}

// InitializeProxy creates a reverse proxy container with one leg on an internal network
// and one on an external network, along with a container serving a homepage listing the
// available services. Until a domain gets configured, each service gets its own port.
//
// Configuration fields:
//
//	external_network      -- The Incus network that clients will reach the proxy on.
//	network               -- The Incus network used to reach internal services. If not specified, defaults to "meshbr0".
//	server                -- The Incus server to create the proxy on. If not specified, defaults to the local server.
//	external_ipv4_address -- Optional, a static IPv4 address in CIDR notation for the external network.
//	external_ipv4_gateway -- Optional, the IPv4 gateway to use with the static address.
//	external_ipv6_address -- Optional, a static IPv6 address in CIDR notation for the external network.
//	external_ipv6_gateway -- Optional, the IPv6 gateway to use with the static address.
func InitializeProxy(ctx context.Context, config map[string]string) error {
	d, err := newDeployment(ctx)
	if err != nil {
		return err
	}

	//
	// Start by checking the provided configuration.
	//

	if config == nil {
		config = make(map[string]string)
	}

	// If no internal network was provided, supply a default.
	if config["network"] == "" {
		config["network"] = "meshbr0"
	}

	// Ensure the specified networks exist.
	if config["external_network"] == "" {
		return errors.New("an external network must be provided")
	}

	for _, name := range []string{config["network"], config["external_network"]} {
		_, _, err = d.server.GetNetwork(name)
		if err != nil {
			return errors.New("the Incus network '" + name + "' doesn't exist")
		}
	}

	// Ensure the 'internal' project exists.
	project, projectEtag, err := d.server.GetProject(projectName)
	if err != nil {
		return errors.New("the Incus project '" + projectName + "' doesn't exist")
	}

	server, _, err := d.server.GetServer()
	if err != nil {
		return err
	}

	// Ensure the specified server exists.
	target := ""

	if d.server.IsClustered() {
		target = config["server"]
		if target == "" {
			target = server.Environment.ServerName
		}

		_, _, err = d.server.GetClusterMember(target)
		if err != nil {
			return errors.New("specified Incus server '" + target + "' isn't a member of the cluster")
		}
	} else if config["server"] != "" && config["server"] != server.Environment.ServerName {
		return errors.New("specified Incus server '" + config["server"] + "' doesn't exist")
	}

	// Check if any of the containers currently exist.
	for _, name := range []string{proxyContainerName, homepageContainerName} {
		_, _, err = d.client.GetInstance(name)
		if err == nil {
			return errors.New("a container '" + name + "' currently exists, refusing to initialize a new proxy")
		}
	}

	//
	// Save the proxy configuration.
	//

	project.Config["user.reverse-proxy.network"] = config["network"]
	project.Config["user.reverse-proxy.certificate"] = "internal"

	delete(project.Config, "user.reverse-proxy.domain")

	err = d.server.UpdateProject(projectName, project.ProjectPut, projectEtag)
	if err != nil {
		return err
	}

	//
	// Deploy the containers.
	//

	client := d.client.UseTarget(target)

	// The homepage only needs to be reachable by the proxy.
	err = d.create(client, homepageContainerName, homepageDockerImage, "/public/", nil, map[string]string{
		"user.reverse-proxy.image":     homepageDockerImage,
		"environment.SERVER_PORT":      "80",
		"environment.SERVER_ROOT":      "/public",
		"environment.SERVER_LOG_LEVEL": "warn",
	}, map[string]map[string]string{
		"eth0": {
			"type":    "nic",
			"network": config["network"],
		},
	})
	if err != nil {
		return err
	}

	external := map[string]string{
		"type":    "nic",
		"network": config["external_network"],
	}

	// Apply any static addressing on the external network.
	for _, key := range []string{"ipv4.address", "ipv4.gateway", "ipv6.address", "ipv6.gateway"} {
		value := config["external_"+strings.ReplaceAll(key, ".", "_")]
		if value != "" {
			external[key] = value
		}
	}

	// The proxy only watches the configuration directory if it exists on startup.
	files := map[string][]byte{"/dynamic/services.yaml": []byte("# Generated by IncusOS, any change will be overwritten.\n")}

	instanceConfig := d.environment(settings{}, "")
	instanceConfig["user.reverse-proxy.image"] = proxyDockerImage

	err = d.create(client, proxyContainerName, proxyDockerImage, "/etc/traefik/", files, instanceConfig, map[string]map[string]string{
		"eth0": external,
		"eth1": {
			"type":    "nic",
			"network": config["network"],
		},
	})
	if err != nil {
		return err
	}

	return d.apply(false)
}

// ConfigureProxy changes how the services are exposed and which certificate the proxy uses.
//
// Configuration fields:
//
//	domain          -- Optional, the DNS name to serve the homepage on, with each service on its own sub-domain.
//	                   Without it, the proxy is reached by address and each service gets its own port.
//	certificate     -- The source of the certificate used by the proxy, one of "internal", "acme" or "manual".
//	                   If not specified, defaults to "internal".
//	acme_email      -- The email address to register with the ACME service.
//	tls_certificate -- The PEM-encoded certificate to use with "manual".
//	tls_key         -- The PEM-encoded private key to use with "manual".
func ConfigureProxy(ctx context.Context, config map[string]string) error {
	d, err := newDeployment(ctx)
	if err != nil {
		return err
	}

	if config == nil {
		config = make(map[string]string)
	}

	if config["certificate"] == "" {
		config["certificate"] = "internal"
	}

	if config["domain"] != "" && !domainRegexp.MatchString(config["domain"]) {
		return errors.New("invalid domain '" + config["domain"] + "'")
	}

	switch config["certificate"] {
	case "internal":
		// Nothing to check, the certificate gets issued as needed.
	case "acme":
		if config["domain"] == "" || config["acme_email"] == "" {
			return errors.New("ACME requires both a domain and an email address")
		}
	case "manual":
		_, err = tls.X509KeyPair([]byte(config["tls_certificate"]), []byte(config["tls_key"]))
		if err != nil {
			return errors.New("invalid certificate or private key provided")
		}
	default:
		return errors.New("invalid certificate source '" + config["certificate"] + "'")
	}

	_, _, err = d.client.GetInstance(proxyContainerName)
	if err != nil {
		return errors.New("the proxy hasn't been initialized")
	}

	// Store the provided certificate.
	if config["certificate"] == "manual" {
		err = d.pushFiles(d.client, proxyContainerName, map[string][]byte{
			"/tls/server.crt": []byte(config["tls_certificate"]),
			"/tls/server.key": []byte(config["tls_key"]),
		})
		if err != nil {
			return err
		}
	}

	// Save the proxy configuration.
	project, projectEtag, err := d.server.GetProject(projectName)
	if err != nil {
		return err
	}

	project.Config["user.reverse-proxy.certificate"] = config["certificate"]

	for _, key := range []string{"domain", "acme_email"} {
		if config[key] != "" {
			project.Config["user.reverse-proxy."+key] = config[key]
		} else {
			delete(project.Config, "user.reverse-proxy."+key)
		}
	}

	err = d.server.UpdateProject(projectName, project.ProjectPut, projectEtag)
	if err != nil {
		return err
	}

	return d.apply(config["certificate"] == "manual")
}

// RefreshOCIImages refreshes the OCI images used by the proxy containers.
//
// The proxy configuration is regenerated in the process, picking up any
// change to the members of the Incus cluster or the addresses of the proxy.
//
// Configuration fields:
//
//	oci_tag -- Optional, the proxy OCI image tag to switch to.
func RefreshOCIImages(ctx context.Context, config map[string]string) error {
	// Temporarily add /opt/incus/bin to $PATH so the skopeo binary bundled with Incus
	// can be found. We don't just add /opt/incus/bin to the incus-osd service definition
	// because of conflicts with various tpm2_* commands.
	originalPath := os.Getenv("PATH")

	err := os.Setenv("PATH", originalPath+":/opt/incus/bin")
	if err != nil {
		return err
	}

	defer func() {
		_ = os.Setenv("PATH", originalPath)
	}()

	d, err := newDeployment(ctx)
	if err != nil {
		return err
	}

	err = d.refresh(homepageContainerName, homepageDockerImage, "")
	if err != nil {
		return err
	}

	err = d.refresh(proxyContainerName, proxyDockerImage, config["oci_tag"])
	if err != nil {
		return err
	}

	return d.apply(false)
}

// GetServiceState returns the state of the managed proxy, based on Incus API data.
func GetServiceState(ctx context.Context) (*api.ApplicationIncusStateServicesReverseProxy, error) {
	ret := &api.ApplicationIncusStateServicesReverseProxy{}

	d, err := newDeployment(ctx)
	if err != nil {
		return nil, err
	}

	// Without the project, no proxy was ever deployed.
	project, _, err := d.server.GetProject(projectName)
	if err != nil {
		return ret, nil //nolint:nilerr
	}

	instance, _, err := d.client.GetInstance(proxyContainerName)
	if err != nil {
		if incusapi.StatusErrorCheck(err, http.StatusNotFound) {
			return ret, nil
		}

		return nil, err
	}

	ret.Deployed = true
	ret.Domain = project.Config["user.reverse-proxy.domain"]

	// Report the version from the image, falling back to its tag.
	ret.Version = instance.Config["image.oci.version"]
	if ret.Version == "" {
		_, ret.Version, _ = strings.Cut(instance.Config["user.reverse-proxy.image"], ":")
	}

	// Report where the homepage can be found.
	if ret.Domain != "" {
		ret.URL = "https://" + ret.Domain
	} else {
		addresses, err := d.addresses(proxyContainerName, "eth0", false)
		if err == nil {
			ret.URL = "https://" + d.hostname(addresses[0])
		}
	}

	return ret, nil
}

// Sync brings the proxy in line with the deployed services.
func Sync(ctx context.Context) error {
	d, err := newDeployment(ctx)
	if err != nil {
		return err
	}

	return d.apply(false)
}

// GetInfo returns how the proxy currently exposes services.
func GetInfo(ctx context.Context) (*Info, error) {
	d, err := newDeployment(ctx)
	if err != nil {
		return nil, err
	}

	project, _, err := d.server.GetProject(projectName)
	if err != nil {
		return nil, err
	}

	_, _, err = d.client.GetInstance(proxyContainerName)
	if err != nil {
		return nil, errors.New("the reverse proxy hasn't been initialized")
	}

	ret := &Info{
		Domain:      project.Config["user.reverse-proxy.domain"],
		Certificate: project.Config["user.reverse-proxy.certificate"],
		Network:     project.Config["user.reverse-proxy.network"],
		Authority:   project.Config["user.pki.ca_cert"],
		services:    map[string]string{},
	}

	ret.External, err = d.addresses(proxyContainerName, "eth0", false)
	if err != nil {
		return nil, err
	}

	ret.Internal, err = d.addresses(proxyContainerName, "eth1", false)
	if err != nil {
		return nil, err
	}

	// Incus stays on its own port of every address of the proxy.
	for _, address := range ret.External {
		ret.Incus = append(ret.Incus, net.JoinHostPort(address, incusPort))
	}

	if ret.Domain != "" {
		ret.Incus = append(ret.Incus, "incus."+ret.Domain)
	}

	for _, entry := range proxiedServices {
		if ret.Domain != "" {
			ret.services[entry.ID] = entry.ID + "." + ret.Domain
		} else {
			ret.services[entry.ID] = net.JoinHostPort(ret.External[0], entry.Port)
		}
	}

	return ret, nil
}

// newDeployment connects to Incus.
func newDeployment(ctx context.Context) (*deployment, error) {
	incusClient, err := incus.ConnectIncusUnixWithContext(ctx, "", nil)
	if err != nil {
		return nil, err
	}

	return &deployment{server: incusClient, client: incusClient.UseProject(projectName)}, nil
}

// create creates and starts a container with a data volume attached at the given path.
func (d *deployment) create(client incus.InstanceServer, name string, image string, path string, files map[string][]byte, config map[string]string, devices map[string]map[string]string) error {
	err := client.CreateStoragePoolVolume("local", incusapi.StorageVolumesPost{
		Name: name + "-data",
		Type: "custom",
	})
	if err != nil {
		return err
	}

	// Some files must be in place before the container starts. Incus finds
	// the member holding the volume, its file API can't be targeted.
	err = d.pushFiles(d.client, name, files)
	if err != nil {
		return err
	}

	config["boot.autorestart"] = "true"

	devices["data"] = map[string]string{
		"type":      "disk",
		"pool":      "local",
		"source":    name + "-data",
		"path":      path,
		"dependent": "true",
	}

	// The OCI image is downloaded by the target cluster member itself, so it matches its architecture.
	op, err := client.CreateInstance(incusapi.InstancesPost{
		Name: name,
		InstancePut: incusapi.InstancePut{
			Config:  config,
			Devices: devices,
		},
		Source: incusapi.InstanceSource{
			Type:     "image",
			Protocol: "oci",
			Server:   "https://" + dockerHost,
			Alias:    image,
		},
		Type:  "container",
		Start: true,
	})
	if err != nil {
		return err
	}

	return op.Wait()
}

// apply brings the certificate, proxy configuration and homepage in line with the current state.
func (d *deployment) apply(restart bool) error {
	project, _, err := d.server.GetProject(projectName)
	if err != nil {
		return err
	}

	s := settings{
		Domain:      project.Config["user.reverse-proxy.domain"],
		Certificate: project.Config["user.reverse-proxy.certificate"],
	}

	s.Backends, err = d.backends(project.Config["user.reverse-proxy.network"])
	if err != nil {
		return err
	}

	proxy, _, err := d.client.GetInstance(proxyContainerName)
	if err != nil {
		return err
	}

	_, _, err = d.client.GetInstance(homepageContainerName)
	if err != nil {
		return err
	}

	proxyAddresses, err := d.addresses(proxyContainerName, "", true)
	if err != nil {
		return err
	}

	externalAddresses, err := d.addresses(proxyContainerName, "eth0", false)
	if err != nil {
		return err
	}

	homepageAddresses, err := d.addresses(homepageContainerName, "eth0", false)
	if err != nil {
		return err
	}

	s.Homepage = net.JoinHostPort(homepageAddresses[0], "80")

	// With a domain, services move to their own sub-domain.
	incusService := service{Name: "Incus", Description: "Manage instances, storage and networks."}

	if s.Domain != "" {
		incusService.URL = "https://incus." + s.Domain + "/"
	} else {
		incusService.Port = incusPort
		incusService.URL = "https://" + d.hostname(externalAddresses[0]) + ":" + incusPort + "/"
	}

	s.Services = []service{incusService}

	s.Proxied, err = d.proxied(s.Domain, externalAddresses[0])
	if err != nil {
		return err
	}

	s.Services = append(s.Services, s.Proxied...)

	//
	// Certificate.
	//

	ca, err := pki.ProjectAuthority(d.server, projectName)
	if err != nil {
		return err
	}

	// The certificate authority is used to check the certificate of the services.
	proxyFiles := map[string][]byte{"/tls/ca.crt": ca.Cert}
	homepageFiles := map[string][]byte{}

	if s.Certificate == "internal" {
		// The certificate covers the addresses of the proxy and any name under the domain.
		sans := slices.Clone(proxyAddresses)
		if s.Domain != "" {
			sans = append(sans, s.Domain, "*."+s.Domain)
		}

		// Only replace the certificate when it no longer fits.
		current, _ := d.readFile(d.client, proxyContainerName, "/tls/server.crt")
		if !ca.Covers(current, sans...) {
			cert, err := ca.Issue("reverse-proxy", true, sans...)
			if err != nil {
				return err
			}

			proxyFiles["/tls/server.crt"] = cert.Cert
			proxyFiles["/tls/server.key"] = cert.Key
			restart = true
		}

		homepageFiles["/ca.crt"] = ca.Cert
	}

	//
	// Homepage.
	//

	var buf bytes.Buffer

	page, err := htmltemplate.ParseFS(embeddedTemplates, "index.html.tmpl")
	if err != nil {
		return err
	}

	err = page.Execute(&buf, s)
	if err != nil {
		return err
	}

	homepageFiles["/index.html"] = buf.Bytes()

	err = d.pushFiles(d.client, homepageContainerName, homepageFiles)
	if err != nil {
		return err
	}

	//
	// Proxy.
	//

	// The listening ports and ACME are part of the static configuration.
	changed, err := d.setEnvironment(proxy.Name, d.environment(s, project.Config["user.reverse-proxy.acme_email"]))
	if err != nil {
		return err
	}

	err = d.pushFiles(d.client, proxyContainerName, proxyFiles)
	if err != nil {
		return err
	}

	buf.Reset()

	t, err := template.ParseFS(embeddedTemplates, "traefik.yaml.tmpl")
	if err != nil {
		return err
	}

	err = t.Execute(&buf, s)
	if err != nil {
		return err
	}

	err = d.pushFiles(d.client, proxyContainerName, map[string][]byte{
		"/dynamic/services.yaml": buf.Bytes(),
	})
	if err != nil {
		return err
	}

	// Configuration changes are picked up live, the certificate and static configuration aren't.
	if restart || changed {
		op, err := d.client.UpdateInstanceState(proxyContainerName, incusapi.InstanceStatePut{
			Action:  "restart",
			Timeout: -1,
		}, "")
		if err != nil {
			return err
		}

		err = op.Wait()
		if err != nil {
			return err
		}
	}

	//
	// Incus.
	//

	// Incus only accepts the address of the client from trusted proxies.
	server, serverEtag, err := d.server.GetServer()
	if err != nil {
		return err
	}

	trusted := []string{}

	if server.Config["core.https_trusted_proxy"] != "" {
		trusted = strings.Split(server.Config["core.https_trusted_proxy"], ",")
	}

	changed = false

	for _, address := range proxyAddresses {
		if !slices.Contains(trusted, address) {
			trusted = append(trusted, address)
			changed = true
		}
	}

	if !changed {
		return nil
	}

	server.Config["core.https_trusted_proxy"] = strings.Join(trusted, ",")

	return d.server.UpdateServer(server.Writable(), serverEtag)
}

// proxied returns the deployed services which have their HTTPS terminated by the proxy.
func (d *deployment) proxied(domain string, address string) ([]service, error) {
	ret := []service{}

	for _, entry := range proxiedServices {
		_, _, err := d.client.GetInstance(entry.ID)
		if err != nil {
			if incusapi.StatusErrorCheck(err, http.StatusNotFound) {
				continue
			}

			return nil, err
		}

		addresses, err := d.addresses(entry.ID, "eth0", false)
		if err != nil {
			return nil, err
		}

		entry.Backend = net.JoinHostPort(addresses[0], entry.BackendPort)

		// With a domain, services move to their own sub-domain.
		if domain != "" {
			entry.URL = "https://" + entry.ID + "." + domain + "/"
			entry.Port = ""
		} else {
			entry.URL = "https://" + d.hostname(address) + ":" + entry.Port + "/"
		}

		ret = append(ret, entry)
	}

	return ret, nil
}

// environment returns the static configuration of the proxy.
func (*deployment) environment(s settings, email string) map[string]string {
	prefix := "environment.TRAEFIK_"

	ret := map[string]string{
		prefix + "ENTRYPOINTS_WEB_ADDRESS":       ":80",
		prefix + "ENTRYPOINTS_WEBSECURE_ADDRESS": ":443",
		prefix + "ENTRYPOINTS_INCUS_ADDRESS":     ":" + incusPort,
		prefix + "PROVIDERS_FILE_DIRECTORY":      "/etc/traefik/dynamic",
		prefix + "GLOBAL_CHECKNEWVERSION":        "false",
		prefix + "GLOBAL_SENDANONYMOUSUSAGE":     "false",
	}

	// Without a domain, each service gets its own port.
	for _, entry := range s.Proxied {
		if entry.Port != "" {
			ret[prefix+"ENTRYPOINTS_"+strings.ToUpper(entry.ID)+"_ADDRESS"] = ":" + entry.Port
		}
	}

	if s.Certificate == "acme" {
		ret[prefix+"CERTIFICATESRESOLVERS_ACME_ACME_EMAIL"] = email
		ret[prefix+"CERTIFICATESRESOLVERS_ACME_ACME_STORAGE"] = "/etc/traefik/acme.json"
		ret[prefix+"CERTIFICATESRESOLVERS_ACME_ACME_TLSCHALLENGE"] = "true"
	}

	return ret
}

// setEnvironment applies the static configuration of the proxy, reporting any change.
func (d *deployment) setEnvironment(name string, wanted map[string]string) (bool, error) {
	instance, etag, err := d.client.GetInstance(name)
	if err != nil {
		return false, err
	}

	current := map[string]string{}

	for key, value := range instance.Config {
		if strings.HasPrefix(key, "environment.TRAEFIK_") {
			current[key] = value

			delete(instance.Config, key)
		}
	}

	if maps.Equal(current, wanted) {
		return false, nil
	}

	maps.Copy(instance.Config, wanted)

	op, err := d.client.UpdateInstance(name, instance.Writable(), etag)
	if err != nil {
		return false, err
	}

	return true, op.Wait()
}

// readFile reads a file from the data volume of a container.
func (*deployment) readFile(client incus.InstanceServer, name string, path string) ([]byte, error) {
	sftpConn, err := client.GetStoragePoolVolumeFileSFTP("local", "custom", name+"-data")
	if err != nil {
		return nil, err
	}

	defer sftpConn.Close()

	file, err := sftpConn.Open(path)
	if err != nil {
		return nil, err
	}

	defer file.Close()

	return io.ReadAll(file)
}

// pushFiles writes files to the data volume of a container.
func (*deployment) pushFiles(client incus.InstanceServer, name string, files map[string][]byte) error {
	if len(files) == 0 {
		return nil
	}

	sftpConn, err := client.GetStoragePoolVolumeFileSFTP("local", "custom", name+"-data")
	if err != nil {
		return err
	}

	defer sftpConn.Close()

	for path, content := range files {
		i := strings.LastIndex(path, "/")
		if i > 0 {
			err = sftpConn.MkdirAll(path[:i])
			if err != nil {
				return err
			}
		}

		file, err := sftpConn.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC)
		if err != nil {
			return err
		}

		// Private keys must not be world readable.
		mode := os.FileMode(0o644)
		if strings.HasSuffix(path, ".key") {
			mode = 0o600
		}

		err = file.Chmod(mode)
		if err != nil {
			_ = file.Close()

			return err
		}

		_, err = file.Write(content)
		if err != nil {
			_ = file.Close()

			return err
		}

		err = file.Close()
		if err != nil {
			return err
		}
	}

	return nil
}

// backends returns the addresses that Incus can be reached at.
func (d *deployment) backends(network string) ([]string, error) {
	backends := []string{}

	// In a cluster, spread the load across all the members.
	if d.server.IsClustered() {
		members, err := d.server.GetClusterMembers()
		if err != nil {
			return nil, err
		}

		for _, member := range members {
			u, err := url.Parse(member.URL)
			if err != nil {
				return nil, err
			}

			backends = append(backends, u.Host)
		}

		return backends, nil
	}

	// Otherwise reach the server through its address on the internal network.
	server, _, err := d.server.GetServer()
	if err != nil {
		return nil, err
	}

	_, port, err := net.SplitHostPort(server.Config["core.https_address"])
	if err != nil {
		return nil, errors.New("the Incus API isn't listening on the network")
	}

	internal, _, err := d.server.GetNetwork(network)
	if err != nil {
		return nil, err
	}

	for _, key := range []string{"ipv6.address", "ipv4.address"} {
		address, _, err := net.ParseCIDR(internal.Config[key])
		if err != nil {
			continue
		}

		return []string{net.JoinHostPort(address.String(), port)}, nil
	}

	return nil, errors.New("the Incus network '" + network + "' doesn't have an address")
}

// addresses returns the global addresses of a container, IPv4 first, optionally limited to one interface.
func (d *deployment) addresses(name string, device string, all bool) ([]string, error) {
	addresses := []string{}

	// Give the container some time to configure its interfaces.
	for range 30 {
		addresses = []string{}
		interfaces := 0
		expected := 0

		state, _, err := d.client.GetInstanceState(name)
		if err != nil {
			return nil, err
		}

		for iface, network := range state.Network {
			if iface == "lo" || (device != "" && iface != device) {
				continue
			}

			expected++
			found := false

			for _, address := range network.Addresses {
				if address.Scope != "global" {
					continue
				}

				addresses = append(addresses, address.Address)
				found = true
			}

			if found {
				interfaces++
			}
		}

		if expected > 0 && interfaces == expected && (!all || len(addresses) > 0) {
			break
		}

		time.Sleep(time.Second)
	}

	if len(addresses) == 0 {
		return nil, errors.New("the container '" + name + "' doesn't have any address")
	}

	// Keep the order stable.
	slices.SortFunc(addresses, func(a string, b string) int {
		if strings.Contains(a, ":") != strings.Contains(b, ":") {
			if strings.Contains(a, ":") {
				return 1
			}

			return -1
		}

		return strings.Compare(a, b)
	})

	return addresses, nil
}

// hostname returns an address in the form used in URLs.
func (*deployment) hostname(address string) string {
	if strings.Contains(address, ":") {
		return "[" + address + "]"
	}

	return address
}

// refresh rebuilds a container if a newer version of its OCI image is available.
func (d *deployment) refresh(name string, defaultImage string, tag string) error {
	server, _, err := d.server.GetServer()
	if err != nil {
		return err
	}

	instance, _, err := d.client.GetInstance(name)
	if err != nil {
		return err
	}

	// Determine the target image alias.
	imageAlias := instance.Config["user.reverse-proxy.image"]
	if imageAlias == "" {
		imageAlias = defaultImage
	}

	if tag != "" {
		repository, _, _ := strings.Cut(defaultImage, ":")
		imageAlias = repository + ":" + tag
	}

	// Get the fingerprint of the current remote OCI image for the local architecture.
	ociRemote, err := incus.ConnectOCI("https://"+dockerHost, nil)
	if err != nil {
		return err
	}

	alias, _, err := ociRemote.GetImageAlias(imageAlias)
	if err != nil {
		if strings.Contains(err.Error(), "manifest unknown") {
			return errors.New("OCI image '" + dockerHost + "/" + imageAlias + "' doesn't exist")
		}

		return err
	}

	// The fingerprint can only be compared when the container runs on the local architecture.
	if instance.Architecture != server.Environment.KernelArchitecture {
		return errors.New("the proxy must be refreshed from a server of the " + instance.Architecture + " architecture")
	}

	// Nothing to do if the container was spawned from the current remote image.
	if instance.Config["user.reverse-proxy.image"] == imageAlias && instance.Config["volatile.base_image"] == alias.Target {
		return nil
	}

	// Stop the container.
	op, err := d.client.UpdateInstanceState(name, incusapi.InstanceStatePut{
		Action:  "stop",
		Timeout: -1,
	}, "")
	if err != nil {
		return err
	}

	err = op.Wait()
	if err != nil {
		return err
	}

	// Rebuild the container's rootfs from the remote OCI image.
	op, err = d.client.RebuildInstance(name, incusapi.InstanceRebuildPost{
		Source: incusapi.InstanceSource{
			Type:     "image",
			Protocol: "oci",
			Server:   "https://" + dockerHost,
			Alias:    imageAlias,
		},
	})
	if err != nil {
		return err
	}

	err = op.Wait()
	if err != nil {
		return err
	}

	// Incus reports the tag of its cached image, so keep track of the requested one.
	instance, etag, err := d.client.GetInstance(name)
	if err != nil {
		return err
	}

	instance.Config["user.reverse-proxy.image"] = imageAlias

	op, err = d.client.UpdateInstance(name, instance.Writable(), etag)
	if err != nil {
		return err
	}

	err = op.Wait()
	if err != nil {
		return err
	}

	// Start the container.
	op, err = d.client.UpdateInstanceState(name, incusapi.InstanceStatePut{
		Action:  "start",
		Timeout: -1,
	}, "")
	if err != nil {
		return err
	}

	return op.Wait()
}
