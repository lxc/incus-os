package sso

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"text/template"
	"time"

	incus "github.com/lxc/incus/v7/client"
	incusapi "github.com/lxc/incus/v7/shared/api"

	"github.com/lxc/incus-os/incus-osd/api"
	"github.com/lxc/incus-os/incus-osd/internal/pki"
	"github.com/lxc/incus-os/incus-osd/internal/reverseproxy"
)

//go:embed *.tmpl
var embeddedTemplates embed.FS

var dockerHost = "ghcr.io"

var dockerImage = "sebadob/rauthy:latest"

var containerName = "sso"

var projectName = "internal"

var defaultAdminEmail = "admin@incus.local"

var incusClientID = "incus"

// The service runs as this user and group in its container.
var serviceUID = 10001

var servicePort = "8443"

// deployment handles the single sign-on container.
type deployment struct {
	// Client for server-wide requests.
	server incus.InstanceServer

	// Client for the project holding the container.
	client incus.InstanceServer
}

// secrets holds the generated values which must survive a configuration change.
type secrets struct {
	Raft  string `json:"raft"`
	API   string `json:"api"`
	KeyID string `json:"key_id"`
	Key   string `json:"key"`
}

// settings holds the values used to render the service configuration.
type settings struct {
	AdminEmail     string
	AdminPassword  string
	Secrets        secrets
	Port           string
	Host           string
	TrustedProxies []string
	PasskeyID      string
	PasskeyOrigin  string
}

// oidcClient is the definition of a client in the format used by the service.
type oidcClient struct {
	ID                     string   `json:"id"`
	Name                   string   `json:"name"`
	Enabled                bool     `json:"enabled"`
	RedirectURIs           []string `json:"redirect_uris"`
	PostLogoutRedirectURIs []string `json:"post_logout_redirect_uris"`
	FlowsEnabled           []string `json:"flows_enabled"`
	AccessTokenAlg         string   `json:"access_token_alg"`
	IDTokenAlg             string   `json:"id_token_alg"`
	AuthCodeLifetime       int      `json:"auth_code_lifetime"`
	AccessTokenLifetime    int      `json:"access_token_lifetime"`
	Scopes                 []string `json:"scopes"`
	DefaultScopes          []string `json:"default_scopes"`
	Challenges             []string `json:"challenges"`
	ForceMFA               bool     `json:"force_mfa"`
	ClientURI              string   `json:"client_uri"`
}

// Initialize creates a single sign-on container behind the reverse proxy and configures
// Incus to authenticate its users through it.
//
// Configuration fields:
//
//	admin_email -- The email address of the initial administrator. If not specified, defaults to "admin@incus.local".
//	server      -- The Incus server to create the container on. If not specified, defaults to the local server.
func Initialize(ctx context.Context, config map[string]string) error {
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

	if config["admin_email"] == "" {
		config["admin_email"] = defaultAdminEmail
	}

	if !strings.Contains(config["admin_email"], "@") || strings.ContainsAny(config["admin_email"], "\"\\ \n") {
		return errors.New("invalid email address '" + config["admin_email"] + "'")
	}

	// The service is only reachable through the reverse proxy.
	info, err := reverseproxy.GetInfo(ctx)
	if err != nil {
		return err
	}

	project, projectEtag, err := d.server.GetProject(projectName)
	if err != nil {
		return errors.New("the Incus project '" + projectName + "' doesn't exist")
	}

	server, _, err := d.server.GetServer()
	if err != nil {
		return err
	}

	// Ensure Incus isn't already using another provider.
	if server.Config["oidc.issuer"] != "" {
		return errors.New("Incus is already configured to use '" + server.Config["oidc.issuer"] + "' for authentication") //nolint:staticcheck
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

	// Check if the container currently exists.
	_, _, err = d.client.GetInstance(containerName)
	if err == nil {
		return errors.New("a container '" + containerName + "' currently exists, refusing to initialize a new one")
	}

	//
	// Save the configuration.
	//

	password, err := d.random(24)
	if err != nil {
		return err
	}

	project.Config["user.sso.admin_email"] = config["admin_email"]
	project.Config["user.sso.admin_password"] = password

	err = d.server.UpdateProject(projectName, project.ProjectPut, projectEtag)
	if err != nil {
		return err
	}

	//
	// Deploy the container.
	//

	client := d.client.UseTarget(target)

	err = client.CreateStoragePoolVolume("local", incusapi.StorageVolumesPost{
		Name: containerName + "-data",
		Type: "custom",
	})
	if err != nil {
		return err
	}

	// The configuration must be in place before the container starts.
	generated := secrets{}

	generated.Raft, err = d.random(48)
	if err != nil {
		return err
	}

	generated.API, err = d.random(48)
	if err != nil {
		return err
	}

	generated.KeyID, err = d.random(8)
	if err != nil {
		return err
	}

	key := make([]byte, 32)

	_, err = rand.Read(key)
	if err != nil {
		return err
	}

	generated.Key = base64.StdEncoding.EncodeToString(key)

	content, err := json.Marshal(generated)
	if err != nil {
		return err
	}

	err = d.pushFiles(map[string][]byte{"/secrets.json": content, "/db/": nil})
	if err != nil {
		return err
	}

	_, err = d.configure(info)
	if err != nil {
		return err
	}

	// The configuration is read from the working directory.
	op, err := client.CreateInstance(incusapi.InstancesPost{
		Name: containerName,
		InstancePut: incusapi.InstancePut{
			Config: map[string]string{
				"boot.autorestart": "true",
				"oci.cwd":          "/data",
				"user.sso.image":   dockerImage,
			},
			Devices: map[string]map[string]string{
				"eth0": {
					"type":    "nic",
					"network": info.Network,
				},
				"data": {
					"type":      "disk",
					"pool":      "local",
					"source":    containerName + "-data",
					"path":      "/data/",
					"dependent": "true",
				},
			},
		},
		Source: incusapi.InstanceSource{
			Type:     "image",
			Protocol: "oci",
			Server:   "https://" + dockerHost,
			Alias:    dockerImage,
		},
		Type:  "container",
		Start: true,
	})
	if err != nil {
		return err
	}

	err = op.Wait()
	if err != nil {
		return err
	}

	err = d.wait(ctx, info)
	if err != nil {
		return err
	}

	// Make the service available through the proxy.
	err = reverseproxy.Sync(ctx)
	if err != nil {
		return err
	}

	return d.integrate(info)
}

// Sync brings the service and Incus in line with how the reverse proxy exposes them.
func Sync(ctx context.Context) error {
	d, err := newDeployment(ctx)
	if err != nil {
		return err
	}

	// Nothing to do if the service isn't deployed.
	_, _, err = d.client.GetInstance(containerName)
	if err != nil {
		if incusapi.StatusErrorCheck(err, http.StatusNotFound) {
			return nil
		}

		return err
	}

	info, err := reverseproxy.GetInfo(ctx)
	if err != nil {
		return err
	}

	changed, err := d.configure(info)
	if err != nil {
		return err
	}

	// The configuration is only read on startup.
	if changed {
		op, err := d.client.UpdateInstanceState(containerName, incusapi.InstanceStatePut{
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

		err = d.wait(ctx, info)
		if err != nil {
			return err
		}
	}

	return d.integrate(info)
}

// RefreshOCIImages refreshes the OCI image used by the single sign-on container.
//
// Configuration fields:
//
//	oci_tag -- Optional, the OCI image tag to switch to.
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

	err = d.refresh(config["oci_tag"])
	if err != nil {
		return err
	}

	// The address of the container may have changed.
	err = reverseproxy.Sync(ctx)
	if err != nil {
		return err
	}

	return Sync(ctx)
}

// GetServiceState returns the state of the managed single sign-on service, based on Incus API data.
func GetServiceState(ctx context.Context) (*api.ApplicationIncusStateServicesSSO, error) {
	ret := &api.ApplicationIncusStateServicesSSO{}

	d, err := newDeployment(ctx)
	if err != nil {
		return nil, err
	}

	// Without the project, nothing was ever deployed.
	project, _, err := d.server.GetProject(projectName)
	if err != nil {
		return ret, nil //nolint:nilerr
	}

	instance, _, err := d.client.GetInstance(containerName)
	if err != nil {
		if incusapi.StatusErrorCheck(err, http.StatusNotFound) {
			return ret, nil
		}

		return nil, err
	}

	ret.Deployed = true
	ret.AdminEmail = project.Config["user.sso.admin_email"]
	ret.AdminInitialPassword = project.Config["user.sso.admin_password"]

	// Report the version from the image, falling back to its tag.
	ret.Version = instance.Config["image.oci.version"]
	if ret.Version == "" {
		_, ret.Version, _ = strings.Cut(instance.Config["user.sso.image"], ":")
	}

	// The address is that of the issuer configured in Incus.
	server, _, err := d.server.GetServer()
	if err == nil {
		ret.URL = strings.TrimSuffix(server.Config["oidc.issuer"], "auth/v1/")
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

// random returns a random alphanumeric string.
func (*deployment) random(length int) (string, error) {
	// Characters which are easily mistaken for each other are left out.
	charset := "abcdefghijkmnopqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"

	buf := make([]byte, length)

	_, err := rand.Read(buf)
	if err != nil {
		return "", err
	}

	for i, b := range buf {
		buf[i] = charset[int(b)%len(charset)]
	}

	return string(buf), nil
}

// issuer returns the address users and Incus reach the service at.
func (*deployment) issuer(info *reverseproxy.Info) string {
	return "https://" + info.Host(containerName) + "/auth/v1/"
}

// configure writes the service configuration to its data volume, reporting any change.
func (d *deployment) configure(info *reverseproxy.Info) (bool, error) {
	project, _, err := d.server.GetProject(projectName)
	if err != nil {
		return false, err
	}

	s := settings{
		AdminEmail:    project.Config["user.sso.admin_email"],
		AdminPassword: project.Config["user.sso.admin_password"],
		Port:          servicePort,
		Host:          info.Host(containerName),
	}

	content, err := d.readFile("/secrets.json")
	if err != nil {
		return false, err
	}

	err = json.Unmarshal(content, &s.Secrets)
	if err != nil {
		return false, err
	}

	// The address of the client is only accepted from the proxy.
	for _, address := range info.Internal {
		if strings.Contains(address, ":") {
			s.TrustedProxies = append(s.TrustedProxies, address+"/128")
		} else {
			s.TrustedProxies = append(s.TrustedProxies, address+"/32")
		}
	}

	// Passkeys are bound to a DNS name, so can't be used until a domain is configured.
	if info.Domain != "" {
		s.PasskeyID = info.Host(containerName)
		s.PasskeyOrigin = "https://" + info.Host(containerName) + ":443"
	} else {
		s.PasskeyID = "localhost"
		s.PasskeyOrigin = "https://localhost:" + servicePort
	}

	files := map[string][]byte{}

	var buf bytes.Buffer

	t, err := template.ParseFS(embeddedTemplates, "config.toml.tmpl")
	if err != nil {
		return false, err
	}

	err = t.Execute(&buf, s)
	if err != nil {
		return false, err
	}

	files["/config.toml"] = buf.Bytes()

	files["/bootstrap/clients.json"], err = d.clients(info)
	if err != nil {
		return false, err
	}

	// Only write what changed.
	for path, content := range files {
		current, _ := d.readFile(path)
		if bytes.Equal(current, content) {
			delete(files, path)
		}
	}

	// The proxy checks the certificate against the name of the container.
	ca, err := pki.ProjectAuthority(d.server, projectName)
	if err != nil {
		return false, err
	}

	current, _ := d.readFile("/tls/tls.crt")
	if !ca.Covers(current, containerName) {
		cert, err := ca.Issue(containerName, true, containerName)
		if err != nil {
			return false, err
		}

		files["/tls/tls.crt"] = cert.Cert
		files["/tls/tls.key"] = cert.Key
	}

	err = d.pushFiles(files)
	if err != nil {
		return false, err
	}

	return len(files) > 0, nil
}

// clients returns the definition of the clients allowed to use the service.
func (d *deployment) clients(info *reverseproxy.Info) ([]byte, error) {
	// Incus can be reached through the proxy or directly on any of its servers.
	hosts := slices.Clone(info.Incus)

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

			hosts = append(hosts, u.Host)
		}
	} else {
		server, _, err := d.server.GetServer()
		if err != nil {
			return nil, err
		}

		hosts = append(hosts, server.Environment.Addresses...)
	}

	// The service doesn't accept IPv6 addresses in the addresses of its clients.
	hosts = slices.DeleteFunc(hosts, func(host string) bool {
		return strings.Contains(host, "[")
	})

	slices.Sort(hosts)
	hosts = slices.Compact(hosts)

	if len(hosts) == 0 {
		return nil, errors.New("Incus must be reachable through a DNS name or IPv4 address") //nolint:staticcheck
	}

	incusClient := oidcClient{
		ID:                  incusClientID,
		Name:                "Incus",
		Enabled:             true,
		FlowsEnabled:        []string{"authorization_code", "refresh_token", "urn:ietf:params:oauth:grant-type:device_code"},
		AccessTokenAlg:      "RS256",
		IDTokenAlg:          "RS256",
		AuthCodeLifetime:    60,
		AccessTokenLifetime: 300,
		Scopes:              []string{"email", "openid", "profile"},
		DefaultScopes:       []string{"email", "openid", "profile"},
		Challenges:          []string{"plain", "S256"},
		ClientURI:           "https://" + hosts[0],
	}

	for _, host := range hosts {
		incusClient.RedirectURIs = append(incusClient.RedirectURIs, "https://"+host+"/oidc/callback")
		incusClient.PostLogoutRedirectURIs = append(incusClient.PostLogoutRedirectURIs, "https://"+host+"/oidc/logout")
	}

	return json.MarshalIndent([]oidcClient{incusClient}, "", "  ")
}

// integrate configures Incus to authenticate its users through the service.
func (d *deployment) integrate(info *reverseproxy.Info) error {
	server, etag, err := d.server.GetServer()
	if err != nil {
		return err
	}

	wanted := map[string]string{
		"oidc.issuer":    d.issuer(info),
		"oidc.client.id": incusClientID,
		"oidc.scopes":    "openid,email,profile",
		"oidc.claim":     "email",
	}

	changed := false

	for key, value := range wanted {
		if server.Config[key] != value {
			server.Config[key] = value
			changed = true
		}
	}

	if changed {
		err = d.server.UpdateServer(server.Writable(), etag)
		if err != nil {
			return err
		}
	}

	// Incus must trust the certificate of the proxy to reach the service.
	if info.Certificate != "internal" {
		return nil
	}

	return d.trust(info.Authority, server.Environment.ServerName)
}

// trust adds the certificate authority of the deployment to the system store of every server.
func (d *deployment) trust(authority string, local string) error {
	// Requests for the local server don't need a target.
	targets := []string{""}

	if d.server.IsClustered() {
		names, err := d.server.GetClusterMemberNames()
		if err != nil {
			return err
		}

		// Incus gets restarted, so handle the local server last.
		targets = []string{}

		for _, name := range names {
			if name != local {
				targets = append(targets, "?target="+name)
			}
		}

		targets = append(targets, "?target="+local)
	}

	for i, target := range targets {
		resp, _, err := d.server.RawQuery(http.MethodGet, "/os/1.0/system/security"+target, nil, "")
		if err != nil {
			return err
		} else if resp.StatusCode != http.StatusOK {
			return errors.New("bad response: " + resp.Error)
		}

		security := &api.SystemSecurity{}

		err = json.Unmarshal(resp.Metadata, security)
		if err != nil {
			return err
		}

		if slices.Contains(security.Config.CustomCACerts, authority) {
			continue
		}

		security.Config.CustomCACerts = append(security.Config.CustomCACerts, authority)

		resp, _, err = d.server.RawQuery(http.MethodPut, "/os/1.0/system/security"+target, security, "")
		if err != nil {
			return err
		} else if resp.StatusCode != http.StatusOK {
			return errors.New("bad response: " + resp.Error)
		}

		// Incus only loads the system store on startup. The local restart
		// cuts the connection used to request it, so its result is ignored.
		resp, _, err = d.server.RawQuery(http.MethodPost, "/os/1.0/applications/incus/:restart"+target, nil, "")

		if i == len(targets)-1 {
			break
		}

		if err != nil {
			return err
		} else if resp.StatusCode != http.StatusOK {
			return errors.New("bad response: " + resp.Error)
		}
	}

	return nil
}

// wait blocks until the service answers requests.
func (d *deployment) wait(ctx context.Context, info *reverseproxy.Info) error {
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM([]byte(info.Authority))

	httpClient := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: containerName, MinVersion: tls.VersionTLS12},
		},
	}

	var lastErr error

	for range 60 {
		time.Sleep(time.Second)

		state, _, err := d.client.GetInstanceState(containerName)
		if err != nil {
			return err
		}

		network, ok := state.Network["eth0"]
		if !ok {
			continue
		}

		for _, address := range network.Addresses {
			if address.Scope != "global" {
				continue
			}

			// Any answer will do, requests which don't come from the proxy get refused.
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+net.JoinHostPort(address.Address, servicePort)+"/auth/v1/health", nil)
			if err != nil {
				return err
			}

			resp, err := httpClient.Do(req)
			if err != nil {
				lastErr = err

				continue
			}

			_ = resp.Body.Close()

			return nil
		}
	}

	if lastErr != nil {
		return errors.New("the single sign-on service didn't start: " + lastErr.Error())
	}

	return errors.New("the single sign-on service didn't get an address")
}

// readFile reads a file from the data volume.
func (d *deployment) readFile(path string) ([]byte, error) {
	sftpConn, err := d.client.GetStoragePoolVolumeFileSFTP("local", "custom", containerName+"-data")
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

// pushFiles writes files to the data volume, a path ending with a slash being a directory.
func (d *deployment) pushFiles(files map[string][]byte) error {
	if len(files) == 0 {
		return nil
	}

	// Incus finds the member holding the volume, its file API can't be targeted.
	sftpConn, err := d.client.GetStoragePoolVolumeFileSFTP("local", "custom", containerName+"-data")
	if err != nil {
		return err
	}

	defer sftpConn.Close()

	// Everything belongs to the user the service runs as.
	err = sftpConn.Chown("/", serviceUID, serviceUID)
	if err != nil {
		return err
	}

	for path, content := range files {
		dir := path[:strings.LastIndex(path, "/")]
		if dir != "" {
			err = sftpConn.MkdirAll(dir)
			if err != nil {
				return err
			}

			err = sftpConn.Chown(dir, serviceUID, serviceUID)
			if err != nil {
				return err
			}
		}

		if strings.HasSuffix(path, "/") {
			continue
		}

		file, err := sftpConn.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC)
		if err != nil {
			return err
		}

		// All of the files hold secrets or are only of use to the service.
		err = file.Chmod(0o600)
		if err != nil {
			_ = file.Close()

			return err
		}

		err = file.Chown(serviceUID, serviceUID)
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

// refresh rebuilds the container if a newer version of its OCI image is available.
func (d *deployment) refresh(tag string) error {
	server, _, err := d.server.GetServer()
	if err != nil {
		return err
	}

	instance, _, err := d.client.GetInstance(containerName)
	if err != nil {
		return err
	}

	// Determine the target image alias.
	imageAlias := instance.Config["user.sso.image"]
	if imageAlias == "" {
		imageAlias = dockerImage
	}

	if tag != "" {
		repository, _, _ := strings.Cut(dockerImage, ":")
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
		return errors.New("the container must be refreshed from a server of the " + instance.Architecture + " architecture")
	}

	// Nothing to do if the container was spawned from the current remote image.
	if instance.Config["user.sso.image"] == imageAlias && instance.Config["volatile.base_image"] == alias.Target {
		return nil
	}

	// Stop the container.
	op, err := d.client.UpdateInstanceState(containerName, incusapi.InstanceStatePut{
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
	op, err = d.client.RebuildInstance(containerName, incusapi.InstanceRebuildPost{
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
	instance, etag, err := d.client.GetInstance(containerName)
	if err != nil {
		return err
	}

	instance.Config["user.sso.image"] = imageAlias

	op, err = d.client.UpdateInstance(containerName, instance.Writable(), etag)
	if err != nil {
		return err
	}

	err = op.Wait()
	if err != nil {
		return err
	}

	// Start the container.
	op, err = d.client.UpdateInstanceState(containerName, incusapi.InstanceStatePut{
		Action:  "start",
		Timeout: -1,
	}, "")
	if err != nil {
		return err
	}

	return op.Wait()
}
