package cli

import (
	"fmt"
	"maps"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"

	cli "github.com/lxc/incus/v7/shared/cmd"
	"github.com/spf13/cobra"

	"github.com/lxc/incus-os/incus-osd/api"
)

// Interrupts.
type cmdAdminOSDebugInterrupts struct {
	os *cmdAdminOS

	flagDuration int
	flagFormat   string
	flagPerCPU   bool
}

func (c *cmdAdminOSDebugInterrupts) command() *cobra.Command {
	cmd := &cobra.Command{}
	cmd.Use = cli.Usage("interrupts", c.os.remoteUsage())
	cmd.Short = "Show the interrupt distribution"

	cmd.Long = cli.FormatSection("Description", "Show the device interrupts and the CPUs handling them")
	cmd.Flags().IntVarP(&c.flagDuration, "duration", "t", 0, "Sampling duration in seconds, 0 for the counts since boot``")
	cmd.Flags().StringVarP(&c.flagFormat, "format", "f", c.os.args.DefaultListFormat, "Format (csv|json|table|yaml|compact|markdown), use suffix \",noheader\" to disable headers and \",header\" to enable it if missing, e.g. csv,header``")
	cmd.Flags().BoolVar(&c.flagPerCPU, "per-cpu", false, "Show the totals per CPU rather than per interrupt")

	if c.os.args.SupportsTarget {
		cmd.Flags().StringVar(&c.os.flagTarget, "target", "", "Cluster member name``")
	}

	cmd.PreRunE = func(cmd *cobra.Command, _ []string) error {
		return cli.ValidateFlagFormatForListOutput(cmd.Flag("format").Value.String())
	}

	cmd.RunE = c.run

	return cmd
}

func (c *cmdAdminOSDebugInterrupts) run(cmd *cobra.Command, args []string) error {
	// Quick checks.
	remote, exit, err := c.os.remoteArg(cmd, args)
	if exit {
		return err
	}

	// Prepare the URL.
	u, err := url.Parse("/os/1.0/debug/interrupts")
	if err != nil {
		return err
	}

	values := u.Query()
	if c.os.flagTarget != "" {
		values.Set("target", c.os.flagTarget)
	}

	if c.flagDuration != 0 {
		values.Set("duration", strconv.Itoa(c.flagDuration))
	}

	u.RawQuery = values.Encode()

	// Get the interrupt distribution.
	resp, _, err := doQuery(c.os.args.DoHTTP, remote, "GET", u.String(), nil, nil, "")
	if err != nil {
		return err
	}

	var data api.DebugInterrupts

	err = resp.MetadataAsStruct(&data)
	if err != nil {
		return err
	}

	var total uint64

	for _, cpu := range data.CPUs {
		total += cpu.Count
	}

	share := func(count uint64) string {
		if total == 0 {
			return "0.0%"
		}

		return fmt.Sprintf("%.1f%%", float64(count)*100/float64(total))
	}

	if c.flagPerCPU {
		rows := make([][]string, 0, len(data.CPUs))

		for _, cpu := range data.CPUs {
			rows = append(rows, []string{strconv.Itoa(cpu.ID), strconv.FormatUint(cpu.Count, 10), share(cpu.Count)})
		}

		return cli.RenderTable(os.Stdout, c.flagFormat, []string{"CPU", "COUNT", "SHARE"}, rows, data)
	}

	rows := make([][]string, 0, len(data.Interrupts))

	for _, irq := range data.Interrupts {
		// List the three CPUs which handled the interrupt the most.
		cpus := slices.SortedFunc(maps.Keys(irq.CPUs), func(a int, b int) int {
			if irq.CPUs[a] != irq.CPUs[b] {
				if irq.CPUs[a] > irq.CPUs[b] {
					return -1
				}

				return 1
			}

			return a - b
		})

		busiest := make([]string, 0, 3)

		for _, cpu := range cpus[:min(len(cpus), 3)] {
			busiest = append(busiest, fmt.Sprintf("%d (%.0f%%)", cpu, float64(irq.CPUs[cpu])*100/float64(irq.Count)))
		}

		rows = append(rows, []string{
			strconv.Itoa(irq.ID),
			irq.Chip,
			strings.Join(irq.Devices, ", "),
			irq.Affinity,
			irq.EffectiveAffinity,
			strconv.FormatUint(irq.Count, 10),
			share(irq.Count),
			strings.Join(busiest, ", "),
		})
	}

	header := []string{"IRQ", "CHIP", "DEVICES", "AFFINITY", "EFFECTIVE", "COUNT", "SHARE", "BUSIEST CPUS"}

	return cli.RenderTable(os.Stdout, c.flagFormat, header, rows, data)
}
