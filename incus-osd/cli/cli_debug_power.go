package cli

import (
	"fmt"
	"net/url"
	"os"
	"strconv"

	cli "github.com/lxc/incus/v7/shared/cmd"
	"github.com/spf13/cobra"

	"github.com/lxc/incus-os/incus-osd/api"
)

// Power.
type cmdAdminOSDebugPower struct {
	os *cmdAdminOS

	flagDuration int
	flagFormat   string
}

func (c *cmdAdminOSDebugPower) command() *cobra.Command {
	cmd := &cobra.Command{}
	cmd.Use = cli.Usage("power", c.os.remoteUsage())
	cmd.Short = "Show the CPU idle state use"

	cmd.Long = cli.FormatSection("Description", "Show the CPU idle states and the time spent in each")
	cmd.Flags().IntVarP(&c.flagDuration, "duration", "t", 0, "Sampling duration in seconds, 0 for the use since boot``")
	cmd.Flags().StringVarP(&c.flagFormat, "format", "f", c.os.args.DefaultListFormat, "Format (csv|json|table|yaml|compact|markdown), use suffix \",noheader\" to disable headers and \",header\" to enable it if missing, e.g. csv,header``")

	if c.os.args.SupportsTarget {
		cmd.Flags().StringVar(&c.os.flagTarget, "target", "", "Cluster member name``")
	}

	cmd.PreRunE = func(cmd *cobra.Command, _ []string) error {
		return cli.ValidateFlagFormatForListOutput(cmd.Flag("format").Value.String())
	}

	cmd.RunE = c.run

	return cmd
}

func (c *cmdAdminOSDebugPower) run(cmd *cobra.Command, args []string) error {
	// Quick checks.
	remote, exit, err := c.os.remoteArg(cmd, args)
	if exit {
		return err
	}

	// Prepare the URL.
	u, err := url.Parse("/os/1.0/debug/power")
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

	// Get the power debug information.
	resp, _, err := doQuery(c.os.args.DoHTTP, remote, "GET", u.String(), nil, nil, "")
	if err != nil {
		return err
	}

	var data api.DebugPower

	err = resp.MetadataAsStruct(&data)
	if err != nil {
		return err
	}

	rows := make([][]string, 0, len(data.IdleStates))

	for _, state := range data.IdleStates {
		enabled := "YES"
		if state.Disabled {
			enabled = "NO"
		}

		rows = append(rows, []string{
			state.Name,
			state.Description,
			strconv.Itoa(state.ExitLatency) + "us",
			enabled,
			strconv.FormatUint(state.Entries, 10),
			fmt.Sprintf("%.1f%%", state.Share),
		})
	}

	header := []string{"STATE", "DESCRIPTION", "EXIT LATENCY", "ENABLED", "ENTRIES", "TIME SHARE"}

	return cli.RenderTable(os.Stdout, c.flagFormat, header, rows, data)
}
