package applications

import (
	"bufio"
	"context"
	"errors"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/lxc/incus/v7/shared/subprocess"
	"github.com/prometheus/client_golang/prometheus"
	"golang.org/x/sync/singleflight"
)

// birdMetricsPrefix matches the "incusos_" prefix of the metrics package, which imports this one.
const birdMetricsPrefix = "incusos_bird_"

var (
	descBirdProtocolUp = prometheus.NewDesc(
		birdMetricsPrefix+"protocol_up",
		"Whether a BIRD protocol is up (1) or not (0).",
		[]string{"name", "proto"}, nil,
	)

	descBirdBGPEstablished = prometheus.NewDesc(
		birdMetricsPrefix+"bgp_established",
		"Whether a BIRD BGP session is established (1) or not (0).",
		[]string{"name"}, nil,
	)

	descBirdChannelUp = prometheus.NewDesc(
		birdMetricsPrefix+"channel_up",
		"Whether a BIRD protocol channel is up (1) or not (0).",
		[]string{"name", "proto", "channel"}, nil,
	)

	descBirdChannelRoutes = prometheus.NewDesc(
		birdMetricsPrefix+"channel_routes",
		"Number of routes in a BIRD protocol channel, by type (imported, exported, preferred).",
		[]string{"name", "proto", "channel", "type"}, nil,
	)
)

// birdCommandTimeout limits how long a birdc command for metrics may run.
const birdCommandTimeout = 5 * time.Second

var (
	// birdProtocolsRuns shares a "birdc show protocols all" run between concurrent scrapes.
	birdProtocolsRuns singleflight.Group

	// birdShowProtocolsCommand runs "birdc show protocols all", replaced in tests.
	birdShowProtocolsCommand = func(ctx context.Context) (string, error) {
		return subprocess.RunCommandContext(ctx, "birdc", "-r", "-s", birdSocketPath, "show", "protocols", "all")
	}
)

type birdChannel struct {
	name   string
	state  string
	routes map[string]float64
}

type birdProtocol struct {
	name     string
	proto    string
	state    string
	bgpState string
	channels []*birdChannel
}

// Metrics returns the BIRD protocol and channel metrics.
func (*bird) Metrics(ctx context.Context) ([]prometheus.Metric, error) {
	// BIRD only runs once it has a configuration, report nothing until then.
	_, err := os.Stat(birdSocketPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}

	output, err := birdShowProtocols(ctx)
	if err != nil {
		return nil, err
	}

	return birdMetrics(parseBirdProtocols(output)), nil
}

// birdShowProtocols returns the output of "birdc show protocols all". Concurrent callers share a
// single run, as BIRD handles its control socket commands one at a time anyway.
func birdShowProtocols(ctx context.Context) (string, error) {
	ch := birdProtocolsRuns.DoChan("protocols", func() (any, error) {
		// Not tied to a single scrape, so that a client going away doesn't fail the others.
		runCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), birdCommandTimeout)
		defer cancel()

		return birdShowProtocolsCommand(runCtx)
	})

	select {
	case res := <-ch:
		if res.Err != nil {
			return "", res.Err
		}

		output, ok := res.Val.(string)
		if !ok {
			return "", errors.New("unexpected birdc result")
		}

		return output, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// parseBirdProtocols parses the output of "birdc show protocols all".
func parseBirdProtocols(output string) []*birdProtocol {
	protocols := []*birdProtocol{}

	var (
		protocol *birdProtocol
		channel  *birdChannel
	)

	scanner := bufio.NewScanner(strings.NewReader(output))
	for scanner.Scan() {
		line := scanner.Text()
		if strings.TrimSpace(line) == "" {
			continue
		}

		// Protocol header lines are not indented.
		if !strings.HasPrefix(line, " ") {
			fields := strings.Fields(line)
			if len(fields) < 4 || fields[0] == "Name" || fields[0] == "BIRD" || fields[0] == "Access" {
				protocol = nil

				continue
			}

			protocol = &birdProtocol{name: fields[0], proto: fields[1], state: fields[3]}
			protocols = append(protocols, protocol)
			channel = nil

			continue
		}

		if protocol == nil {
			continue
		}

		key, value, found := strings.Cut(strings.TrimSpace(line), ":")
		value = strings.TrimSpace(value)

		switch {
		case strings.HasPrefix(strings.TrimSpace(line), "Channel "):
			channel = &birdChannel{
				name:   strings.TrimPrefix(strings.TrimSpace(line), "Channel "),
				routes: map[string]float64{},
			}
			protocol.channels = append(protocol.channels, channel)

		case !found:
			continue

		case key == "BGP state":
			protocol.bgpState = value

		case key == "State" && channel != nil:
			channel.state = value

		case key == "Routes" && channel != nil:
			// For example "3 imported, 1 exported, 3 preferred".
			for part := range strings.SplitSeq(value, ",") {
				count, kind, ok := strings.Cut(strings.TrimSpace(part), " ")
				if !ok {
					continue
				}

				n, err := strconv.ParseFloat(count, 64)
				if err != nil {
					continue
				}

				channel.routes[kind] = n
			}

		default:
		}
	}

	return protocols
}

// birdMetrics converts the parsed protocols into metrics.
func birdMetrics(protocols []*birdProtocol) []prometheus.Metric {
	out := []prometheus.Metric{}

	for _, p := range protocols {
		out = append(out, prometheus.MustNewConstMetric(descBirdProtocolUp, prometheus.GaugeValue, birdBoolToFloat(p.state == "up"), p.name, p.proto))

		if p.proto == "BGP" {
			out = append(out, prometheus.MustNewConstMetric(descBirdBGPEstablished, prometheus.GaugeValue, birdBoolToFloat(p.bgpState == "Established"), p.name))
		}

		for _, c := range p.channels {
			// Pipe channels have no state line, only import/export states.
			if c.state != "" {
				out = append(out, prometheus.MustNewConstMetric(descBirdChannelUp, prometheus.GaugeValue, birdBoolToFloat(c.state == "UP"), p.name, p.proto, c.name))
			}

			for kind, n := range c.routes {
				out = append(out, prometheus.MustNewConstMetric(descBirdChannelRoutes, prometheus.GaugeValue, n, p.name, p.proto, c.name, kind))
			}
		}
	}

	return out
}

// birdBoolToFloat returns 1 for true and 0 for false.
func birdBoolToFloat(b bool) float64 {
	if b {
		return 1
	}

	return 0
}
