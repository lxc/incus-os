package kernel

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lxc/incus-os/incus-osd/api"
	"github.com/lxc/incus-os/incus-osd/internal/systemd"
)

// ApplyInterruptBalancing starts or stops the interrupt balancing daemon.
func ApplyInterruptBalancing(ctx context.Context, enabled bool) error {
	if enabled {
		return systemd.StartUnit(ctx, "irqbalance.service")
	}

	if !systemd.IsActive(ctx, "irqbalance.service") {
		return nil
	}

	return systemd.StopUnit(ctx, "irqbalance.service")
}

// GetInterrupts returns the distribution of device interrupts across CPUs.
// A zero duration reports the counts since boot.
func GetInterrupts(ctx context.Context, duration int) (*api.DebugInterrupts, error) {
	cpus, counts, err := readInterruptCounts()
	if err != nil {
		return nil, err
	}

	if duration > 0 {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Duration(duration) * time.Second):
		}

		before := counts

		cpus, counts, err = readInterruptCounts()
		if err != nil {
			return nil, err
		}

		// Interrupts and CPUs that showed up during the sample are counted in full.
		for irq, values := range counts {
			old := before[irq]

			for i := range values {
				if i < len(old) && old[i] <= values[i] {
					values[i] -= old[i]
				}
			}
		}
	}

	info := &api.DebugInterrupts{
		Duration:   duration,
		Balancing:  systemd.IsActive(ctx, "irqbalance.service"),
		CPUs:       make([]api.DebugInterruptsCPU, len(cpus)),
		Interrupts: []api.DebugInterrupt{},
	}

	for i, cpu := range cpus {
		info.CPUs[i].ID = cpu
	}

	for irq, values := range counts {
		// Interrupts without a handler aren't in use.
		devices := readInterruptValue("/sys/kernel/irq", irq, "actions")
		if devices == "" {
			continue
		}

		entry := api.DebugInterrupt{
			ID:                irq,
			Chip:              readInterruptValue("/sys/kernel/irq", irq, "chip_name"),
			Devices:           strings.Split(devices, ","),
			Affinity:          readInterruptValue("/proc/irq", irq, "smp_affinity_list"),
			EffectiveAffinity: readInterruptValue("/proc/irq", irq, "effective_affinity_list"),
			NUMANode:          -1,
			CPUs:              map[int]uint64{},
		}

		node, err := strconv.Atoi(readInterruptValue("/proc/irq", irq, "node"))
		if err == nil {
			entry.NUMANode = node
		}

		for i, value := range values {
			if i >= len(cpus) || value == 0 {
				continue
			}

			entry.Count += value
			entry.CPUs[cpus[i]] = value
			info.CPUs[i].Count += value
		}

		info.Interrupts = append(info.Interrupts, entry)
	}

	slices.SortFunc(info.Interrupts, func(a api.DebugInterrupt, b api.DebugInterrupt) int {
		return a.ID - b.ID
	})

	return info, nil
}

// readInterruptValue returns the trimmed content of a per-interrupt kernel file.
func readInterruptValue(root string, irq int, name string) string {
	value, err := os.ReadFile(filepath.Join(root, strconv.Itoa(irq), name))
	if err != nil {
		return ""
	}

	return strings.TrimSpace(string(value))
}

// readInterruptCounts returns the online CPUs and the per-CPU counts of each numbered interrupt.
func readInterruptCounts() ([]int, map[int][]uint64, error) {
	data, err := os.ReadFile("/proc/interrupts")
	if err != nil {
		return nil, nil, err
	}

	lines := strings.Split(string(data), "\n")

	// The header lists the online CPUs.
	cpus := []int{}

	for field := range strings.FieldsSeq(lines[0]) {
		cpu, err := strconv.Atoi(strings.TrimPrefix(field, "CPU"))
		if err != nil {
			return nil, nil, errors.New("unexpected /proc/interrupts header")
		}

		cpus = append(cpus, cpu)
	}

	counts := map[int][]uint64{}

	for _, line := range lines[1:] {
		fields := strings.Fields(line)
		if len(fields) < len(cpus)+1 {
			continue
		}

		// Named rows are architecture interrupts which can't be moved.
		irq, err := strconv.Atoi(strings.TrimSuffix(fields[0], ":"))
		if err != nil {
			continue
		}

		values := make([]uint64, len(cpus))

		for i := range cpus {
			values[i], err = strconv.ParseUint(fields[i+1], 10, 64)
			if err != nil {
				return nil, nil, err
			}
		}

		counts[irq] = values
	}

	return cpus, counts, nil
}
