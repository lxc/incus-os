package cli

import (
	"fmt"
	"net/url"
	"strconv"
	"time"

	cli "github.com/lxc/incus/v7/shared/cmd"
	"github.com/spf13/cobra"
)

// IncusOS debug command.
type cmdAdminOSDebug struct {
	os *cmdAdminOS
}

func (c *cmdAdminOSDebug) command() *cobra.Command {
	cmd := &cobra.Command{}
	cmd.Use = cli.Usage("debug")
	cmd.Short = "Debug IncusOS systems"
	cmd.Long = cli.FormatSection("Description", "Debug IncusOS systems")

	// Interrupts.
	interruptsCmd := cmdAdminOSDebugInterrupts{os: c.os}
	cmd.AddCommand(interruptsCmd.command())

	// Kernel.
	kernelCmd := cmdAdminOSDebugKernel{os: c.os}
	cmd.AddCommand(kernelCmd.command())

	// Log.
	logCmd := cmdAdminOSDebugLog{os: c.os}
	cmd.AddCommand(logCmd.command())

	// LVM.
	lvmCmd := cmdAdminOSDebugLVM{os: c.os}
	cmd.AddCommand(lvmCmd.command())

	// Network.
	networkCmd := cmdAdminOSDebugNetwork{os: c.os}
	cmd.AddCommand(networkCmd.command())

	// Power.
	powerCmd := cmdAdminOSDebugPower{os: c.os}
	cmd.AddCommand(powerCmd.command())

	// Processes.
	processesCmd := cmdAdminOSDebugProcesses{os: c.os}
	cmd.AddCommand(processesCmd.command())

	// Report.
	reportCmd := cmdAdminOSDebugReport{os: c.os}
	cmd.AddCommand(reportCmd.command())

	// Run script.
	runScriptCmd := cmdGenericRun{
		os:           c.os,
		action:       "run-script",
		description:  "Run a signed debug script",
		endpoint:     "debug",
		hasFileInput: true,
		showOutput:   true,
	}
	cmd.AddCommand(runScriptCmd.command())

	// Secure boot.
	secureBootCmd := cmdAdminOSDebugSecureBoot{os: c.os}
	cmd.AddCommand(secureBootCmd.command())

	// Storage.
	storageCmd := cmdAdminOSDebugStorage{os: c.os}
	cmd.AddCommand(storageCmd.command())

	// Workaround for subcommand usage errors. See: https://github.com/spf13/cobra/issues/706.
	cmd.Args = cobra.NoArgs
	cmd.Run = func(cmd *cobra.Command, _ []string) { _ = cmd.Usage() }

	return cmd
}

// Log.
type cmdAdminOSDebugLog struct {
	os *cmdAdminOS

	flagUnit    string
	flagBoot    string
	flagEntries string
	flagSince   string
	flagUntil   string
}

func (c *cmdAdminOSDebugLog) command() *cobra.Command {
	cmd := &cobra.Command{}
	cmd.Use = cli.Usage("log", c.os.remoteUsage())
	cmd.Short = "Get debug log"

	cmd.Long = cli.FormatSection("Description", "Get debug log")
	if c.os.args.SupportsTarget {
		cmd.Flags().StringVar(&c.os.flagTarget, "target", "", "Cluster member name``")
	}

	cmd.Flags().StringVarP(&c.flagUnit, "unit", "u", "", "Unit name``")
	cmd.Flags().StringVarP(&c.flagBoot, "boot", "b", "", "Boot number``")
	cmd.Flags().StringVarP(&c.flagEntries, "entries", "n", "", "Number of entries``")
	cmd.Flags().StringVarP(&c.flagSince, "since", "S", "", "Since date/time``")
	cmd.Flags().StringVarP(&c.flagUntil, "until", "U", "", "Until date/time``")

	cmd.RunE = c.run

	return cmd
}

func (c *cmdAdminOSDebugLog) run(cmd *cobra.Command, args []string) error {
	// Quick checks.
	remote, exit, err := c.os.remoteArg(cmd, args)
	if exit {
		return err
	}

	// Prepare the URL.
	u, err := url.Parse("/os/1.0/debug/log")
	if err != nil {
		return err
	}

	values := u.Query()
	if c.os.flagTarget != "" {
		values.Set("target", c.os.flagTarget)
	}

	if c.flagUnit != "" {
		values.Set("unit", c.flagUnit)
	}

	if c.flagBoot != "" {
		values.Set("boot", c.flagBoot)
	}

	if c.flagEntries != "" {
		values.Set("entries", c.flagEntries)
	}

	if c.flagSince != "" {
		values.Set("since", c.flagSince)
	}

	if c.flagUntil != "" {
		values.Set("until", c.flagUntil)
	}

	u.RawQuery = values.Encode()

	// Get the log.
	resp, _, err := doQuery(c.os.args.DoHTTP, remote, "GET", u.String(), nil, nil, "")
	if err != nil {
		return err
	}

	var data []map[string]any

	err = resp.MetadataAsStruct(&data)
	if err != nil {
		return err
	}

	for _, line := range data {
		// Get and parse the timestamp.
		timeStr, ok := line["__REALTIME_TIMESTAMP"].(string)
		if !ok {
			continue
		}

		timeInt, err := strconv.ParseInt(timeStr, 10, 64)
		if err != nil {
			continue
		}

		ts := time.UnixMicro(timeInt)

		// Get the section identifier.
		section, ok := line["SYSLOG_IDENTIFIER"].(string)
		if !ok {
			continue
		}

		// Get the message itself.
		message, ok := line["MESSAGE"].(string)
		if !ok {
			messageSlice, ok := line["MESSAGE"].([]any)
			if !ok {
				continue
			}

			messageBytes := make([]byte, len(messageSlice))
			for i, b := range messageSlice {
				cFloat, ok := b.(float64)
				if !ok {
					continue
				}

				messageBytes[i] = byte(cFloat)
			}

			message = string(messageBytes)
		}

		_, _ = fmt.Printf("[%s] %s: %s\n", ts.Format(dateLayoutSecond), section, message) //nolint:forbidigo
	}

	return nil
}

// Processes.
type cmdAdminOSDebugProcesses struct {
	os *cmdAdminOS
}

func (c *cmdAdminOSDebugProcesses) command() *cobra.Command {
	cmd := &cobra.Command{}
	cmd.Use = cli.Usage("processes", c.os.remoteUsage())
	cmd.Short = "Get the system processes"

	cmd.Long = cli.FormatSection("Description", "Get the system processes")
	if c.os.args.SupportsTarget {
		cmd.Flags().StringVar(&c.os.flagTarget, "target", "", "Cluster member name``")
	}

	cmd.RunE = c.run

	return cmd
}

func (c *cmdAdminOSDebugProcesses) run(cmd *cobra.Command, args []string) error {
	// Quick checks.
	remote, exit, err := c.os.remoteArg(cmd, args)
	if exit {
		return err
	}

	// Prepare the URL.
	u, err := url.Parse("/os/1.0/debug/processes")
	if err != nil {
		return err
	}

	values := u.Query()
	if c.os.flagTarget != "" {
		values.Set("target", c.os.flagTarget)
	}

	u.RawQuery = values.Encode()

	// Get the log.
	resp, _, err := doQuery(c.os.args.DoHTTP, remote, "GET", u.String(), nil, nil, "")
	if err != nil {
		return err
	}

	var data string

	err = resp.MetadataAsStruct(&data)
	if err != nil {
		return err
	}

	_, err = fmt.Print(data) //nolint:forbidigo
	if err != nil {
		return err
	}

	return nil
}

// IncusOS debug secureboot command.
type cmdAdminOSDebugSecureBoot struct {
	os *cmdAdminOS
}

func (c *cmdAdminOSDebugSecureBoot) command() *cobra.Command {
	cmd := &cobra.Command{}
	cmd.Use = cli.Usage("secureboot")
	cmd.Short = "Debug IncusOS secureboot"
	cmd.Long = cli.FormatSection("Description", "Debug IncusOS secureboot")

	// Event log.
	eventLogCmd := cmdGenericShow{
		os:          c.os,
		endpoint:    "debug/secureboot/event-log",
		name:        "event-log",
		description: "Show the TPM event log",
	}
	cmd.AddCommand(eventLogCmd.command())

	// Update.
	updateCmd := cmdGenericRun{
		os:           c.os,
		action:       "update",
		description:  "Update the secureboot keys",
		endpoint:     "debug/secureboot",
		hasFileInput: true,
	}
	cmd.AddCommand(updateCmd.command())

	// Workaround for subcommand usage errors. See: https://github.com/spf13/cobra/issues/706.
	cmd.Args = cobra.NoArgs
	cmd.Run = func(cmd *cobra.Command, _ []string) { _ = cmd.Usage() }

	return cmd
}
