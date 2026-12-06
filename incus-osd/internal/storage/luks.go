package storage

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/lxc/incus/v7/shared/subprocess"

	"github.com/lxc/incus-os/incus-osd/internal/util"
)

type cryptsetupLuksDumpPartialParse struct {
	Tokens map[string]struct {
		Type     string `json:"type"`
		TPM2PCRS []int  `json:"tpm2-pcrs"` //nolint:tagliatelle
	} `json:"tokens"`
}

// EncryptDrive wipes and formats a drive as a LUKS device.
func EncryptDrive(ctx context.Context, devPath string, secure bool) error {
	if !strings.HasPrefix(devPath, "/dev/disk/by-id/") {
		return errors.New("invalid disk id")
	}

	devName := filepath.Base(devPath)
	keyfilePath := "/var/lib/incus-os/keys/luks." + devName + ".key"

	// Wipe the drive.
	err := WipeDrive(ctx, devPath, secure)
	if err != nil {
		return err
	}

	// Generate a random encryption key.
	err = util.GenerateEncryptionKeyFile(keyfilePath)
	if err != nil {
		return err
	}

	// Format the drive.
	_, err = subprocess.RunCommandContext(ctx, "cryptsetup", "luksFormat", "-q", devPath, keyfilePath)
	if err != nil {
		return err
	}

	// Unlock the drive.
	return unlockDrive(ctx, devPath)
}

// ImportEncryptedDrive decrypts a drive using a user provided key.
func ImportEncryptedDrive(ctx context.Context, devPath string, key string) error {
	if !strings.HasPrefix(devPath, "/dev/disk/by-id/") {
		return errors.New("invalid disk id")
	}

	devName := filepath.Base(devPath)
	keyfilePath := "/var/lib/incus-os/keys/luks." + devName + ".key"

	// Decode encryption key into raw bytes.
	rawKey, err := base64.StdEncoding.DecodeString(key)
	if err != nil {
		return err
	}

	if len(rawKey) != 32 {
		return fmt.Errorf("expected a 32 byte raw encryption key, got %d bytes", len(rawKey))
	}

	// Write the key to disk.
	err = os.WriteFile(keyfilePath, rawKey, 0o0600)
	if err != nil {
		return err
	}

	// Unlock the drive.
	err = unlockDrive(ctx, devPath)
	if err != nil {
		_ = os.Remove(keyfilePath)

		return err
	}

	return nil
}

// DecryptDrives decrypts all LUKS encrypted drives on the system where a key is available.
func DecryptDrives(ctx context.Context) error {
	// Look for keys.
	entries, err := os.ReadDir("/var/lib/incus-os/keys/")
	if err != nil {
		return err
	}

	for _, entry := range entries {
		entryName := entry.Name()

		if !strings.HasPrefix(entryName, "luks.") || !strings.HasSuffix(entryName, ".key") {
			continue
		}

		devID := strings.TrimSuffix(strings.TrimPrefix(entryName, "luks."), ".key")
		devPath := "/dev/disk/by-id/" + devID

		_, err := os.Stat(devPath)
		if err != nil {
			slog.Warn("Couldn't find encrypted drive", "id", devPath, "err", err)

			continue
		}

		err = unlockDrive(ctx, devPath)
		if err != nil {
			slog.Warn("Couldn't unlock encrypted drive", "id", devPath, "err", err)

			continue
		}
	}

	return nil
}

// GetDriveKeys returns a map of device IDs to their base64 encoded keys.
func GetDriveKeys() (map[string]string, error) {
	keys := map[string]string{}

	// Look for keys.
	entries, err := os.ReadDir("/var/lib/incus-os/keys/")
	if err != nil {
		return nil, err
	}

	for _, entry := range entries {
		entryName := entry.Name()

		if !strings.HasPrefix(entryName, "luks.") || !strings.HasSuffix(entryName, ".key") {
			continue
		}

		devID := strings.TrimSuffix(strings.TrimPrefix(entryName, "luks."), ".key")

		devKey, err := os.ReadFile("/var/lib/incus-os/keys/" + entryName)
		if err != nil {
			return nil, err
		}

		keys[devID] = base64.StdEncoding.EncodeToString(devKey)
	}

	return keys, nil
}

// LUKSBoundToPCR determines if the given LUKS volume is bound to the specified PCR.
func LUKSBoundToPCR(ctx context.Context, devPath string, pcrIndex int) (bool, error) {
	output, err := subprocess.RunCommandContext(ctx, "cryptsetup", "luksDump", "--dump-json-metadata", devPath)
	if err != nil {
		return false, err
	}

	state := cryptsetupLuksDumpPartialParse{}

	err = json.Unmarshal([]byte(output), &state)
	if err != nil {
		return false, err
	}

	for _, token := range state.Tokens {
		if token.Type != "systemd-tpm2" {
			continue
		}

		if slices.Contains(token.TPM2PCRS, pcrIndex) {
			return true, nil
		}
	}

	return false, nil
}

func unlockDrive(ctx context.Context, devPath string) error {
	devName := filepath.Base(devPath)
	keyfilePath := "/var/lib/incus-os/keys/luks." + devName + ".key"

	_, err := os.Stat("/dev/mapper/luks-" + devName)
	if err == nil {
		// Already unlocked.
		return nil
	}

	args := []string{"open", "--type=luks", "--allow-discards", "-d", keyfilePath}

	// The dm-crypt work queues only add latency on solid state drives.
	if !isRotational(devPath) {
		args = append(args, "--perf-no_read_workqueue", "--perf-no_write_workqueue")
	}

	args = append(args, devPath, "luks-"+devName)

	_, err = subprocess.RunCommandContext(ctx, "cryptsetup", args...)
	if err != nil {
		return err
	}

	return nil
}

// isRotational reports whether a drive is rotational, assuming so when it can't be determined.
func isRotational(devPath string) bool {
	realPath, err := filepath.EvalSymlinks(devPath)
	if err != nil {
		return true
	}

	sysPath := "/sys/class/block/" + filepath.Base(realPath)

	// Partitions use the queue of their parent drive.
	for _, queuePath := range []string{sysPath + "/queue/rotational", sysPath + "/../queue/rotational"} {
		rotational, err := os.ReadFile(queuePath)
		if err == nil {
			return strings.TrimSpace(string(rotational)) != "0"
		}
	}

	return true
}

func lockDrive(ctx context.Context, devPath string) error {
	devName := filepath.Base(devPath)

	_, err := os.Stat("/dev/mapper/luks-" + devName)
	if err != nil {
		return err
	}

	_, err = subprocess.RunCommandContext(ctx, "cryptsetup", "close", "/dev/mapper/luks-"+devName)
	if err != nil {
		return err
	}

	return nil
}

// luksKeyName returns the key name for the first by-id path with a key file, keys are named after the path used to encrypt.
func luksKeyName(paths ...string) string {
	for _, path := range paths {
		if path == "" {
			continue
		}

		name := filepath.Base(path)

		_, err := os.Stat("/var/lib/incus-os/keys/luks." + name + ".key")
		if err == nil {
			return name
		}
	}

	return ""
}
