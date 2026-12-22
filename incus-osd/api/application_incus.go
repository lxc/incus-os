package api

// ApplicationIncusConfigLXCFS represents the LXCFS configuration options for the Incus application.
type ApplicationIncusConfigLXCFS struct {
	CPUShares   bool `json:"cpu_shares"   yaml:"cpu_shares"`
	LoadAverage bool `json:"load_average" yaml:"load_average"`
}

// ApplicationIncusConfigLogging represents the logging configuration options for the Incus application.
type ApplicationIncusConfigLogging struct {
	Debug   bool `json:"debug"   yaml:"debug"`
	Verbose bool `json:"verbose" yaml:"verbose"`
}

// ApplicationIncusConfig represents additional configuration for the Incus application.
type ApplicationIncusConfig struct {
	ApplicationConfig

	Logging ApplicationIncusConfigLogging `json:"logging" yaml:"logging"`
	LXCFS   ApplicationIncusConfigLXCFS   `json:"lxcfs"   yaml:"lxcfs"`
}

// ApplicationIncusState represents the state of the Incus application.
type ApplicationIncusState struct {
	ApplicationState

	Services ApplicationIncusStateServices `incusos:"-" json:"services" yaml:"services"`
}

// ApplicationIncusStateServices represents the state of the services managed through the Incus application.
type ApplicationIncusStateServices struct {
	Ceph         ApplicationIncusStateServicesCeph         `json:"ceph"          yaml:"ceph"`
	OVN          ApplicationIncusStateServicesOVN          `json:"ovn"           yaml:"ovn"`
	ReverseProxy ApplicationIncusStateServicesReverseProxy `json:"reverse_proxy" yaml:"reverse_proxy"`
	SSO          ApplicationIncusStateServicesSSO          `json:"sso"           yaml:"sso"`
}

// ApplicationIncusStateServicesCeph represents the state of a managed Ceph cluster.
type ApplicationIncusStateServicesCeph struct {
	Deployed bool                                   `json:"deployed"          yaml:"deployed"`
	Version  string                                 `json:"version,omitempty" yaml:"version,omitempty"`
	FSID     string                                 `json:"fsid,omitempty"    yaml:"fsid,omitempty"`
	OSDs     []ApplicationIncusStateServicesCephOSD `json:"osds,omitempty"    yaml:"osds,omitempty"`
}

// ApplicationIncusStateServicesCephOSD represents a single OSD of a managed Ceph cluster.
type ApplicationIncusStateServicesCephOSD struct {
	Host   string `json:"host"   yaml:"host"`
	Device string `json:"device" yaml:"device"`
}

// ApplicationIncusStateServicesOVN represents the state of a managed OVN control plane.
type ApplicationIncusStateServicesOVN struct {
	Deployed bool   `json:"deployed"          yaml:"deployed"`
	Version  string `json:"version,omitempty" yaml:"version,omitempty"`
}

// ApplicationIncusStateServicesReverseProxy represents the state of a managed reverse proxy.
type ApplicationIncusStateServicesReverseProxy struct {
	Deployed bool   `json:"deployed"          yaml:"deployed"`
	Version  string `json:"version,omitempty" yaml:"version,omitempty"`
	Domain   string `json:"domain,omitempty"  yaml:"domain,omitempty"`
	URL      string `json:"url,omitempty"     yaml:"url,omitempty"`
}

// ApplicationIncusStateServicesSSO represents the state of a managed single sign-on service.
type ApplicationIncusStateServicesSSO struct {
	Deployed             bool   `json:"deployed"                         yaml:"deployed"`
	Version              string `json:"version,omitempty"                yaml:"version,omitempty"`
	URL                  string `json:"url,omitempty"                    yaml:"url,omitempty"`
	AdminEmail           string `json:"admin_email,omitempty"            yaml:"admin_email,omitempty"`
	AdminInitialPassword string `json:"admin_initial_password,omitempty" yaml:"admin_initial_password,omitempty"`
}

// ApplicationIncus represents the state and configuration of the Incus application.
type ApplicationIncus struct {
	State ApplicationIncusState `json:"state" yaml:"state"`

	Config ApplicationIncusConfig `json:"config" yaml:"config"`
}
