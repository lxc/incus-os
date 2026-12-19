package applications

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lxc/incus-os/incus-osd/api"
)

// testBirdGenerator returns a generator for tests. It is active when the raw configuration contains "active",
// and fails when it contains "fail".
func testBirdGenerator() birdGenerator {
	return birdGenerator{
		name:          "test",
		preludeHeader: "# ---- test prelude ----\n",
		preludeEnd:    "# ---- end of test prelude ----\n",
		header:        "# ---- test ----\n",
		active: func(cfg *api.ApplicationBirdConfig) bool {
			return cfg.Config == "" || cfg.Config == "active\n" || cfg.Config == "fail\n"
		},
		check: func(_ context.Context, _ *api.SystemNetworkConfig, cfg *api.ApplicationBirdConfig) error {
			if cfg.Config == "fail\n" {
				return errors.New("bad settings")
			}

			return nil
		},
		generate: func(_ context.Context, _ *api.SystemNetworkConfig, cfg *api.ApplicationBirdConfig) (birdGeneratedPart, error) {
			if cfg.Config == "fail\n" {
				return birdGeneratedPart{}, errors.New("doesn't fit")
			}

			return birdGeneratedPart{
				prelude:  "# ---- test prelude ----\ntemplate bgp t { }\n# ---- end of test prelude ----\n",
				config:   "# ---- test ----\nprotocol static s { ipv4; }\n",
				routerID: "10.0.0.1",
				minimal:  "protocol direct { ipv4; }\n",
			}, nil
		},
		restart: func(oldCfg string, newCfg string) []string {
			if oldCfg != newCfg {
				return []string{"s"}
			}

			return nil
		},
	}
}

func TestBirdCombineConfig(t *testing.T) {
	t.Parallel()

	part := birdGeneratedPart{prelude: "P\n", config: "G\n", routerID: "10.0.0.1", minimal: "protocol direct { ipv4; }\n"}

	// Without parts, or with parts that add nothing, the raw configuration stays as it is.
	require.Equal(t, "raw\n", birdCombineConfig("raw\n", nil))
	require.Equal(t, "raw\n", birdCombineConfig("raw\n", []birdGeneratedPart{{prelude: "P\n", routerID: "10.0.0.1"}}))
	require.Empty(t, birdCombineConfig("", nil))

	// The prelude goes before the raw configuration, the config after it.
	require.Equal(t, "P\n\nraw\n\nG\n", birdCombineConfig("raw\n\n", []birdGeneratedPart{part}))

	// Two parts keep their order.
	require.Equal(t, "P\nQ\n\nraw\n\nG\n\nH\n", birdCombineConfig("raw", []birdGeneratedPart{part, {prelude: "Q\n", config: "H\n"}}))

	// An empty raw configuration becomes a minimal one, with the router ID of the first part.
	require.Equal(t, "P\n\n"+birdMinimalHeader+"router id 10.0.0.1;\nprotocol device { }\nprotocol direct { ipv4; }\n\nG\n",
		birdCombineConfig(" \n", []birdGeneratedPart{part}))

	// Without a router ID, BIRD picks one.
	require.Equal(t, "\n"+birdMinimalHeader+"protocol device { }\n\nG\n", birdCombineConfig("", []birdGeneratedPart{{config: "G\n"}}))
}

func TestBirdRawConfig(t *testing.T) {
	t.Parallel()

	generators := []birdGenerator{testBirdGenerator()}

	// A configuration without generated parts stays as it is, also without generators.
	require.Equal(t, "router id 1.2.3.4;", birdRawConfig(generators, "router id 1.2.3.4;"))
	require.Equal(t, "a\n# ---- test ----\n", birdRawConfig(nil, "a\n# ---- test ----\n"))
	require.Empty(t, birdRawConfig(generators, ""))

	// The generated parts go, the raw configuration comes back.
	cfg, err := birdConfigFor(t.Context(), generators, nil, &api.ApplicationBirdConfig{Config: "active\n"})
	require.NoError(t, err)
	require.Contains(t, cfg, "template bgp t")
	require.Equal(t, "active\n", birdRawConfig(generators, cfg))

	// A generated minimal configuration means no raw configuration.
	cfg, err = birdConfigFor(t.Context(), generators, nil, &api.ApplicationBirdConfig{})
	require.NoError(t, err)
	require.Contains(t, cfg, birdMinimalHeader)
	require.Empty(t, birdRawConfig(generators, cfg))
}

func TestBirdConfigFor(t *testing.T) {
	t.Parallel()

	generators := []birdGenerator{testBirdGenerator()}

	// An inactive generator adds nothing.
	cfg, err := birdConfigFor(t.Context(), generators, nil, &api.ApplicationBirdConfig{Config: "router id 1.2.3.4;\n"})
	require.NoError(t, err)
	require.Equal(t, "router id 1.2.3.4;\n", cfg)
	require.False(t, birdGeneratorsActive(generators, &api.ApplicationBirdConfig{Config: "router id 1.2.3.4;\n"}))

	// Without generators, the raw configuration is the full one.
	cfg, err = birdConfigFor(t.Context(), nil, nil, &api.ApplicationBirdConfig{Config: "active\n"})
	require.NoError(t, err)
	require.Equal(t, "active\n", cfg)

	// A generator error is returned.
	_, err = birdConfigFor(t.Context(), generators, nil, &api.ApplicationBirdConfig{Config: "fail\n"})
	require.EqualError(t, err, "doesn't fit")
}

func TestCheckBirdGenerated(t *testing.T) {
	t.Parallel()

	generators := []birdGenerator{testBirdGenerator()}

	require.NoError(t, checkBirdGenerated(t.Context(), generators, nil, &api.ApplicationBirdConfig{Config: "active\n"}))
	require.EqualError(t, checkBirdGenerated(t.Context(), generators, nil, &api.ApplicationBirdConfig{Config: "fail\n"}), "bad settings")

	// Inactive generators and generators without a check are skipped.
	require.NoError(t, checkBirdGenerated(t.Context(), generators, nil, &api.ApplicationBirdConfig{Config: "other\n"}))

	noCheck := testBirdGenerator()
	noCheck.check = nil
	require.NoError(t, checkBirdGenerated(t.Context(), []birdGenerator{noCheck}, nil, &api.ApplicationBirdConfig{Config: "fail\n"}))
}

func TestBirdRestartProtocols(t *testing.T) {
	t.Parallel()

	generators := []birdGenerator{testBirdGenerator()}

	require.Equal(t, []string{"s"}, birdRestartProtocols(generators, "a", "b"))
	require.Empty(t, birdRestartProtocols(generators, "a", "a"))

	noRestart := testBirdGenerator()
	noRestart.restart = nil
	require.Empty(t, birdRestartProtocols([]birdGenerator{noRestart}, "a", "b"))
}

func TestBirdConfigLenient(t *testing.T) {
	t.Parallel()

	generators := []birdGenerator{testBirdGenerator()}

	// A working generator gives the same configuration as birdConfigFor.
	cfg, err := birdConfigFor(t.Context(), generators, nil, &api.ApplicationBirdConfig{Config: "active\n"})
	require.NoError(t, err)
	require.Equal(t, cfg, birdConfigLenient(t.Context(), generators, nil, &api.ApplicationBirdConfig{Config: "active\n"}))

	// A failing generator is left out, the raw configuration stays.
	require.Equal(t, "fail\n", birdConfigLenient(t.Context(), generators, nil, &api.ApplicationBirdConfig{Config: "fail\n"}))

	// A failing generator with a second, working one: only the working part is generated.
	working := testBirdGenerator()
	working.active = func(*api.ApplicationBirdConfig) bool { return true }
	working.generate = func(context.Context, *api.SystemNetworkConfig, *api.ApplicationBirdConfig) (birdGeneratedPart, error) {
		return birdGeneratedPart{config: "G\n"}, nil
	}

	require.Equal(t, "\nfail\n\nG\n", birdConfigLenient(t.Context(), []birdGenerator{testBirdGenerator(), working}, nil, &api.ApplicationBirdConfig{Config: "fail\n"}))
}
