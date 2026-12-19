package applications

import (
	"context"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestParseBirdProtocols(t *testing.T) {
	t.Parallel()

	data, err := os.ReadFile("testdata/bird-show-protocols-all.txt")
	require.NoError(t, err)

	protocols := parseBirdProtocols(string(data))

	byName := map[string]*birdProtocol{}
	names := make([]string, 0, len(protocols))

	for _, p := range protocols {
		byName[p.name] = p
		names = append(names, p.name)
	}

	require.Equal(t, []string{"device1", "direct1", "p_vm4", "leaf1", "rs1_v4", "leaf1_1"}, names)

	// Device protocol without channels.
	require.Equal(t, "up", byName["device1"].state)
	require.Empty(t, byName["device1"].channels)

	// Direct protocol with two channels.
	require.Len(t, byName["direct1"].channels, 2)
	require.Equal(t, "ipv6", byName["direct1"].channels[1].name)
	require.Equal(t, "UP", byName["direct1"].channels[1].state)
	require.Equal(t, map[string]float64{"imported": 1, "exported": 0, "preferred": 1}, byName["direct1"].channels[1].routes)

	// Pipe channel has routes but no state.
	require.Len(t, byName["p_vm4"].channels, 1)
	require.Empty(t, byName["p_vm4"].channels[0].state)
	require.Equal(t, map[string]float64{"imported": 0, "exported": 0}, byName["p_vm4"].channels[0].routes)

	// Passive BGP template.
	require.Equal(t, "start", byName["leaf1"].state)
	require.Equal(t, "Passive", byName["leaf1"].bgpState)
	require.Equal(t, "DOWN", byName["leaf1"].channels[0].state)

	// Established BGP sessions.
	require.Equal(t, "BGP", byName["rs1_v4"].proto)
	require.Equal(t, "Established", byName["rs1_v4"].bgpState)
	require.Equal(t, "Established", byName["leaf1_1"].bgpState)
	require.Len(t, byName["leaf1_1"].channels, 2)
	require.Equal(t, map[string]float64{"imported": 3, "exported": 1, "preferred": 3}, byName["leaf1_1"].channels[0].routes)
}

func TestBirdMetrics(t *testing.T) {
	t.Parallel()

	data, err := os.ReadFile("testdata/bird-show-protocols-all.txt")
	require.NoError(t, err)

	out := birdMetrics(parseBirdProtocols(string(data)))

	// 6 protocol_up, 3 bgp_established, 7 channel_up (the pipe channel has no state)
	// and 17 routes (3 per active channel, 2 for the pipe, none for the passive template).
	require.Len(t, out, 6+3+7+17)
}

func TestParseBirdProtocolsEmpty(t *testing.T) {
	t.Parallel()

	require.Empty(t, parseBirdProtocols("BIRD 2.20.0 ready.\nAccess restricted\nName       Proto      Table      State  Since         Info\n"))
}

// TestBirdShowProtocolsShared replaces the birdc command, so it can't run in parallel.
func TestBirdShowProtocolsShared(t *testing.T) { //nolint:paralleltest
	var calls atomic.Int32

	release := make(chan struct{})
	started := make(chan struct{})

	orig := birdShowProtocolsCommand

	t.Cleanup(func() { birdShowProtocolsCommand = orig })

	birdShowProtocolsCommand = func(ctx context.Context) (string, error) {
		if calls.Add(1) == 1 {
			close(started)
		}

		<-release

		// The run must not be cancelled by a caller going away.
		return "output", ctx.Err()
	}

	// A caller that goes away while the run is in progress stops waiting.
	canceledCtx, cancel := context.WithCancel(t.Context())
	canceled := make(chan error, 1)

	go func() {
		_, err := birdShowProtocols(canceledCtx)
		canceled <- err
	}()

	<-started

	// Concurrent callers share the run in progress.
	var wg sync.WaitGroup

	results := make(chan string, 10)
	ready := make(chan struct{}, 10)

	for range 10 {
		wg.Go(func() {
			ready <- struct{}{}

			output, err := birdShowProtocols(t.Context())
			if err == nil {
				results <- output
			}
		})
	}

	cancel()
	require.ErrorIs(t, <-canceled, context.Canceled)

	// Give the callers time to join the run before it finishes.
	for range 10 {
		<-ready
	}

	time.Sleep(100 * time.Millisecond)
	close(release)
	wg.Wait()
	close(results)

	n := 0

	for output := range results {
		require.Equal(t, "output", output)

		n++
	}

	require.Equal(t, 10, n)
	require.Equal(t, int32(1), calls.Load())
}
