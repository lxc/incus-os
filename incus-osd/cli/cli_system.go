package cli

import (
	"encoding/json"
	"fmt"
	"os"

	cli "github.com/lxc/incus/v7/shared/cmd"
	"github.com/spf13/cobra"

	"github.com/lxc/incus-os/incus-osd/api"
)

// IncusOS system command.
type cmdAdminOSSystem struct {
	os *cmdAdminOS
}

//nolint:revive
func (c *cmdAdminOSSystem) command() *cobra.Command {
	cmd := &cobra.Command{}
	cmd.Use = cli.Usage("system")
	cmd.Short = "Manage IncusOS system details"
	cmd.Long = cli.FormatSection("Description", "Manage IncusOS system details")

	// Backup.
	backupCmd := cmdGenericRun{
		os:            c.os,
		action:        "backup",
		description:   "Backup the system",
		endpoint:      "system",
		hasData:       true,
		defaultData:   "{}",
		hasFileOutput: true,
	}
	cmd.AddCommand(backupCmd.command())

	// Factory reset.
	factoryResetCmd := cmdGenericRun{
		os:          c.os,
		action:      "factory-reset",
		description: "Factory reset the system",
		endpoint:    "system",
		hasData:     true,
		defaultData: "{}",
		confirm:     "factory-reset the system",
	}
	cmd.AddCommand(factoryResetCmd.command())

	// Power off.
	poweroffCmd := cmdGenericRun{
		os:          c.os,
		action:      "poweroff",
		description: "Power off the system",
		endpoint:    "system",
		hasData:     true,
		confirm:     "power off the system",
	}
	cmd.AddCommand(poweroffCmd.command())

	// Reboot.
	rebootCmd := cmdGenericRun{
		os:          c.os,
		action:      "reboot",
		description: "Reboot the system",
		endpoint:    "system",
		hasData:     true,
		confirm:     "reboot the system",
	}
	cmd.AddCommand(rebootCmd.command())

	// Restore.
	restoreCmd := cmdGenericRun{
		os:           c.os,
		action:       "restore",
		description:  "Restore a system backup",
		endpoint:     "system",
		hasFileInput: true,
		confirm:      "restore the system state to provided backup",
		extraArgs: []cmdGenericRunArgs{
			{
				shortFlag:   "s",
				longFlag:    "skip",
				description: "Comma-separated list of items to skip",
			},
		},
	}
	cmd.AddCommand(restoreCmd.command())

	// Suspend.
	suspendCmd := cmdGenericRun{
		os:          c.os,
		action:      "suspend",
		description: "Suspend the system",
		endpoint:    "system",
		confirm:     "suspend the system",
	}
	cmd.AddCommand(suspendCmd.command())

	// Add sub-commands.
	type subCommand struct {
		name          string
		description   string
		isWritable    bool
		extraCommands func() []*cobra.Command
		info          func(os *cmdAdminOS, endpoint string, description string) *cobra.Command
	}

	subCommands := []subCommand{
		{
			name:        "fallback-listener",
			description: "System fallback HTTPS listener configuration",
			isWritable:  true,
		},
		{
			name:        "kernel",
			description: "System kernel configuration",
			isWritable:  true,
			info:        systemInfoKernelCommand,
		},
		{
			name:        "logging",
			description: "System logging",
			isWritable:  true,
		},
		{
			name:        "network",
			description: "Network configuration",
			isWritable:  true,
			info:        systemInfoNetworkCommand,
			extraCommands: func() []*cobra.Command {
				// Confirm new network configuration.
				networkConfirmCmd := cmdGenericRun{
					os:          c.os,
					action:      "confirm",
					description: "Confirm the new network configuration",
					endpoint:    "system/network",
				}

				// Flush DNS cache.
				flushDNSCmd := cmdGenericRun{
					os:          c.os,
					action:      "flush-dns",
					description: "Flush the DNS cache",
					endpoint:    "system/network",
				}

				// Set a link up or down.
				linkStateCmd := cmdGenericRun{
					os:          c.os,
					action:      "link-state",
					description: "Set the device backing an interface or bond member up or down",
					endpoint:    "system/network",
					dataArgs:    []string{"name", "up|down"},
					dataFunc: func(args []string) (any, error) {
						return api.SystemNetworkLink{Name: args[0], State: args[1]}, nil
					},
				}

				return []*cobra.Command{networkConfirmCmd.command(), flushDNSCmd.command(), linkStateCmd.command()}
			},
		},
		{
			name:        "power",
			description: "Power management",
			isWritable:  true,
		},
		{
			name:        "provider",
			description: "Image and management provider",
			isWritable:  true,
		},
		{
			name:        "resources",
			description: "System resources",
			isWritable:  false,
			info:        systemInfoResourcesCommand,
		},
		{
			name:        "security",
			description: "Security configuration",
			isWritable:  true,
			extraCommands: func() []*cobra.Command {
				// Recovery keys retrieved.
				retrievedCmd := cmdGenericRun{
					os:          c.os,
					action:      "retrieved",
					description: "Mark the encryption recovery keys as retrieved",
					endpoint:    "system/security",
				}

				// TPM rebind.
				tpmRebindCmd := cmdGenericRun{
					os:          c.os,
					action:      "tpm-rebind",
					description: "Rebind the TPM (after using recovery key)",
					endpoint:    "system/security",
					confirm:     "rebind the TPM and reboot the system",
				}

				return []*cobra.Command{retrievedCmd.command(), tpmRebindCmd.command()}
			},
		},
		{
			name:        "storage",
			description: "Storage configuration",
			isWritable:  true,
			info:        systemInfoStorageCommand,
			extraCommands: func() []*cobra.Command {
				// Clean up the root partition.
				cleanupRootCmd := cmdGenericRun{
					os:          c.os,
					action:      "cleanup-root",
					description: "Clean up the root partition",
					endpoint:    "system/storage",
				}

				// Create storage volume.
				createVolumeCmd := cmdGenericRun{
					os:          c.os,
					name:        "create-volume",
					description: "Create a storage volume",
					action:      "create-volume",
					endpoint:    "system/storage",
					hasData:     true,
				}

				// Delete storage pool.
				deletePoolCmd := cmdGenericRun{
					os:          c.os,
					name:        "delete",
					description: "Delete the storage pool",
					action:      "delete-pool",
					endpoint:    "system/storage",
					hasData:     true,
					confirm:     "delete the storage pool",
				}

				// Delete storage volume.
				deleteVolumeCmd := cmdGenericRun{
					os:          c.os,
					name:        "delete-volume",
					description: "Delete the storage volume",
					action:      "delete-volume",
					endpoint:    "system/storage",
					hasData:     true,
					confirm:     "delete the storage volume",
				}

				// Encrypt drive.
				encryptDriveCmd := cmdGenericRun{
					os:          c.os,
					action:      "encrypt-drive",
					description: "Encrypt the drive",
					endpoint:    "system/storage",
					hasData:     true,
					confirm:     "wipe and encrypt the drive",
				}

				// Import encrypted drive.
				importEncryptedDriveCmd := cmdGenericRun{
					os:          c.os,
					action:      "import-encrypted-drive",
					description: "Import an existing encrypted drive",
					endpoint:    "system/storage",
					hasData:     true,
				}

				// Import storage pool.
				importPoolCmd := cmdGenericRun{
					os:          c.os,
					name:        "import-storage-pool",
					description: "Import an existing encrypted storage pool",
					action:      "import-pool",
					endpoint:    "system/storage",
					hasData:     true,
				}

				// Wipe drive.
				wipeDriveCmd := cmdGenericRun{
					os:          c.os,
					action:      "wipe-drive",
					description: "Wipe the drive",
					endpoint:    "system/storage",
					hasData:     true,
					confirm:     "wipe the drive",
				}

				// Scrub pool.
				scrubPoolCmd := cmdGenericRun{
					os:          c.os,
					action:      "scrub-pool",
					description: "Scrub the storage pool",
					endpoint:    "system/storage",
					hasData:     true,
				}

				// Trim pool.
				trimPoolCmd := cmdGenericRun{
					os:          c.os,
					action:      "trim-pool",
					description: "Trim the storage pool",
					endpoint:    "system/storage",
					hasData:     true,
				}

				// Rescan SCSI buses.
				rescanSCSICmd := cmdGenericRun{
					os:          c.os,
					action:      "rescan-scsi",
					description: "Rescan the SCSI buses for new devices",
					endpoint:    "system/storage",
				}

				// Add a swap device.
				addSwapCmd := cmdGenericRun{
					os:          c.os,
					action:      "add-swap-device",
					description: "Add encrypted swap device",
					endpoint:    "system/storage",
					hasData:     true,
					confirm:     "wipe and use drive for swap",
				}

				// Remove a swap device.
				removeSwapCmd := cmdGenericRun{
					os:          c.os,
					action:      "remove-swap-device",
					description: "Remove encrypted swap device",
					endpoint:    "system/storage",
					hasData:     true,
					confirm:     "remove and wipe existing swap device",
				}

				return []*cobra.Command{cleanupRootCmd.command(), createVolumeCmd.command(), deletePoolCmd.command(), deleteVolumeCmd.command(), encryptDriveCmd.command(), importEncryptedDriveCmd.command(), importPoolCmd.command(), wipeDriveCmd.command(), scrubPoolCmd.command(), trimPoolCmd.command(), rescanSCSICmd.command(), addSwapCmd.command(), removeSwapCmd.command()}
			},
		},
		{
			name:        "update",
			description: "Update configuration",
			isWritable:  true,
			extraCommands: func() []*cobra.Command {
				// Check updates.
				checkUpdatesCmd := cmdGenericRun{
					os:          c.os,
					action:      "check",
					name:        "check",
					description: "Check for updates and apply them",
					endpoint:    "system/update",
					hasData:     true,
					confirm:     "apply any pending update",
					defaultData: "{}",
				}

				return []*cobra.Command{checkUpdatesCmd.command()}
			},
		},
	}

	for _, sub := range subCommands {
		subCmd := &cobra.Command{}
		subCmd.Use = cli.Usage(sub.name)
		subCmd.Short = sub.description
		subCmd.Long = cli.FormatSection("Description", sub.description)

		if sub.isWritable {
			// Edit.
			editCmd := cmdGenericEdit{os: c.os, endpoint: "system/" + sub.name, entityShort: "configuration"}
			subCmd.AddCommand(editCmd.command())
		}

		// Show.

		// Define a custom post-function for the "security" sub-command that will
		// display a note about marking encryption keys as retrieved if they have
		// not already been marked as such.
		f := func(data json.RawMessage) {
			var sec api.SystemSecurity

			err := json.Unmarshal(data, &sec)
			if err == nil {
				if !sec.State.EncryptionRecoveryKeysRetrieved {
					_, _ = fmt.Fprintf(os.Stderr, "\nNOTE: Once you have securely recorded the recovery keys, run\n      `%s admin os system security retrieved` to mark that they have\n      been manually retrieved.\n", os.Args[0])
				}
			}
		}

		if sub.name != "security" {
			f = nil
		}

		showCmd := cmdGenericShow{os: c.os, endpoint: "system/" + sub.name, postFunc: f}
		subCmd.AddCommand(showCmd.command())

		// Info.
		if sub.info != nil {
			subCmd.AddCommand(sub.info(c.os, "system/"+sub.name, "Show "+sub.description))
		}

		cmd.AddCommand(subCmd)

		// Extra commands.
		if sub.extraCommands != nil {
			for _, extraCmd := range sub.extraCommands() {
				subCmd.AddCommand(extraCmd)
			}
		}
	}

	// Workaround for subcommand usage errors. See: https://github.com/spf13/cobra/issues/706.
	cmd.Args = cobra.NoArgs
	cmd.Run = func(cmd *cobra.Command, _ []string) { _ = cmd.Usage() }

	return cmd
}
