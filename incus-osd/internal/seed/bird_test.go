package seed

import (
	"testing"

	"github.com/stretchr/testify/require"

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
