package power

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/lxc/incus-os/incus-osd/api"
)

// cpuPath is the sysfs directory holding the per-CPU details.
var cpuPath = "/sys/devices/system/cpu"

// GetDebugInfo returns the CPU idle state use and current frequencies.
// A zero duration reports the idle state use since boot.
func GetDebugInfo(ctx context.Context, duration int) (*api.DebugPower, error) {
	info := &api.DebugPower{Duration: duration}

	info.IdleDriver, _ = readSysfsString(filepath.Join(cpuPath, "cpuidle/current_driver"))
	info.IdleGovernor, _ = readSysfsString(filepath.Join(cpuPath, "cpuidle/current_governor"))

	states, cpus, err := readIdleStates()
	if err != nil {
		return nil, err
	}

	// The counters are since boot.
	elapsed := time.Duration(0)

	uptime, err := os.ReadFile("/proc/uptime")
	if err == nil {
		seconds, _ := strconv.ParseFloat(strings.Fields(string(uptime))[0], 64)
		elapsed = time.Duration(seconds * float64(time.Second))
	}

	if duration > 0 {
		start := time.Now()

		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Duration(duration) * time.Second):
		}

		before := states

		states, cpus, err = readIdleStates()
		if err != nil {
			return nil, err
		}

		elapsed = time.Since(start)

		for i := range states {
			for _, old := range before {
				if old.Name == states[i].Name && old.Entries <= states[i].Entries && old.Time <= states[i].Time {
					states[i].Entries -= old.Entries
					states[i].Time -= old.Time
				}
			}
		}
	}

	if cpus > 0 && elapsed > 0 {
		for i := range states {
			states[i].Share = float64(states[i].Time) * 100 / (float64(elapsed.Microseconds()) * float64(cpus))
		}
	}

	info.CPUs = cpus
	info.IdleStates = states
	info.Frequency = readFrequencies()

	return info, nil
}

// readIdleStates returns the idle state counters summed across CPUs and the number of CPUs covered.
func readIdleStates() ([]api.DebugPowerIdleState, int, error) {
	states := []api.DebugPowerIdleState{}

	cpus, err := filepath.Glob(filepath.Join(cpuPath, "cpu[0-9]*/cpuidle"))
	if err != nil {
		return nil, 0, err
	}

	for _, cpu := range cpus {
		for i := 0; ; i++ {
			statePath := filepath.Join(cpu, "state"+strconv.Itoa(i))

			name, _ := readSysfsString(filepath.Join(statePath, "name"))
			if name == "" {
				break
			}

			// States are matched by name as the list can differ between CPUs.
			index := -1

			for j := range states {
				if states[j].Name == name {
					index = j

					break
				}
			}

			if index < 0 {
				state := api.DebugPowerIdleState{Name: name}
				state.Description, _ = readSysfsString(filepath.Join(statePath, "desc"))

				latency, _ := readSysfsString(filepath.Join(statePath, "latency"))
				state.ExitLatency, _ = strconv.Atoi(latency)

				states = append(states, state)
				index = len(states) - 1
			}

			disabled, _ := readSysfsString(filepath.Join(statePath, "disable"))
			if disabled != "" && disabled != "0" {
				states[index].Disabled = true
			}

			value, _ := readSysfsString(filepath.Join(statePath, "usage"))
			entries, _ := strconv.ParseUint(value, 10, 64)
			states[index].Entries += entries

			value, _ = readSysfsString(filepath.Join(statePath, "time"))
			spent, _ := strconv.ParseUint(value, 10, 64)
			states[index].Time += spent
		}
	}

	return states, len(cpus), nil
}

// readFrequencies returns the lowest, highest and average current CPU frequency, or nil if unavailable.
func readFrequencies() *api.DebugPowerFrequency {
	paths, _ := filepath.Glob(filepath.Join(cpuPath, "cpu[0-9]*/cpufreq/scaling_cur_freq"))

	frequency := &api.DebugPowerFrequency{}
	count := 0
	total := 0

	for _, path := range paths {
		value, _ := readSysfsString(path)

		current, err := strconv.Atoi(value)
		if err != nil {
			continue
		}

		if count == 0 || current < frequency.Minimum {
			frequency.Minimum = current
		}

		frequency.Maximum = max(frequency.Maximum, current)
		total += current
		count++
	}

	if count == 0 {
		return nil
	}

	frequency.Average = total / count

	return frequency
}
