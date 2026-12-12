package storage

import (
	"bufio"
	"context"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lxc/incus-os/incus-osd/api"
)

// latencyOperations lists the request types reported by MeasureLatency.
var latencyOperations = []string{"read", "write", "fua_write", "flush", "discard"}

// latencyBounds lists the upper bounds of the latency histogram in microseconds.
var latencyBounds = []int{50, 100, 200, 500, 1000, 2000, 5000, 10000, 20000, 50000, 100000, 500000}

// latencyEvent is a request being issued to or completed by a block device.
type latencyEvent struct {
	complete  bool
	operation string
	sector    string
	timestamp int64
}

// MeasureLatency traces a block device for the duration and returns the latency of its requests.
func MeasureLatency(ctx context.Context, device string, duration int) (*api.DebugStorageLatency, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Duration(duration)*time.Second)
	defer cancel()

	reader, writer := io.Pipe()
	traceErr := make(chan error, 1)

	go func() {
		err := TraceBlockDevice(ctx, device, []string{"issue", "complete"}, writer)
		_ = writer.CloseWithError(err)

		traceErr <- err
	}()

	samples := collectLatencies(reader)

	err := <-traceErr
	if err != nil {
		return nil, err
	}

	info := &api.DebugStorageLatency{
		Device:     device,
		Duration:   duration,
		Operations: []api.DebugStorageLatencyOperation{},
	}

	for _, operation := range latencyOperations {
		values := samples[operation]
		if len(values) == 0 {
			continue
		}

		info.Operations = append(info.Operations, summarizeLatencies(operation, values))
	}

	return info, nil
}

// collectLatencies pairs the issue and completion events of a block trace and returns the latencies by operation.
func collectLatencies(r io.Reader) map[string][]int {
	samples := map[string][]int{}
	issued := map[string]int64{}
	flushes := []int64{}

	scanner := bufio.NewScanner(r)

	for scanner.Scan() {
		event, ok := parseLatencyEvent(scanner.Text())
		if !ok {
			continue
		}

		// Flushes carry no sector, so get matched in the order they were issued.
		if event.operation == "flush" {
			if !event.complete {
				flushes = append(flushes, event.timestamp)
			} else if len(flushes) > 0 {
				samples["flush"] = append(samples["flush"], int(event.timestamp-flushes[0]))
				flushes = flushes[1:]
			}

			continue
		}

		key := event.operation + " " + event.sector

		if !event.complete {
			issued[key] = event.timestamp

			continue
		}

		start, ok := issued[key]
		if !ok {
			continue
		}

		delete(issued, key)

		samples[event.operation] = append(samples[event.operation], int(event.timestamp-start))
	}

	return samples
}

// parseLatencyEvent extracts a device request from a line of the kernel block tracer.
func parseLatencyEvent(line string) (latencyEvent, bool) {
	event := latencyEvent{}

	// Lines look like "task-123 [000] d..1. 7.088400: 8,0 D WS 1849552 + 16 [task]".
	fields := strings.Fields(line)

	index := -1

	for i, field := range fields {
		if i > 0 && strings.HasSuffix(field, ":") && strings.Contains(field, ".") {
			index = i

			break
		}
	}

	if index < 0 || len(fields) < index+4 {
		return event, false
	}

	seconds, micros, ok := strings.Cut(strings.TrimSuffix(fields[index], ":"), ".")
	if !ok || len(micros) != 6 {
		return event, false
	}

	timestamp, err := strconv.ParseInt(seconds+micros, 10, 64)
	if err != nil {
		return event, false
	}

	event.timestamp = timestamp

	switch fields[index+2] {
	case "D":
	case "C":
		event.complete = true
	default:
		return event, false
	}

	// A leading F is a flush, one following the operation is a forced unit access.
	flags := fields[index+3]

	switch {
	case strings.HasPrefix(flags, "FN"):
		event.operation = "flush"

		return event, true
	case strings.HasPrefix(flags, "WF"), strings.HasPrefix(flags, "FWF"):
		event.operation = "fua_write"
	case strings.HasPrefix(flags, "W"), strings.HasPrefix(flags, "FW"):
		event.operation = "write"
	case strings.HasPrefix(flags, "R"):
		event.operation = "read"
	case strings.HasPrefix(flags, "D"):
		event.operation = "discard"
	default:
		return event, false
	}

	// Requests without a sector range are passthrough commands or duplicate events.
	if len(fields) < index+7 || fields[index+5] != "+" {
		return event, false
	}

	// Paths of a multipath device can carry requests for the same sector.
	event.sector = fields[index+1] + " " + fields[index+4]

	return event, true
}

// summarizeLatencies returns the statistics and histogram of a set of latencies.
func summarizeLatencies(operation string, values []int) api.DebugStorageLatencyOperation {
	slices.Sort(values)

	total := 0
	for _, value := range values {
		total += value
	}

	percentile := func(p int) int {
		return values[min(len(values)-1, len(values)*p/100)]
	}

	summary := api.DebugStorageLatencyOperation{
		Operation: operation,
		Count:     len(values),
		Average:   total / len(values),
		Minimum:   values[0],
		Maximum:   values[len(values)-1],
		P50:       percentile(50),
		P95:       percentile(95),
		P99:       percentile(99),
		Histogram: make([]api.DebugStorageLatencyBucket, len(latencyBounds)+1),
	}

	for i, bound := range latencyBounds {
		summary.Histogram[i].UpTo = bound
	}

	for _, value := range values {
		index, _ := slices.BinarySearch(latencyBounds, value)
		summary.Histogram[index].Count++
	}

	return summary
}
