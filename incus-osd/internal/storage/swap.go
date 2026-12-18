package storage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/lxc/incus/v7/shared/subprocess"
)

// AddSwapDevice adds and activates an encrypted swap partition using the entire provided device.
func AddSwapDevice(ctx context.Context, devPath string, secure bool) error {
	if !strings.HasPrefix(devPath, "/dev/disk/by-id/") {
		return errors.New("invalid disk id")
	}

	devName := filepath.Base(devPath)

	// Don't try to recreate an existing swap device.
	if isSwapDevice(ctx, "/dev/mapper/luks-"+devName) {
		return errors.New("disk is already in use as a swap device")
	}

	// LUKS-encrypt the device.
	err := EncryptDrive(ctx, devPath, secure)
	if err != nil {
		return err
	}

	// Create and activate the swap device.
	_, err = subprocess.RunCommandContext(ctx, "mkswap", "/dev/mapper/luks-"+devName)
	if err != nil {
		return err
	}

	_, err = subprocess.RunCommandContext(ctx, "swapon", "/dev/mapper/luks-"+devName)
	if err != nil {
		return err
	}

	return nil
}

// RemoveSwapDevice deactivates removes the specified swap device, then performs a
// quick wipe to remove the GPT table from the device.
func RemoveSwapDevice(ctx context.Context, devPath string, secure bool) error {
	if !strings.HasPrefix(devPath, "/dev/disk/by-id/") {
		return errors.New("invalid disk id")
	}

	devName := filepath.Base(devPath)
	keyfilePath := "/var/lib/incus-os/keys/luks." + devName + ".key"

	// Make sure this is actually a swap device.
	if !isSwapDevice(ctx, "/dev/mapper/luks-"+devName) {
		return errors.New("disk is not a swap device")
	}

	// Make sure the device is actually LUKS-encrypted before continuing.
	_, err := os.Stat(keyfilePath)
	if err != nil {
		return errors.New("disk is not encrypted")
	}

	// Deactivate the swap device.
	_, err = subprocess.RunCommandContext(ctx, "swapoff", "/dev/mapper/luks-"+devName)
	if err != nil {
		return err
	}

	// Deactivate the LUKS volume.
	_, err = subprocess.RunCommandContext(ctx, "cryptsetup", "luksClose", "/dev/mapper/luks-"+devName)
	if err != nil {
		return err
	}

	// Wipe the device.
	return WipeDrive(ctx, devPath, secure)
}

// ActivateSwapDevices opportunistically attempts to activate any unlocked, encrypted swap devices.
func ActivateSwapDevices(ctx context.Context) {
	devices, err := os.ReadDir("/dev/mapper/")
	if err != nil {
		return
	}

	for _, device := range devices {
		if strings.HasPrefix(device.Name(), "luks-") {
			_, _ = subprocess.RunCommandContext(ctx, "swapon", "/dev/mapper/"+device.Name())
		}
	}
}

func isSwapDevice(ctx context.Context, devPath string) bool {
	if !strings.HasPrefix(devPath, "/dev/mapper/luks-") {
		return false
	}

	// If a LUKS-encrypted mapping exists, resolved the symlink to /dev/dm-X, which is what `swapon` reports.
	dst, err := os.Readlink(devPath)
	if err != nil {
		return false
	}

	dst = filepath.Join("/dev/mapper/", dst)

	// Get currently active swap devices.
	currentSwapDevices, err := subprocess.RunCommandContext(ctx, "swapon", "--show=NAME", "--noheadings")
	if err != nil {
		return false
	}

	return strings.Contains(currentSwapDevices, dst+"\n")
}
