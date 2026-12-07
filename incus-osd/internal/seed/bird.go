package seed

import (
	"context"

	apiseed "github.com/lxc/incus-os/incus-osd/api/seed"
)

// GetBird extracts the BIRD configuration from the seed data.
func GetBird(_ context.Context) (*apiseed.Bird, error) {
	var config apiseed.Bird

	err := parseFileContents(getSeedPath(), "bird", &config)
	if err != nil {
		return nil, err
	}

	return &config, nil
}
