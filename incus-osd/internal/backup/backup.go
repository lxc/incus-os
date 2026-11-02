package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/lxc/incus/v7/shared/revert"
	"github.com/lxc/incus/v7/shared/subprocess"

	"github.com/lxc/incus-os/incus-osd/internal/applications"
	"github.com/lxc/incus-os/incus-osd/internal/providers"
	"github.com/lxc/incus-os/incus-osd/internal/state"
	"github.com/lxc/incus-os/incus-osd/internal/storage"
	"github.com/lxc/incus-os/incus-osd/internal/systemd"
	"github.com/lxc/incus-os/incus-osd/internal/update"
	"github.com/lxc/incus-os/incus-osd/internal/util"
)

var (
	recoveryKeyRegex = regexp.MustCompile(`^recovery\..+\.key$`)
	keyFileRegex     = regexp.MustCompile(`^(luks|zpool)\..+\.key$`)
)

// GetOSBackup returns a tar archive of all the files under /var/lib/incus-os/.
func GetOSBackup() ([]byte, error) {
	// Simplifying assumption: /var/lib/incus-osd/ only contains files that are
	// relatively small. We don't handle traversing directories other than keys/
	// or need to worry about memory exhaustion when creating the tar archive.
	var ret bytes.Buffer

	zw := gzip.NewWriter(&ret)
	tw := tar.NewWriter(zw)

	files, err := os.ReadDir("/var/lib/incus-os/")
	if err != nil {
		return nil, err
	}

	writeFile := func(name string) error {
		fd, err := os.Open(filepath.Join("/var/lib/incus-os/", name))
		if err != nil {
			return err
		}
		defer fd.Close()

		stat, err := fd.Stat()
		if err != nil {
			return err
		}

		header := &tar.Header{
			Name: name,
			Mode: 0o600,
			Size: stat.Size(),
		}

		err = tw.WriteHeader(header)
		if err != nil {
			return err
		}

		_, err = io.Copy(tw, fd)
		if err != nil {
			return err
		}

		return nil
	}

	for _, file := range files {
		if file.IsDir() {
			if file.Name() != "keys" {
				return nil, errors.New("backup cannot contain directories")
			}

			keyFiles, err := os.ReadDir("/var/lib/incus-os/keys/")
			if err != nil {
				return nil, err
			}

			for _, keyFile := range keyFiles {
				if keyFile.IsDir() {
					return nil, errors.New("backup cannot contain directories")
				}

				// Skip backing up system-specific internal encryption recovery keys.
				// They won't work on any other IncusOS system, and including them
				// only makes the recovery process more complex for no real gain.
				if recoveryKeyRegex.MatchString(keyFile.Name()) {
					continue
				}

				err := writeFile("keys/" + keyFile.Name())
				if err != nil {
					return nil, err
				}
			}

			continue
		}

		err := writeFile(file.Name())
		if err != nil {
			return nil, err
		}
	}

	err = tw.Close()
	if err != nil {
		return nil, err
	}

	err = zw.Close()
	if err != nil {
		return nil, err
	}

	return ret.Bytes(), nil
}

// ApplyOSBackup processes a backup tar archive from the provided io.Reader and performs
// an OS-level restore. If specific skip options are supplied, some parts of the backup
// may be omitted.
func ApplyOSBackup(ctx context.Context, s *state.State, buf io.Reader, skipOptions []string) error {
	reverter := revert.New()
	defer reverter.Fail()

	// Backup the current /var/lib/incus-os/.
	err := os.Rename("/var/lib/incus-os/", "/var/lib/incus-os.bak/")
	if err != nil {
		return err
	}

	// If we encounter an error, restore things to the state prior to starting.
	reverter.Add(func() {
		// Restore the backup directory.
		_ = os.RemoveAll("/var/lib/incus-os/")
		_ = os.Rename("/var/lib/incus-os.bak/", "/var/lib/incus-os/")

		// Ensure we load the old state back.
		oldState, _ := state.LoadOrCreate("/var/lib/incus-os/state.txt")
		s = oldState
	})

	// Create a new /var/lib/incus-os/.
	err = os.MkdirAll("/var/lib/incus-os/keys/", 0o700)
	if err != nil {
		return err
	}

	// Copy any existing system-specific encryption recovery keys.
	existingFiles, err := os.ReadDir("/var/lib/incus-os.bak/keys/")
	if err != nil {
		return err
	}

	for _, file := range existingFiles {
		if recoveryKeyRegex.MatchString(file.Name()) {
			src, err := os.Open(filepath.Join("/var/lib/incus-os.bak/keys", file.Name()))
			if err != nil {
				return err
			}
			defer src.Close() //nolint:revive

			dst, err := os.Create(filepath.Join("/var/lib/incus-os/keys", file.Name()))
			if err != nil {
				return err
			}
			defer dst.Close() //nolint:revive

			err = dst.Chmod(0o600)
			if err != nil {
				return err
			}

			_, err = io.Copy(dst, src)
			if err != nil {
				return err
			}
		}
	}

	// Iterate through each file in the tar archive.
	gz, err := gzip.NewReader(buf)
	if err != nil {
		return err
	}
	defer gz.Close()

	tr := tar.NewReader(gz)

	copyFile := func(srcPath string, dstPath string) error {
		// Copy the existing local pool key.
		oldKey, err := os.Open(srcPath)
		if err != nil {
			return err
		}
		defer oldKey.Close()

		newKey, err := os.Create(dstPath)
		if err != nil {
			return err
		}
		defer newKey.Close()

		_, err = io.Copy(newKey, oldKey)
		if err != nil {
			return err
		}

		return nil
	}

	writeFile := func(dstPath string, content io.Reader) error {
		// #nosec G304
		fd, err := os.Create(dstPath)
		if err != nil {
			return err
		}
		defer fd.Close()

		// Set the mode of each restored file to 600. Some commands such as
		// systemd-cryptenroll complain if permissions are too open.
		err = fd.Chmod(0o600)
		if err != nil {
			return err
		}

		// Read from the archive in chunks to avoid excessive memory consumption.
		var size int64

		for {
			n, err := io.CopyN(fd, content, 4*1024*1024)
			size += n

			if err != nil {
				if errors.Is(err, io.EOF) {
					break
				}

				return err
			}
		}

		return nil
	}

	// Extract each file from the archive.
	for {
		header, err := tr.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}

			return err
		}

		// IncusOS generates backup archives without directory entries, but if the backup
		// has been modified (for example, to replace a key), the recreated archive
		// might have file names with relative paths, including a "./" directory, as well
		// as an entry for the "keys/" directory. In this case, skip those directories.
		if header.Typeflag == tar.TypeDir && slices.Contains([]string{".", "keys"}, filepath.Base(header.Name)) {
			continue
		}

		if header.Typeflag != tar.TypeReg {
			return errors.New("backup cannot contain anything other than regular files")
		}

		// Don't let someone feed us a path traversal escape attack.
		filename := filepath.Base(header.Name)

		// Don't attempt to restore a system-specific encryption recovery key from an older backup.
		if recoveryKeyRegex.MatchString(filename) {
			continue
		}

		// The key of a lost local pool is only kept in backups for manual recovery.
		if filename == "zpool.local.key.old" {
			continue
		}

		// Encryption keys live under keys/, regardless of where the backup has them.
		dstPath := "/var/lib/incus-os/" + filename
		if keyFileRegex.MatchString(filename) {
			dstPath = "/var/lib/incus-os/keys/" + filename
		}

		// If told to skip restoring local pool key, copy the existing one from the backup directory.
		if filename == "zpool.local.key" && slices.Contains(skipOptions, "local-data-encryption-key") {
			err := copyFile("/var/lib/incus-os.bak/keys/zpool.local.key", dstPath)
			if err != nil {
				return err
			}

			continue
		}

		// Write file to disk.
		err = writeFile(dstPath, tr)
		if err != nil {
			return err
		}
	}

	// Refuse a backup that would leave an existing storage pool without a usable key.
	err = verifyPoolKeys(ctx)
	if err != nil {
		return err
	}

	// Process the new state and make necessary adjustments to the system
	// so the actual system state matches.
	err = processNewState(ctx, s, skipOptions)
	if err != nil {
		return errors.New("unable to process state from backup: " + err.Error())
	}

	// Remove the old /var/lib/incus-os/ backup.
	err = os.RemoveAll("/var/lib/incus-os.bak/")
	if err != nil {
		return err
	}

	reverter.Success()

	// Finally, reboot the system as an easy way to ensure service, network, and application
	// configurations match the new state.
	return systemd.SystemReboot(ctx)
}

// verifyPoolKeys checks that the restored encryption keys match the currently imported storage pools.
func verifyPoolKeys(ctx context.Context) error {
	files, err := os.ReadDir("/var/lib/incus-os/keys/")
	if err != nil {
		return err
	}

	for _, file := range files {
		pool, isPoolKey := strings.CutPrefix(file.Name(), "zpool.")
		if !isPoolKey || !strings.HasSuffix(pool, ".key") {
			continue
		}

		pool = strings.TrimSuffix(pool, ".key")

		if !storage.PoolExists(ctx, pool) {
			continue
		}

		// A dry-run only checks the key and works on pools which are already unlocked.
		_, err := subprocess.RunCommandContext(ctx, "zfs", "load-key", "-n", pool)
		if err != nil {
			if pool == "local" {
				return errors.New("encryption key from backup doesn't match storage pool 'local', restore with the 'local-data-encryption-key' skip option to keep the current key")
			}

			return errors.New("encryption key from backup doesn't match storage pool '" + pool + "'")
		}
	}

	return nil
}

func processNewState(ctx context.Context, s *state.State, skipOptions []string) error {
	newState, err := state.LoadOrCreate("/var/lib/incus-os/state.txt")
	if err != nil {
		return err
	}

	// Sanity checks:
	// 1. At least one recovery passphrase provided.
	// 2. At least one primary application must be installed.
	if len(newState.System.Security.Config.EncryptionRecoveryKeys) == 0 {
		return errors.New("at least one recovery passphrase must be provided")
	}

	havePrimaryApp := false

	// List the applications from the backup state; their versions may not exist on disk any more.
	newApps := []applications.Application{}

	for _, appName := range applications.Supported {
		app, err := applications.Load(ctx, newState, appName)
		if err != nil {
			return err
		}

		if app.Version() == "" {
			continue
		}

		newApps = append(newApps, app)
	}

	for _, newApp := range newApps {
		if newApp.IsPrimary() {
			havePrimaryApp = true

			break
		}
	}

	if !havePrimaryApp {
		return errors.New("backup state doesn't include the incus, migration-manager, or operations-center application")
	}

	oldApps, err := applications.GetInstalled(ctx, s)
	if err != nil {
		return err
	}

	// Make sure list of configured applications is consistent with the new state.
	for _, oldApp := range oldApps {
		// Uninstall any application that's not present in the new state.
		exists := slices.ContainsFunc(newApps, func(a applications.Application) bool {
			return a.Name() == oldApp.Name()
		})

		if !exists {
			err := applications.UninstallApplication(ctx, s, oldApp.Name())
			if err != nil {
				return err
			}
		}
	}

	for _, newApp := range newApps {
		// Install any application that's not currently installed.
		exists := slices.ContainsFunc(oldApps, func(a applications.Application) bool {
			return a.Name() == newApp.Name()
		})

		if !exists {
			err := update.CheckApplications(ctx, s, []string{newApp.Name()}, providers.LatestVersion, false, false)
			if err != nil {
				return err
			}
		}
	}

	// Copy over relevant state updates.
	s.Services = newState.Services
	s.System = newState.System

	// If instructed to skip restoring network MACs, replace any value with the Interface
	// or Bond name, which will be dynamically resolved to the actual device's MAC when
	// the system restarts.
	if slices.Contains(skipOptions, "network-macs") {
		for i := range s.System.Network.Config.Interfaces {
			if s.System.Network.Config.Interfaces[i].Hwaddr != "" {
				s.System.Network.Config.Interfaces[i].Hwaddr = s.System.Network.Config.Interfaces[i].Name
			}
		}

		for i := range s.System.Network.Config.Bonds {
			if s.System.Network.Config.Bonds[i].Hwaddr != "" {
				s.System.Network.Config.Bonds[i].Hwaddr = s.System.Network.Config.Bonds[i].Name
			}
		}
	}

	if !slices.Contains(skipOptions, "encryption-recovery-keys") {
		// As the final step, reset the recovery passphrase(s) based on what's in the new state.
		// This is done at the end, since we really don't want to try to handle reverting the
		// new passphrase(s) to the old ones if some other part of the backup restore process failed.
		luksVolumes, err := util.GetLUKSVolumePartitions(ctx)
		if err != nil {
			return err
		}

		for name, volume := range luksVolumes {
			err := systemd.WipeAllRecoveryKeys(ctx, name, volume)
			if err != nil {
				return err
			}
		}

		newKeys := newState.System.Security.Config.EncryptionRecoveryKeys
		s.System.Security.Config.EncryptionRecoveryKeys = []string{}

		for _, key := range newKeys {
			err := systemd.AddEncryptionKey(ctx, s, key, true)
			if err != nil {
				return err
			}
		}
	}

	// Update the hostname.
	err = systemd.SetHostname(ctx, s.Hostname())
	if err != nil {
		return err
	}

	// Make sure we set the expected timezone.
	err = systemd.SetTimezone(ctx, s.System.Network.Config.Time)
	if err != nil {
		return err
	}

	return nil
}
