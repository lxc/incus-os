package main

import (
	"archive/tar"
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLoadSeed(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		files [][2]string
		err   string
	}{
		{"valid", [][2]string{{"./", ""}, {"./install.yaml", "force_install: true\n"}, {"network.json", "{}"}}, ""},
		{"empty install", [][2]string{{"install.json", ""}}, ""},
		{"unknown field", [][2]string{{"install.json", `{"bad": true}`}}, "has an invalid 'install.json'"},
		{"unknown file", [][2]string{{"instal.yaml", "force_install: true\n"}}, "contains unsupported file 'instal.yaml'"},
		{"duplicate", [][2]string{{"install.json", "{}"}, {"install.yaml", "{}"}}, "contains more than one 'install' file"},
		{"nested", [][2]string{{"seed/install.json", "{}"}}, "must only contain top-level files"},
		{"no seed file", [][2]string{}, "doesn't contain any seed file"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var buf bytes.Buffer

			tw := tar.NewWriter(&buf)

			for _, file := range tt.files {
				hdr := &tar.Header{Name: file[0], Mode: 0o644, Size: int64(len(file[1])), Typeflag: tar.TypeReg}
				if file[0] == "./" {
					hdr.Typeflag = tar.TypeDir
				}

				require.NoError(t, tw.WriteHeader(hdr))

				_, err := tw.Write([]byte(file[1]))
				require.NoError(t, err)
			}

			require.NoError(t, tw.Close())

			filename := filepath.Join(t.TempDir(), "seed.tar")
			require.NoError(t, os.WriteFile(filename, buf.Bytes(), 0o600))

			data, err := loadSeed(filename)
			if tt.err != "" {
				require.ErrorContains(t, err, tt.err)

				return
			}

			require.NoError(t, err)
			require.Equal(t, buf.Bytes(), data)
		})
	}
}
