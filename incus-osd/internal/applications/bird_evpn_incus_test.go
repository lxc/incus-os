package applications

import (
	"testing"

	incusapi "github.com/lxc/incus/v7/shared/api"
)

func TestIncusEVPNNetworkName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		project string
		name    string
		want    string
	}{
		{"", "blue", "blue"},
		{"default", "blue", "blue"},
		{"tenant", "blue", "tenant.blue"},
	}

	for _, tt := range tests {
		got := incusEVPNNetworkName(incusapi.Network{Name: tt.name, Project: tt.project})
		if got != tt.want {
			t.Errorf("incusEVPNNetworkName(%q, %q) = %q, want %q", tt.project, tt.name, got, tt.want)
		}
	}
}
