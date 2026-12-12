package cli

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"

	cli "github.com/lxc/incus/v7/shared/cmd"
	"github.com/spf13/cobra"

	"github.com/lxc/incus-os/incus-osd/api"
)

// IncusOS debug storage command.
type cmdAdminOSDebugStorage struct {
	os *cmdAdminOS
}

func (c *cmdAdminOSDebugStorage) command() *cobra.Command {
	cmd := &cobra.Command{}
	cmd.Use = cli.Usage("storage")
	cmd.Short = "Debug IncusOS storage"
	cmd.Long = cli.FormatSection("Description", "Debug IncusOS storage")

	// Latency.
	latencyCmd := cmdAdminOSDebugStorageLatency{os: c.os}
	cmd.AddCommand(latencyCmd.command())

	// Trace.
	traceCmd := cmdAdminOSDebugStorageTrace{os: c.os}
	cmd.AddCommand(traceCmd.command())

	// Workaround for subcommand usage errors. See: https://github.com/spf13/cobra/issues/706.
	cmd.Args = cobra.NoArgs
	cmd.Run = func(cmd *cobra.Command, _ []string) { _ = cmd.Usage() }

	return cmd
}

// Latency.
type cmdAdminOSDebugStorageLatency struct {
	os *cmdAdminOS

	flagDuration  int
	flagFormat    string
	flagHistogram bool
}

func (c *cmdAdminOSDebugStorageLatency) command() *cobra.Command {
	cmd := &cobra.Command{}

	cmd.Use = cli.Usage("latency", c.os.remoteUsage()+"<device>")
	cmd.Short = "Measure the latency of a block device"

	cmd.Long = cli.FormatSection("Description", `Measure the latency of a block device

The device is either a name such as "sda" or a path under /dev.
The requests reaching the device are traced for the duration and their latency is reported by type of request.`)
	if c.os.args.SupportsTarget {
		cmd.Flags().StringVar(&c.os.flagTarget, "target", "", "Cluster member name``")
	}

	cmd.Flags().IntVarP(&c.flagDuration, "duration", "t", 10, "Sampling duration in seconds``")
	cmd.Flags().StringVarP(&c.flagFormat, "format", "f", c.os.args.DefaultListFormat, "Format (csv|json|table|yaml|compact|markdown), use suffix \",noheader\" to disable headers and \",header\" to enable it if missing, e.g. csv,header``")
	cmd.Flags().BoolVar(&c.flagHistogram, "histogram", false, "Show the latency histogram rather than the statistics")

	cmd.PreRunE = func(cmd *cobra.Command, _ []string) error {
		return cli.ValidateFlagFormatForListOutput(cmd.Flag("format").Value.String())
	}

	cmd.RunE = c.run

	return cmd
}

func (c *cmdAdminOSDebugStorageLatency) run(cmd *cobra.Command, args []string) error {
	// Quick checks.
	exit, err := cli.CheckArgs(cmd, args, 1, 1)
	if exit {
		return err
	}

	// Parse remote, device paths may themselves include colons.
	remote := ""
	device := args[0]

	if !strings.HasPrefix(device, "/") {
		remote, device = parseRemote(device)
	}

	u, err := url.Parse("/os/1.0/debug/storage/latency")
	if err != nil {
		return err
	}

	values := u.Query()
	values.Set("device", device)
	values.Set("duration", strconv.Itoa(c.flagDuration))

	if c.os.flagTarget != "" {
		values.Set("target", c.os.flagTarget)
	}

	u.RawQuery = values.Encode()

	resp, _, err := doQuery(c.os.args.DoHTTP, remote, "GET", u.String(), nil, nil, "")
	if err != nil {
		return err
	}

	var data api.DebugStorageLatency

	err = resp.MetadataAsStruct(&data)
	if err != nil {
		return err
	}

	// Latencies are in microseconds.
	latency := func(value int) string {
		return fmt.Sprintf("%.3fms", float64(value)/1000)
	}

	if c.flagHistogram {
		header := []string{"UP TO"}
		rows := [][]string{}

		for i, operation := range data.Operations {
			header = append(header, strings.ToUpper(operation.Operation))

			for j, bucket := range operation.Histogram {
				if i == 0 {
					bound := "MORE"
					if bucket.UpTo > 0 {
						bound = latency(bucket.UpTo)
					}

					rows = append(rows, []string{bound})
				}

				rows[j] = append(rows[j], strconv.Itoa(bucket.Count))
			}
		}

		return cli.RenderTable(os.Stdout, c.flagFormat, header, rows, data)
	}

	rows := make([][]string, 0, len(data.Operations))

	for _, operation := range data.Operations {
		rows = append(rows, []string{
			operation.Operation,
			strconv.Itoa(operation.Count),
			latency(operation.Average),
			latency(operation.Minimum),
			latency(operation.P50),
			latency(operation.P95),
			latency(operation.P99),
			latency(operation.Maximum),
		})
	}

	header := []string{"OPERATION", "COUNT", "AVERAGE", "MINIMUM", "P50", "P95", "P99", "MAXIMUM"}

	return cli.RenderTable(os.Stdout, c.flagFormat, header, rows, data)
}

// Trace.
type cmdAdminOSDebugStorageTrace struct {
	os *cmdAdminOS

	flagActions  []string
	flagDuration int
}

func (c *cmdAdminOSDebugStorageTrace) command() *cobra.Command {
	cmd := &cobra.Command{}

	cmd.Use = cli.Usage("trace", c.os.remoteUsage()+"<device>")
	cmd.Short = "Trace the I/O of a block device"

	cmd.Long = cli.FormatSection("Description", `Trace the I/O of a block device

The device is either a name such as "sda" or a path under /dev.
The output uses the blktrace format and actions use its category names, such as "discard" or "write".`)
	if c.os.args.SupportsTarget {
		cmd.Flags().StringVar(&c.os.flagTarget, "target", "", "Cluster member name``")
	}

	cmd.Flags().StringSliceVarP(&c.flagActions, "action", "a", nil, "I/O category to trace, can be used multiple times``")
	cmd.Flags().IntVarP(&c.flagDuration, "duration", "t", 10, "Trace duration in seconds, 0 for unlimited``")

	cmd.RunE = c.run

	return cmd
}

func (c *cmdAdminOSDebugStorageTrace) run(cmd *cobra.Command, args []string) error {
	// Quick checks.
	exit, err := cli.CheckArgs(cmd, args, 1, 1)
	if exit {
		return err
	}

	// Parse remote, device paths may themselves include colons.
	remote := ""
	device := args[0]

	if !strings.HasPrefix(device, "/") {
		remote, device = parseRemote(device)
	}

	u, err := url.Parse("/os/1.0/debug/storage/:trace")
	if err != nil {
		return err
	}

	if c.os.flagTarget != "" {
		values := u.Query()
		values.Set("target", c.os.flagTarget)
		u.RawQuery = values.Encode()
	}

	body, err := json.Marshal(api.DebugStorageTrace{
		Device:   device,
		Actions:  c.flagActions,
		Duration: c.flagDuration,
	})
	if err != nil {
		return err
	}

	_, _, err = doQuery(c.os.args.DoHTTP, remote, "POST", u.String(), string(body), os.Stdout, "")

	return err
}
