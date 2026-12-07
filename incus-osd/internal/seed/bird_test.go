package seed

import (
	"testing"

	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v4"

	apiseed "github.com/lxc/incus-os/incus-osd/api/seed"
)

func TestGetBird(t *testing.T) {
	t.Parallel()

	var config apiseed.Bird

	err := parseFileContents("testdata.tar", "bird", &config)

	require.NoError(t, err)

	require.Equal(t, "1", config.Version)
	require.Equal(t, "router id 192.0.2.1;\nprotocol device {}\n", config.Config)
}

func TestBirdEVPNSeed(t *testing.T) {
	t.Parallel()

	var config apiseed.Bird

	err := yaml.Load([]byte("version: \"1\"\nconfig: |\n  router id 192.0.2.1;\nevpn:\n  asn: 4200000002\n"), &config)
	require.NoError(t, err)
	require.NotNil(t, config.EVPN)
	require.Equal(t, uint32(4200000002), config.EVPN.ASN)

	config = apiseed.Bird{}

	err = yaml.Load([]byte("version: \"1\"\nconfig: \"\"\n"), &config)
	require.NoError(t, err)
	require.Nil(t, config.EVPN)
}
