package ovn

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	incus "github.com/lxc/incus/v7/client"
	incusapi "github.com/lxc/incus/v7/shared/api"

	"github.com/lxc/incus-os/incus-osd/api"
	"github.com/lxc/incus-os/incus-osd/internal/pki"
)

//go:embed *.sh
var embeddedScripts embed.FS

var ovnDockerHost = "ghcr.io"

var ovnDockerImage = "zabbly/ovn-central:latest"

var ovnControlContainerNames = []string{"ovn-central01", "ovn-central02", "ovn-central03"}

var projectName = "internal"

// cluster handles the containers making up the OVN control plane.
type cluster struct {
	client incus.InstanceServer
}

// InitializeCluster creates an OVN control plane consisting of three servers, each running
// the northbound and southbound databases as well as ovn-northd. It then points Incus and
// the IncusOS OVN service of each member of the Incus cluster at it.
//
// Configuration fields:
//
//	control_servers -- A comma-separated list of three Incus servers to use for hosting the OVN control plane.
//	                   If not specified, the first three reported cluster members will be used.
//	network -- The Incus network for the OVN control plane to use. If not specified, defaults to "meshbr0".
func InitializeCluster(ctx context.Context, config map[string]string) error {
	incusClient, err := incus.ConnectIncusUnixWithContext(ctx, "", nil)
	if err != nil {
		return err
	}

	//
	// Start by checking the provided configuration.
	//

	if config == nil {
		config = make(map[string]string)
	}

	// If no network was provided, supply a default.
	if config["network"] == "" {
		config["network"] = "meshbr0"
	}

	// Ensure the specified network exists.
	_, _, err = incusClient.GetNetwork(config["network"])
	if err != nil {
		return errors.New("the Incus network '" + config["network"] + "' doesn't exist")
	}

	// Ensure the 'internal' project exists.
	project, projectEtag, err := incusClient.GetProject(projectName)
	if err != nil {
		return errors.New("the Incus project '" + projectName + "' doesn't exist")
	}

	// Ensure we're running in an Incus cluster.
	if !incusClient.IsClustered() {
		return errors.New("can only deploy OVN in an Incus cluster")
	}

	clusterMembers, err := incusClient.GetClusterMembers()
	if err != nil {
		return err
	}

	// Ensure the cluster consists of at least three members.
	if len(clusterMembers) < 3 {
		return errors.New("the Incus cluster must consist of at least three servers")
	}

	// Ensure Incus isn't already using OVN.
	server, _, err := incusClient.GetServer()
	if err != nil {
		return err
	}

	if server.Config["network.ovn.northbound_connection"] != "" {
		return errors.New("an OVN deployment is already configured in Incus")
	}

	c := &cluster{client: incusClient.UseProject(projectName)}

	// Ensure that each cluster member is online and doesn't have the OVN service already enabled.
	for _, member := range clusterMembers {
		if member.Status != "Online" {
			return errors.New("Incus server '" + member.ServerName + "' state isn't Online: " + member.Status)
		}

		ovnService, err := c.getService(member.ServerName)
		if err != nil {
			return err
		}

		if ovnService.Config.Enabled {
			return errors.New("the OVN service is already enabled on Incus server '" + member.ServerName + "'")
		}
	}

	controlServers := []string{}

	if config["control_servers"] != "" {
		controlServers = strings.Split(config["control_servers"], ",")
	}

	// Ensure valid members were specified for hosting the OVN control plane.
	switch len(controlServers) {
	case 0:
		// If no specific Incus servers were specified, arbitrarily pick the first three
		// reported cluster members.
		for i := range 3 {
			controlServers = append(controlServers, clusterMembers[i].ServerName)
		}
	case 3:
		// If three specific Incus servers were specified, make sure they exist.
		for i := range 3 {
			if !slices.ContainsFunc(clusterMembers, func(m incusapi.ClusterMember) bool {
				return m.ServerName == controlServers[i]
			}) {
				return errors.New("specified Incus server '" + controlServers[i] + "' isn't a member of the cluster")
			}
		}
	default:
		return errors.New("exactly zero or three Incus servers must be defined for hosting the OVN control plane")
	}

	// Check if any of the OVN control plane containers currently exist.
	for _, name := range ovnControlContainerNames {
		_, _, err := c.client.GetInstance(name)
		if err == nil {
			return errors.New("an OVN container '" + name + "' currently exists, refusing to initialize a new OVN control plane")
		}
	}

	//
	// Save cluster-wide OVN configuration.
	//

	project.Config["user.ovn.network"] = config["network"]

	err = incusClient.UpdateProject(projectName, project.ProjectPut, projectEtag)
	if err != nil {
		return err
	}

	//
	// Generate the certificates.
	//

	ca, err := pki.NewAuthority("OVN CA")
	if err != nil {
		return err
	}

	// Incus uses a single certificate across the cluster.
	incusCert, err := ca.Issue("incus", false)
	if err != nil {
		return err
	}

	// So does the IncusOS OVN service.
	incusOSCert, err := ca.Issue("incusos", false)
	if err != nil {
		return err
	}

	//
	// Deploy the OVN control plane.
	//

	addresses := []string{}

	for i, name := range ovnControlContainerNames {
		address, err := c.deploy(controlServers[i], name, config["network"], ca, addresses)
		if err != nil {
			return err
		}

		addresses = append(addresses, address)
	}

	// Let every server know about all the others.
	for _, name := range ovnControlContainerNames {
		err := c.setMembers(name, addresses)
		if err != nil {
			return err
		}
	}

	//
	// Configure the IncusOS OVN service on each cluster member, Incus needs it to be running.
	//

	for _, member := range clusterMembers {
		ovnService, err := c.getService(member.ServerName)
		if err != nil {
			return err
		}

		ovnService.Config.Enabled = true
		ovnService.Config.Database = c.connection(addresses, "6642")
		ovnService.Config.TLSCACertificate = string(ca.Cert)
		ovnService.Config.TLSClientCertificate = string(incusOSCert.Cert)
		ovnService.Config.TLSClientKey = string(incusOSCert.Key)

		resp, _, err := c.client.RawQuery("PUT", "/os/1.0/services/ovn?target="+member.ServerName, ovnService, "")
		if err != nil {
			return err
		} else if resp.StatusCode != http.StatusOK {
			return errors.New("bad response: " + resp.Error)
		}
	}

	//
	// Configure Incus.
	//

	server, serverEtag, err := incusClient.GetServer()
	if err != nil {
		return err
	}

	server.Config["network.ovn.northbound_connection"] = c.connection(addresses, "6641")
	server.Config["network.ovn.ca_cert"] = string(ca.Cert)
	server.Config["network.ovn.client_cert"] = string(incusCert.Cert)
	server.Config["network.ovn.client_key"] = string(incusCert.Key)

	err = incusClient.UpdateServer(server.Writable(), serverEtag)
	if err != nil {
		return err
	}

	return nil
}

// RefreshOCIImages refreshes the OCI image used by the OVN containers.
//
// The current remote OCI image is compared with the one used to spawn the OVN
// containers running on the architecture of the local system. Outdated
// containers get rebuilt one at a time, each cluster member downloading the
// image matching its own architecture.
//
// Configuration fields:
//
//	oci_tag -- Optional, the OVN OCI image tag to switch to.
//	force   -- Optional, if "true", don't wait for the OVN databases to be healthy
//	           before rebuilding a container.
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

	incusClient, err := incus.ConnectIncusUnixWithContext(ctx, "", nil)
	if err != nil {
		return err
	}

	server, _, err := incusClient.GetServer()
	if err != nil {
		return err
	}

	c := &cluster{client: incusClient.UseProject(projectName)}

	instances := []*incusapi.Instance{}

	for _, name := range ovnControlContainerNames {
		instance, _, err := c.client.GetInstance(name)
		if err != nil {
			return err
		}

		instances = append(instances, instance)
	}

	// Determine the target image alias.
	imageAlias := instances[0].Config["user.ovn.image"]
	if imageAlias == "" {
		imageAlias = ovnDockerImage
	}

	if config["oci_tag"] != "" {
		repository, _, _ := strings.Cut(ovnDockerImage, ":")
		imageAlias = repository + ":" + config["oci_tag"]
	}

	// Get the fingerprint of the current remote OCI image for the local architecture.
	ociRemote, err := incus.ConnectOCI("https://"+ovnDockerHost, nil)
	if err != nil {
		return err
	}

	alias, _, err := ociRemote.GetImageAlias(imageAlias)
	if err != nil {
		if strings.Contains(err.Error(), "manifest unknown") {
			return errors.New("OCI image '" + ovnDockerHost + "/" + imageAlias + "' doesn't exist")
		}

		return err
	}

	// The fingerprint can only be compared for containers on the local architecture.
	current := func(instance *incusapi.Instance) bool {
		return instance.Config["user.ovn.image"] == imageAlias && instance.Config["volatile.base_image"] == alias.Target
	}

	local := func(instance *incusapi.Instance) bool {
		return instance.Architecture == server.Environment.KernelArchitecture
	}

	if !slices.ContainsFunc(instances, local) {
		return errors.New("no OVN container found on the " + server.Environment.KernelArchitecture + " architecture")
	}

	// Nothing to do if those containers were all spawned from the current remote image.
	if !slices.ContainsFunc(instances, func(instance *incusapi.Instance) bool {
		return local(instance) && !current(instance)
	}) {
		return nil
	}

	// Rebuild the outdated containers one at a time.
	for _, instance := range instances {
		if local(instance) && current(instance) {
			continue
		}

		// Losing a container is only safe when all databases are healthy.
		if config["force"] != "true" {
			for _, name := range ovnControlContainerNames {
				err := c.wait(name)
				if err != nil {
					return err
				}
			}
		}

		err := c.rebuild(instance.Name, imageAlias)
		if err != nil {
			return err
		}
	}

	return nil
}

// GetServiceState returns the state of the managed OVN control plane, based on Incus API data.
func GetServiceState(ctx context.Context) (*api.ApplicationIncusStateServicesOVN, error) {
	ret := &api.ApplicationIncusStateServicesOVN{}

	incusClient, err := incus.ConnectIncusUnixWithContext(ctx, "", nil)
	if err != nil {
		return nil, err
	}

	// Without the project, no OVN control plane was ever deployed.
	project, _, err := incusClient.GetProject(projectName)
	if err != nil {
		return ret, nil //nolint:nilerr
	}

	if project.Config["user.ovn.network"] == "" {
		return ret, nil
	}

	incusClient = incusClient.UseProject(projectName)

	// Consider the control plane deployed once the initial container exists.
	instance, _, err := incusClient.GetInstance(ovnControlContainerNames[0])
	if err != nil {
		if incusapi.StatusErrorCheck(err, http.StatusNotFound) {
			return ret, nil
		}

		return nil, err
	}

	ret.Deployed = true

	// Report the OVN version from the container image tag.
	_, version, ok := strings.Cut(instance.Config["user.ovn.image"], ":")
	if ok {
		ret.Version = version
	}

	return ret, nil
}

// deploy creates an OVN server on the given cluster member and returns its address.
func (c *cluster) deploy(target string, name string, network string, ca *pki.Authority, members []string) (string, error) {
	client := c.client.UseTarget(target)

	serverCert, err := ca.Issue(name, true, name)
	if err != nil {
		return "", err
	}

	// Create a storage volume for /etc/ovn/ and /var/lib/ovn/.
	err = client.CreateStoragePoolVolume("local", incusapi.StorageVolumesPost{
		Name: name + "-data",
		Type: "custom",
	})
	if err != nil {
		return "", err
	}

	// Incus finds the member holding the volume, its file API can't be targeted.
	// The certificates must be in place before the container starts. Every server gets
	// a copy of the CA key so that certificates can still be issued after losing some.
	err = c.pushFiles(c.client, name+"-data", map[string][]byte{
		"/etc/ca.crt":     ca.Cert,
		"/etc/ca.key":     ca.Key,
		"/etc/server.crt": serverCert.Cert,
		"/etc/server.key": serverCert.Key,
	})
	if err != nil {
		return "", err
	}

	// Prepare the container's configuration and devices.
	config := map[string]string{
		"boot.autorestart": "true",
		"cluster.evacuate": "stop",
		"user.ovn.image":   ovnDockerImage,
	}

	// The first server creates the cluster, the others join it.
	if len(members) == 0 {
		config["environment.OVN_CLUSTER_BOOTSTRAP"] = "true"
	} else {
		config["environment.OVN_CLUSTER_MEMBERS"] = strings.Join(members, ",")
	}

	devices := map[string]map[string]string{
		"eth0": {
			"type":    "nic",
			"network": network,
		},
		"etc": {
			"type":      "disk",
			"pool":      "local",
			"source":    name + "-data/etc",
			"path":      "/etc/ovn/",
			"dependent": "true",
		},
		"var": {
			"type":      "disk",
			"pool":      "local",
			"source":    name + "-data/var",
			"path":      "/var/lib/ovn/",
			"dependent": "true",
		},
	}

	// Create and start the OVN server. The OCI image is downloaded by the
	// target cluster member itself, so each member gets the image matching
	// its own architecture.
	op, err := client.CreateInstance(incusapi.InstancesPost{
		Name: name,
		InstancePut: incusapi.InstancePut{
			Config:  config,
			Devices: devices,
		},
		Source: incusapi.InstanceSource{
			Type:     "image",
			Protocol: "oci",
			Server:   "https://" + ovnDockerHost,
			Alias:    ovnDockerImage,
		},
		Type:  "container",
		Start: true,
	})
	if err != nil {
		return "", err
	}

	err = op.Wait()
	if err != nil {
		return "", err
	}

	// Wait for the databases to be up.
	err = c.wait(name)
	if err != nil {
		return "", err
	}

	return c.address(name)
}

// pushFiles writes files to a custom storage volume.
func (*cluster) pushFiles(client incus.InstanceServer, volume string, files map[string][]byte) error {
	sftpConn, err := client.GetStoragePoolVolumeFileSFTP("local", "custom", volume)
	if err != nil {
		return err
	}

	defer sftpConn.Close()

	for _, dir := range []string{"/etc", "/var"} {
		err = sftpConn.MkdirAll(dir)
		if err != nil {
			return err
		}
	}

	for path, content := range files {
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

// address returns the address that an OVN server recorded in its databases.
func (c *cluster) address(name string) (string, error) {
	output, err := c.exec(name, nil, "ovsdb-tool", "db-local-address", "/var/lib/ovn/ovnnb_db.db")
	if err != nil {
		return "", err
	}

	// The output looks like "ssl:[ADDRESS]:6643".
	_, address, _ := strings.Cut(strings.TrimSpace(output), ":")

	i := strings.LastIndex(address, ":")
	if i < 0 {
		return "", errors.New("unable to determine the address of " + name)
	}

	return strings.Trim(address[:i], "[]"), nil
}

// connection returns the database connection string for the given port.
func (*cluster) connection(addresses []string, port string) string {
	remotes := make([]string, 0, len(addresses))

	for _, address := range addresses {
		if strings.Contains(address, ":") {
			address = "[" + address + "]"
		}

		remotes = append(remotes, "ssl:"+address+":"+port)
	}

	return strings.Join(remotes, ",")
}

// setMembers gives an OVN server the full list of cluster members.
func (c *cluster) setMembers(name string, addresses []string) error {
	instance, etag, err := c.client.GetInstance(name)
	if err != nil {
		return err
	}

	delete(instance.Config, "environment.OVN_CLUSTER_BOOTSTRAP")

	instance.Config["environment.OVN_CLUSTER_MEMBERS"] = strings.Join(addresses, ",")

	op, err := c.client.UpdateInstance(name, instance.Writable(), etag)
	if err != nil {
		return err
	}

	err = op.Wait()
	if err != nil {
		return err
	}

	// The new environment only applies on restart.
	op, err = c.client.UpdateInstanceState(name, incusapi.InstanceStatePut{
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

	return c.wait(name)
}

// rebuild replaces the root filesystem of an OVN server with the given OCI image.
func (c *cluster) rebuild(name string, imageAlias string) error {
	// Stop the container.
	op, err := c.client.UpdateInstanceState(name, incusapi.InstanceStatePut{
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

	// Rebuild the container's rootfs from the remote OCI image. The download
	// is performed by the container's own cluster member, so the image
	// matches its architecture and Incus handles the caching.
	op, err = c.client.RebuildInstance(name, incusapi.InstanceRebuildPost{
		Source: incusapi.InstanceSource{
			Type:     "image",
			Protocol: "oci",
			Server:   "https://" + ovnDockerHost,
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
	instance, etag, err := c.client.GetInstance(name)
	if err != nil {
		return err
	}

	instance.Config["user.ovn.image"] = imageAlias

	op, err = c.client.UpdateInstance(name, instance.Writable(), etag)
	if err != nil {
		return err
	}

	err = op.Wait()
	if err != nil {
		return err
	}

	// Start the container.
	op, err = c.client.UpdateInstanceState(name, incusapi.InstanceStatePut{
		Action:  "start",
		Timeout: -1,
	}, "")
	if err != nil {
		return err
	}

	err = op.Wait()
	if err != nil {
		return err
	}

	return c.wait(name)
}

// wait blocks until the databases of an OVN server are part of a healthy cluster.
func (c *cluster) wait(name string) error {
	script, err := embeddedScripts.ReadFile("ovn-wait.sh")
	if err != nil {
		return err
	}

	_, err = c.exec(name, bytes.NewReader(script), "sh", "-eu")

	return err
}

// exec runs a command in a container and returns its output.
func (c *cluster) exec(name string, stdin io.Reader, command ...string) (string, error) {
	var stdout bytes.Buffer

	var stderr bytes.Buffer

	dataDone := make(chan bool)

	// The container may still be starting up.
	var op incus.Operation

	var err error

	for range 30 {
		op, err = c.client.ExecInstance(name, incusapi.InstanceExecPost{
			Command:     command,
			WaitForWS:   true,
			Interactive: false,
		}, &incus.InstanceExecArgs{
			Stdin:    stdin,
			Stdout:   &stdout,
			Stderr:   &stderr,
			DataDone: dataDone,
		})
		if err == nil {
			break
		}

		time.Sleep(time.Second)
	}

	if err != nil {
		return "", err
	}

	err = op.Wait()
	if err != nil {
		return "", err
	}

	<-dataDone

	// Check the command's exit code.
	exitCode, ok := op.Get().Metadata["return"].(float64)
	if !ok || exitCode != 0 {
		return "", errors.New("command '" + command[0] + "' failed in container " + name + ": " + strings.TrimSpace(stderr.String()))
	}

	return stdout.String(), nil
}

// getService returns the IncusOS OVN service configuration of a cluster member.
func (c *cluster) getService(member string) (*api.ServiceOVN, error) {
	resp, _, err := c.client.RawQuery("GET", "/os/1.0/services/ovn?target="+member, nil, "")
	if err != nil {
		return nil, err
	} else if resp.StatusCode != http.StatusOK {
		return nil, errors.New("bad response: " + resp.Error)
	}

	ovnService := &api.ServiceOVN{}

	err = json.Unmarshal(resp.Metadata, ovnService)
	if err != nil {
		return nil, err
	}

	return ovnService, nil
}
