package cli

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"slices"
	"sort"
	"strings"

	incusapi "github.com/lxc/incus/v7/shared/api"
	"github.com/lxc/incus/v7/shared/ask"
	cli "github.com/lxc/incus/v7/shared/cmd"
	"github.com/lxc/incus/v7/shared/termios"
	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v4"
)

// Edit.
type cmdGenericEdit struct {
	endpoint    string
	entity      string
	entityShort string

	os *cmdAdminOS
}

func (c *cmdGenericEdit) command() *cobra.Command {
	cmd := &cobra.Command{}

	usage := c.os.remoteUsage()

	cmd.Short = "Edit configuration"

	if c.entity != "" {
		usage += "<" + c.entityShort + ">"
		cmd.Short = "Edit " + c.entity + " configuration"
	}

	cmd.Use = cli.Usage("edit", usage)
	cmd.Long = cli.FormatSection("Description", "Edit "+c.entity+" configuration")

	if c.os.args.SupportsTarget {
		cmd.Flags().StringVar(&c.os.flagTarget, "target", "", "Cluster member name``")
	}

	cmd.RunE = c.run

	return cmd
}

func (c *cmdGenericEdit) run(cmd *cobra.Command, args []string) error {
	// Quick checks.
	minArgs := 0
	if c.entity != "" {
		minArgs = 1
	}

	exit, err := cli.CheckArgs(cmd, args, minArgs, 1)
	if exit {
		return err
	}

	// Parse remote.
	remote := ""
	resource := ""

	if len(args) > 0 {
		remote, resource = parseRemote(args[0])
	}

	if c.entity != "" && resource == "" {
		return errors.New("missing " + c.entity + " name")
	}

	// Use cluster target if specified.
	apiURL := "/os/1.0/" + c.endpoint

	if resource != "" {
		apiURL += "/" + resource
	}

	if c.os.flagTarget != "" {
		apiURL += "?target=" + c.os.flagTarget
	}

	// If stdin isn't a terminal, read text from it
	if !termios.IsTerminal(getStdinFd()) {
		var newdata any

		loader, err := yaml.NewLoader(os.Stdin)
		if err != nil {
			return err
		}

		err = loader.Load(&newdata)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}

		_, _, err = doQuery(c.os.args.DoHTTP, remote, "PUT", apiURL, makeJsonable(newdata), nil, "")

		return err
	}

	// Extract the current value
	resp, _, err := doQuery(c.os.args.DoHTTP, remote, "GET", apiURL, nil, nil, "")
	if err != nil {
		return err
	}

	var rawData any

	err = resp.MetadataAsStruct(&rawData)
	if err != nil {
		return err
	}

	data, err := yaml.Dump(rawData, yaml.WithV2Defaults())
	if err != nil {
		return err
	}

	// Spawn the editor
	content, err := cli.TextEditor("", []byte(string(data)))
	if err != nil {
		return err
	}

	for {
		// Parse the text received from the editor
		var newdata any

		err = yaml.Load(content, &newdata)
		if err == nil {
			_, _, err = doQuery(c.os.args.DoHTTP, remote, "PUT", apiURL, makeJsonable(newdata), nil, "")
		}

		// Respawn the editor
		if err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "Config parsing error: %s\n", err)
			_, _ = fmt.Println("Press enter to open the editor again or ctrl+c to abort change") //nolint:forbidigo

			_, err := os.Stdin.Read(make([]byte, 1))
			if err != nil {
				return err
			}

			content, err = cli.TextEditor("", content)
			if err != nil {
				return err
			}

			continue
		}

		break
	}

	return nil
}

// List.
type cmdGenericList struct {
	os *cmdAdminOS

	endpoint string
	entity   string

	flagFormat string
}

func (c *cmdGenericList) command() *cobra.Command {
	usage := c.os.remoteUsage()

	cmd := &cobra.Command{}
	cmd.Use = cli.Usage("list", usage)
	cmd.Aliases = []string{"ls"}
	cmd.Short = "List " + c.entity
	cmd.Long = cli.FormatSection("Description", "List "+c.entity)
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

func (c *cmdGenericList) run(cmd *cobra.Command, args []string) error {
	// Quick checks.
	remote, exit, err := c.os.remoteArg(cmd, args)
	if exit {
		return err
	}

	// Use cluster target if specified.
	apiURL := "/os/1.0/" + c.endpoint
	if c.os.flagTarget != "" {
		apiURL += "?target=" + c.os.flagTarget
	}

	// Get the list.
	resp, _, err := doQuery(c.os.args.DoHTTP, remote, "GET", apiURL, nil, nil, "")
	if err != nil {
		return err
	}

	entries, err := resp.MetadataAsStringSlice()
	if err != nil {
		return err
	}

	data := [][]string{}
	for _, v := range entries {
		data = append(data, []string{strings.TrimPrefix(v, "/os/1.0/"+c.endpoint+"/")})
	}

	sort.Sort(cli.SortColumnsNaturally(data)) //nolint:revive

	header := []string{
		"NAME",
	}

	return cli.RenderTable(os.Stdout, c.flagFormat, header, data, entries)
}

// Run.
type cmdGenericRun struct {
	action           string
	name             string
	description      string
	endpoint         string
	entity           string
	hasData          bool
	confirm          string
	defaultData      string
	hasFileInput     bool
	hasFileOutput    bool
	showOutput       bool
	extraArgs        []cmdGenericRunArgs
	dataArgs         []string
	dataArgsOptional bool
	dataFunc         func(args []string) (map[string]any, error)

	flagData  string
	flagForce bool

	os *cmdAdminOS
}

type cmdGenericRunArgs struct {
	shortFlag    string
	longFlag     string
	description  string
	defaultValue string

	data string
}

func (c *cmdGenericRun) command() *cobra.Command {
	cmd := &cobra.Command{}

	usage := c.os.remoteUsage()

	if c.entity != "" {
		usage += "<" + c.entity + ">"
	}

	if len(c.dataArgs) > 0 {
		dataUsage := "<" + strings.Join(c.dataArgs, "> <") + ">"
		if c.dataArgsOptional {
			dataUsage = "[" + dataUsage + "]"
		}

		if c.entity == "" {
			usage += dataUsage
		} else {
			usage += " " + dataUsage
		}
	}

	if c.hasFileOutput || c.hasFileInput {
		usage += " <file|->"
	}

	if c.name == "" {
		c.name = c.action
	}

	cmd.Use = cli.Usage(c.name, usage)
	cmd.Short = c.description
	cmd.Long = cli.FormatSection("Description", c.description)

	if c.os.args.SupportsTarget {
		cmd.Flags().StringVar(&c.os.flagTarget, "target", "", "Cluster member name``")
	}

	if c.hasData {
		cmd.Flags().StringVarP(&c.flagData, "data", "d", "", "Command data``")
	}

	if c.confirm != "" {
		cmd.Flags().BoolVar(&c.flagForce, "force", false, "Skip the confirmation prompt")
	}

	for i := range c.extraArgs {
		cmd.Flags().StringVarP(&c.extraArgs[i].data, c.extraArgs[i].longFlag, c.extraArgs[i].shortFlag, c.extraArgs[i].defaultValue, c.extraArgs[i].description)
	}

	cmd.RunE = c.run

	return cmd
}

func (c *cmdGenericRun) run(cmd *cobra.Command, args []string) error {
	// Quick checks.
	minArgs := 0
	maxArgs := 0

	if c.entity != "" {
		minArgs++
	}

	if c.entity != "" || c.os.args.SupportsRemote {
		maxArgs++
	}

	if len(c.dataArgs) > 0 {
		if !c.dataArgsOptional {
			minArgs += len(c.dataArgs)
		}

		maxArgs += len(c.dataArgs)

		// Any remote is part of the first data argument.
		if c.entity == "" && c.os.args.SupportsRemote {
			maxArgs--
		}
	}

	if c.hasFileOutput || c.hasFileInput {
		minArgs++
		maxArgs++
	}

	exit, err := cli.CheckArgs(cmd, args, minArgs, maxArgs)
	if exit {
		return err
	}

	// Parse remote.
	remote := ""
	resource := ""

	if len(args) > 0 {
		remote, resource = parseRemote(args[0])
	}

	if c.entity != "" && resource == "" {
		return errors.New("missing " + c.entity + " name")
	}

	// Ask for confirmation if needed.
	if c.confirm != "" && !c.flagForce {
		asker := ask.NewAsker(bufio.NewReader(os.Stdin))

		confirm, err := asker.AskBool(fmt.Sprintf("Are you sure you want to %s? (yes/no) [default=no]: ", c.confirm), "no")
		if err != nil {
			return err
		}

		if !confirm {
			return nil
		}
	}

	// Use cluster target if specified.
	apiURL, err := url.Parse("/os/1.0/" + c.endpoint)
	if err != nil {
		return err
	}

	if c.entity != "" {
		apiURL = apiURL.JoinPath(url.PathEscape(resource))
	}

	if c.action != "" {
		apiURL = apiURL.JoinPath(":" + url.PathEscape(c.action))
	}

	values := apiURL.Query()
	if c.os.flagTarget != "" {
		values.Set("target", c.os.flagTarget)
	}

	for i := range c.extraArgs {
		if c.extraArgs[i].data != "" {
			values.Set(c.extraArgs[i].longFlag, c.extraArgs[i].data)
		}
	}

	apiURL.RawQuery = values.Encode()

	// Set default data.
	var inData any

	if c.hasData {
		if c.flagData == "" {
			c.flagData = c.defaultData
		}

		if c.flagData != "" {
			inData = c.flagData
		}
	}

	// Build the data from the positional arguments, unless optional ones were left out.
	if c.dataFunc != nil && (!c.dataArgsOptional || len(args) == maxArgs) { //nolint:nestif
		dataValues := slices.Clone(args)
		if c.entity == "" && len(dataValues) > 0 {
			dataValues[0] = resource
		}

		data, err := c.dataFunc(dataValues)
		if err != nil {
			return err
		}

		// Perform a top-level shallow merge of any manually provided data with
		// the results from the data function.
		if inData != "" {
			strInData, ok := inData.(string)
			if ok {
				err := json.Unmarshal([]byte(strInData), &data)
				if err != nil {
					return err
				}
			}
		}

		body, err := json.Marshal(data)
		if err != nil {
			return err
		}

		inData = string(body)
	}

	// Set source file.
	if c.hasFileInput {
		var f *os.File

		path := args[len(args)-1]
		if path == "-" {
			f = os.Stdin
		} else {
			f, err = os.Open(args[len(args)-1])
			if err != nil {
				return err
			}

			defer func() { _ = f.Close() }()
		}

		inData = f
	}

	// Set target file.
	var outData io.Writer

	if c.hasFileOutput {
		var f *os.File

		path := args[len(args)-1]
		if path == "-" {
			f = os.Stdout
		} else {
			_, err := os.Stat(args[len(args)-1])
			if err == nil {
				return errors.New("output file '" + args[len(args)-1] + "' already exists")
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			}

			f, err = os.Create(args[len(args)-1])
			if err != nil {
				return err
			}

			defer func() { _ = f.Close() }()
		}

		outData = f
	}

	// Run the command.
	resp, _, err := doQuery(c.os.args.DoHTTP, remote, "POST", apiURL.String(), inData, outData, "")
	if err != nil {
		return err
	}

	// Show the text returned by the command.
	if c.showOutput && resp != nil {
		var output string

		err = resp.MetadataAsStruct(&output)
		if err != nil {
			return err
		}

		_, _ = fmt.Print(output) //nolint:forbidigo
	}

	return nil
}

// Info.
type cmdGenericInfo struct {
	os *cmdAdminOS

	name        string
	description string
	endpoint    string

	handler func(resp *incusapi.Response) error
}

func (c *cmdGenericInfo) command() *cobra.Command {
	description := "Show details"
	name := "info"

	if c.description != "" {
		description = c.description
	}

	if c.name != "" {
		name = c.name
	}

	cmd := &cobra.Command{}
	cmd.Use = cli.Usage(name, c.os.remoteUsage())
	cmd.Short = description
	cmd.Long = cli.FormatSection("Description", description)

	if c.os.args.SupportsTarget {
		cmd.Flags().StringVar(&c.os.flagTarget, "target", "", "Cluster member name``")
	}

	cmd.RunE = c.run

	return cmd
}

func (c *cmdGenericInfo) run(cmd *cobra.Command, args []string) error {
	remote, exit, err := c.os.remoteArg(cmd, args)
	if exit {
		return err
	}

	apiURL := "/os/1.0/" + c.endpoint
	if c.os.flagTarget != "" {
		apiURL += "?target=" + c.os.flagTarget
	}

	resp, _, err := doQuery(c.os.args.DoHTTP, remote, "GET", apiURL, nil, nil, "")
	if err != nil {
		return err
	}

	return c.handler(resp)
}

// Show.
type cmdGenericShow struct {
	os *cmdAdminOS

	name        string
	description string
	endpoint    string
	entity      string
	entityShort string
	postFunc    func(data json.RawMessage)

	flagFormat string
}

func (c *cmdGenericShow) command() *cobra.Command {
	description := "Show details"
	name := "show"

	usage := c.os.remoteUsage()

	if c.entity != "" {
		description = "Show " + c.entity + " details"
		usage += "<" + c.entityShort + ">"
	}

	if c.description != "" {
		description = c.description
	}

	if c.name != "" {
		name = c.name
	}

	cmd := &cobra.Command{}
	cmd.Use = cli.Usage(name, usage)
	cmd.Short = description
	cmd.Long = cli.FormatSection("Description", description)
	cmd.Flags().StringVarP(&c.flagFormat, "format", "f", "yaml", "Format (json|yaml)")

	if c.os.args.SupportsTarget {
		cmd.Flags().StringVar(&c.os.flagTarget, "target", "", "Cluster member name``")
	}

	cmd.RunE = c.run

	return cmd
}

func (c *cmdGenericShow) run(cmd *cobra.Command, args []string) error {
	// Quick checks.
	minArgs := 0
	maxArgs := 0

	if c.entity != "" {
		minArgs = 1
		maxArgs = 1
	}

	if c.os.args.SupportsRemote {
		maxArgs = 1
	}

	exit, err := cli.CheckArgs(cmd, args, minArgs, maxArgs)
	if exit {
		return err
	}

	if !slices.Contains([]string{"json", "yaml"}, c.flagFormat) {
		return errors.New("unsupported format: " + c.flagFormat)
	}

	// Parse remote.
	remote := ""
	resource := ""

	if len(args) > 0 {
		remote, resource = parseRemote(args[0])
	}

	if c.entity != "" && resource == "" {
		return errors.New("missing " + c.entity + " name")
	}

	// Use cluster target if specified.
	apiURL := "/os/1.0"

	if c.endpoint != "" {
		apiURL += "/" + c.endpoint
	}

	if resource != "" {
		apiURL += "/" + resource
	}

	if c.os.flagTarget != "" {
		apiURL = apiURL + "?target=" + c.os.flagTarget
	}

	resp, _, err := doQuery(c.os.args.DoHTTP, remote, "GET", apiURL, nil, nil, "")
	if err != nil {
		return err
	}

	var rawData any

	err = resp.MetadataAsStruct(&rawData)
	if err != nil {
		return err
	}

	var data []byte

	switch c.flagFormat {
	case "json":
		data, err = json.MarshalIndent(rawData, "", "    ")
		if err != nil {
			return err
		}

		data = append(data, '\n')

	case "yaml":
		data, err = yaml.Dump(rawData, yaml.WithV2Defaults())
		if err != nil {
			return err
		}

	default:
	}

	_, _ = fmt.Printf("%s", data) //nolint:forbidigo

	if c.postFunc != nil {
		c.postFunc(resp.Metadata)
	}

	return nil
}
