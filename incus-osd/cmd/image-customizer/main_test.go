package main

import (
	"archive/tar"
	"bytes"
	"io"
	"testing"

	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v4"

	apicustomizer "github.com/lxc/incus-os/incus-osd/api/customizer"
	apiseed "github.com/lxc/incus-os/incus-osd/api/seed"
)

func TestWriteSeedBird(t *testing.T) {
	t.Parallel()

	birdConfig := "router id 192.0.2.1;\nprotocol device {}\n"

	var buf bytes.Buffer

	size, err := writeSeed(&buf, apicustomizer.ImagesPostSeeds{
		Bird: &apiseed.Bird{Version: "1", Config: birdConfig},
	})
	require.NoError(t, err)
	require.Equal(t, buf.Len(), size)

	tr := tar.NewReader(&buf)

	hdr, err := tr.Next()
	require.NoError(t, err)
	require.Equal(t, "bird.yaml", hdr.Name)

	content, err := io.ReadAll(tr)
	require.NoError(t, err)

	var got apiseed.Bird

	err = yaml.Load(content, &got)
	require.NoError(t, err)
	require.Equal(t, birdConfig, got.Config)

	_, err = tr.Next()
	require.ErrorIs(t, err, io.EOF)
}
