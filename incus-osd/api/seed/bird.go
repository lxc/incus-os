package seed

import (
	"github.com/lxc/incus-os/incus-osd/api"
)

// Bird represents the BIRD seed file.
type Bird struct {
	Version string `json:"version" yaml:"version"`

	// Raw bird.conf contents, validated with "bird -p" and applied on first start.
	Config string `json:"config" yaml:"config"`

	// BGP EVPN settings, applied together with the configuration.
	EVPN *api.ApplicationBirdEVPN `json:"evpn,omitempty" yaml:"evpn,omitempty"`
}
