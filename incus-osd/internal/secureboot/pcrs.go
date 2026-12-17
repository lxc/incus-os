package secureboot

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"debug/pe"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/foxboron/go-uefi/authenticode"
	"github.com/google/go-eventlog/tcg"
	"github.com/lxc/incus/v7/shared/subprocess"
	"github.com/smallstep/pkcs7"

	"github.com/lxc/incus-os/incus-osd/internal/state"
	"github.com/lxc/incus-os/incus-osd/internal/util"
)

// ForceUpdatePCRBindings takes the current system's PCR state and UKI signing key and force-overrides
// the current LUKS TPM bindings with these values. This is DANGEROUS and only intended to be used in
// a recovery-type situation, such as when the system had to be booted with a recovery passphrase.
//
// Immediately after a successful reset, the system will be rebooted.
func ForceUpdatePCRBindings(ctx context.Context, s *state.State) error {
	// Determine Secure Boot state.
	sbEnabled, err := Enabled()
	if err != nil {
		return err
	}

	// Refuse to do anything if the TPM can unlock all LUKS volumes.
	luksVolumes, err := util.GetLUKSVolumePartitions(ctx)
	if err != nil {
		return err
	}

	// Check if the TPM was able to unlock things automatically in the initrd.
	tpmStateIsGood, err := util.TPMAutoUnlocked()
	if err != nil {
		return err
	}

	if tpmStateIsGood {
		return errors.New("refusing to reset TPM encryption bindings because current state can unlock all volumes")
	}

	// WARNING: here be dragons as we're going to be blindly trusting inputs that in theory could be attacker-controlled.

	// Get the current PCR4 and PCR7 values directly from the TPM. Don't bother replaying the event log and
	// computing the values, since they should be the same. PCR12 is replayed to drop any removed credentials.
	pcr4, err := ReadPCR("4")
	if err != nil {
		return err
	}

	pcr7, err := ReadPCR("7")
	if err != nil {
		return err
	}

	eventLog, err := GetValidatedTPMEventLog()
	if err != nil {
		return err
	}

	pcr12, err := computeNewPCR12Value(eventLog)
	if err != nil {
		return err
	}

	// Extract the signing certificate from the UKI we're running from.
	ukiCert, err := getPublicKeyFromUKI(fmt.Sprintf("/boot/EFI/Linux/%s_%s.efi", s.OS.Name, s.OS.RunningRelease))
	if err != nil {
		return err
	}

	// Write the UKI's cert to where systemd will pick it up.
	err = os.WriteFile("/run/systemd/tpm2-pcr-public-key.pem", ukiCert, 0o600)
	if err != nil {
		return err
	}

	// Finally, we're ready to update the TPM bindings for each LUKS volume.
	pcrBindingArg := pcrBindingArgument(nil, pcr7, nil)

	// When Secure Boot is disabled, we also bind to PCR4 and PCR12.
	if !sbEnabled {
		pcrBindingArg = pcrBindingArgument(pcr4, pcr7, pcr12)
	}

	// Handle an edge case where the system boots with a recovery passphrase, but hasn't yet been
	// migrated to using the new recovery key configuration. Fall back to using a recovery passphrase
	// to unlock the LUKS volume and rebind PCRs. This code can be removed after September 2026.
	luksKey := ""

	_, err = os.Stat("/var/lib/incus-os/keys/recovery.root.key")
	if err != nil && os.IsNotExist(err) {
		// Rather than trying to pass through an encryption passphrase, just re-read the state here.
		s, err := state.LoadOrCreate("/var/lib/incus-os/state.txt")
		if err != nil {
			return err
		}

		luksKey = s.System.Security.Config.EncryptionRecoveryKeys[0]
	}

	for name, volume := range luksVolumes {
		stderr, err := enrollTPMBinding(ctx, name, volume, pcrBindingArg, true, luksKey)
		if err != nil {
			return err
		}

		// Handle an edge case where the PCR policy is identical, but the TPM is unable to unlock the LUKS keyslot.
		// This is seen when an existing TPM is replaced by a new one, since the computed PCRs will be the same,
		// but the internal TPM state will be different and thus unable to properly decrypt the LUKS keyslot blob.
		//
		// systemd-cryptenroll doesn't have a --force option to always perform a PCR bind operation, so we need to
		// first bind a junk PCR policy, then re-apply the correct good one which will then also update the LUKS
		// keyslot TPM blob.
		if strings.Contains(stderr, "This PCR set is already enrolled, executing no operation.") {
			// Generate a random SHA256 PCR7 value.
			randomPCR := make([]byte, 32)

			_, err := rand.Read(randomPCR)
			if err != nil {
				return err
			}

			// Set a bad PCR policy.
			_, err = enrollTPMBinding(ctx, name, volume, pcrBindingArgument(nil, randomPCR, nil), true, luksKey)
			if err != nil {
				return err
			}

			// Re-bind the expected PCR policy.
			_, err = enrollTPMBinding(ctx, name, volume, pcrBindingArg, true, luksKey)
			if err != nil {
				return err
			}
		}
	}

	// Once complete, immediately reboot the system which should then auto-unlock.
	s.TriggerReboot <- true

	return nil
}

// enrollTPMBindings binds all LUKS volumes to a PCR policy, optionally replacing their existing TPM bindings.
func enrollTPMBindings(ctx context.Context, pcrBindingArg string, wipe bool) error {
	luksVolumes, err := util.GetLUKSVolumePartitions(ctx)
	if err != nil {
		return err
	}

	for name, volume := range luksVolumes {
		_, err := enrollTPMBinding(ctx, name, volume, pcrBindingArg, wipe, "")
		if err != nil {
			return err
		}
	}

	return nil
}

// enrollTPMBinding binds a LUKS volume to a PCR policy and returns what systemd-cryptenroll reported.
// The volume is unlocked with its recovery key file unless a passphrase is provided.
func enrollTPMBinding(ctx context.Context, name string, volume string, pcrBindingArg string, wipe bool, passphrase string) (string, error) {
	args := []string{"--tpm2-device=auto", "--tpm2-pcrlock=", pcrBindingArg}

	if wipe {
		args = append(args, "--wipe-slot=tpm2")
	}

	env := os.Environ()

	if passphrase == "" {
		args = append(args, "--unlock-key-file=/var/lib/incus-os/keys/recovery."+name+".key")
	} else {
		env = append(env, "PASSWORD="+passphrase)
	}

	_, stderr, err := subprocess.RunCommandSplit(ctx, env, nil, "systemd-cryptenroll", append(args, volume)...)

	return stderr, err
}

// pcrBindingArgument returns the systemd-cryptenroll PCR policy argument for the given values.
// PCR4 and PCR12 are only part of the policy when Secure Boot is disabled and may be nil otherwise.
func pcrBindingArgument(pcr4 []byte, pcr7 []byte, pcr12 []byte) string {
	arg := "--tpm2-pcrs="

	if pcr4 != nil {
		arg += "4:sha256=" + hex.EncodeToString(pcr4) + "+"
	}

	arg += "7:sha256=" + hex.EncodeToString(pcr7)

	if pcr12 != nil {
		arg += "+12:sha256=" + hex.EncodeToString(pcr12)
	}

	return arg + "+15:sha256=" + strings.Repeat("0", 64)
}

// ReadPCR returns the current PCR value from the TPM.
func ReadPCR(index string) ([]byte, error) {
	pcrFile, err := os.Open("/sys/class/tpm/tpm0/pcr-sha256/" + index)
	if err != nil {
		// A missing directory means the SHA256 bank is disabled, usually a firmware setting.
		_, statErr := os.Stat("/sys/class/tpm/tpm0/pcr-sha256")
		if errors.Is(statErr, os.ErrNotExist) {
			return nil, errors.New("the TPM doesn't have its SHA256 PCR bank enabled")
		}

		return nil, err
	}
	defer pcrFile.Close()

	actualPCRBuf := make([]byte, 64)

	numBytes, err := io.ReadFull(pcrFile, actualPCRBuf)
	if err != nil {
		return nil, err
	} else if numBytes != 64 {
		return nil, fmt.Errorf("only read %d bytes from /sys/class/tpm/tpm0/pcr-sha256/"+index, numBytes)
	}

	return hex.DecodeString(string(actualPCRBuf))
}

// computeNewPCR4Value will compute the future PCR4 value after the systemd-boot or UKI EFI images are updated.
// IMPORTANT: It is assumed that the provided TPM event log has already been validated.
func computeNewPCR4Value(eventLog []tcg.Event, newUkiImage string) ([]byte, error) {
	actualPCR4Buf := make([]byte, 32)

	for _, e := range eventLog {
		// We only care about PCR4.
		if e.Index == 4 { //nolint:nestif
			switch e.Type { //nolint:exhaustive
			case tcg.EFIBootServicesApplication:
				// Boot services application's data is an array of DevicePaths, but the digest is the hash of the
				// authenticode for the referenced PE binary.
				r := bytes.NewReader(e.Data)

				efiImageLoad, err := tcg.ParseEFIImageLoad(r)
				if err != nil {
					return nil, err
				}

				devPaths, err := efiImageLoad.DevicePath()
				if err != nil {
					return nil, err
				}

				foundPE := false

				// Iterate through the device paths for this event, until we get to the actual PE binary.
				for _, dev := range devPaths {
					// EFI File Path
					if dev.Type == tcg.MediaDevice && dev.Subtype == 4 {
						peName, err := util.UTF16ToString(dev.Data)
						if err != nil {
							return nil, err
						}

						// Convert the EFI-style path to the real path.
						peName = "/boot" + strings.ReplaceAll(peName, "\\", "/")

						// If the PE binary is the UKI, override the filename with the one provided.
						// This is needed when computing PCR4 for a new OS update.
						if strings.HasPrefix(peName, "/boot/EFI/Linux/") {
							peName = newUkiImage
						}

						// Open the PE binary from disk and compute its authenticode.
						peFile, err := os.Open(peName)
						if err != nil {
							// If the referenced binary doesn't exist under /boot/, there's nothing to do.
							if os.IsNotExist(err) {
								break
							}

							return nil, err
						}
						defer peFile.Close() //nolint:revive

						authenticodeContents, err := authenticode.Parse(peFile)
						if err != nil {
							return nil, err
						}

						// Extend the PCR4 value.
						actualPCR4Buf, err = extendPCRValue(actualPCR4Buf, authenticodeContents.Hash(crypto.SHA256), false)
						if err != nil {
							return nil, err
						}

						foundPE = true

						break
					}
				}

				// If we didn't find the PE binary under /boot/, it's likely some sort of BMC early boot binary measured by the TPM
				// before booting the configured EFI application (ie, systemd-boot -> IncusOS UKI). In this case, since there's no
				// actual PE binary we can read, re-use the existing digest from the event log.
				if !foundPE {
					actualPCR4Buf, err = extendPCRValue(actualPCR4Buf, e.ReplayedDigest(), false)
					if err != nil {
						return nil, err
					}
				}
			default:
				// For all other types, re-use the existing digest from the event log.
				var err error

				actualPCR4Buf, err = extendPCRValue(actualPCR4Buf, e.ReplayedDigest(), false)
				if err != nil {
					return nil, err
				}
			}
		}
	}

	return actualPCR4Buf, nil
}

// espCredentialsDir is where systemd-stub picks up global credentials to measure into PCR12.
const espCredentialsDir = "/boot/loader/credentials" //nolint:gosec

// RemovePCRLockCredentials deletes any systemd-pcrlock policy credentials from the ESP.
// IncusOS doesn't use pcrlock policies, but systemd-sysupdate used to trigger their generation
// after an update. systemd-stub measures the credentials into PCR12, breaking the TPM bindings
// on systems without Secure Boot. Returns true if any credential was removed.
func RemovePCRLockCredentials() (bool, error) {
	entries, err := os.ReadDir(espCredentialsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}

		return false, err
	}

	removed := false

	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), "pcrlock.") || !strings.HasSuffix(entry.Name(), ".cred") {
			continue
		}

		err := os.Remove(filepath.Join(espCredentialsDir, entry.Name()))
		if err != nil {
			return removed, err
		}

		removed = true
	}

	return removed, nil
}

// computeNewPCR12Value replays the PCR12 event log, leaving out the measurement of the global
// credentials when the ESP no longer holds any, so the result matches the next boot.
func computeNewPCR12Value(eventLog []tcg.Event) ([]byte, error) {
	entries, err := os.ReadDir(espCredentialsDir)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}

	skipGlobalCredentials := len(entries) == 0

	pcr12 := make([]byte, 32)

	for _, e := range eventLog {
		if e.Index != 12 {
			continue
		}

		if skipGlobalCredentials && e.Type == tcg.Ipl {
			description, err := util.UTF16ToString(e.Data)
			if err == nil && strings.HasPrefix(description, "Global credentials") {
				continue
			}
		}

		pcr12, err = extendPCRValue(pcr12, e.ReplayedDigest(), false)
		if err != nil {
			return nil, err
		}
	}

	return pcr12, nil
}

func computeVmlinuzAuthenticodeHash(ukiFile string) ([]byte, error) {
	// Extract vmlinuz from the UKI.
	peFile, err := pe.Open(ukiFile)
	if err != nil {
		return nil, err
	}
	defer peFile.Close()

	vmlinuzSection := peFile.Section(".linux")
	if vmlinuzSection == nil {
		return nil, fmt.Errorf("failed to read .linux section from '%s'", ukiFile)
	}

	vmlinuzData, err := vmlinuzSection.Data()
	if err != nil {
		return nil, err
	} else if len(vmlinuzData) != int(vmlinuzSection.Size) {
		return nil, fmt.Errorf("only read %d of %d bytes while getting .linux section from '%s'", len(vmlinuzData), vmlinuzSection.Size, ukiFile)
	}

	// Get the authenticode of the vmlinuz section. We use VirtualSize, since the section is padded with null bytes.
	authenticodeContents, err := authenticode.Parse(bytes.NewReader(vmlinuzData[0:vmlinuzSection.VirtualSize]))
	if err != nil {
		return nil, err
	}

	return authenticodeContents.Hash(crypto.SHA256), nil
}

// computeNewPCR7Value will compute the future PCR7 value after the KEK, db, and/or dbx EFI variables are updated.
// IMPORTANT: It is assumed that the provided TPM event log has already been validated.
func computeNewPCR7Value(eventLog []tcg.Event) ([]byte, error) {
	actualPCR7Buf := make([]byte, 32)

	for _, e := range eventLog {
		if e.Index == 7 { // We only care about PCR7.
			switch e.Type { //nolint:exhaustive
			case tcg.EFIVariableDriverConfig:
				// If an EFI variable (SecureBoot, PK, KEK, db, dbx), fetch the current value and use it for computing the PCR.
				buf, err := computeExpectedVariableDriverConfig(e.Data)
				if err != nil {
					return nil, err
				}

				actualPCR7Buf, err = extendPCRValue(actualPCR7Buf, buf, true)
				if err != nil {
					return nil, err
				}
			case tcg.EFIVariableAuthority:
				// Variable authority is a certificate used to sign EFI binaries (typically systemd-boot and the IncusOS
				// image, but also potentially third-party EFI drivers). We expect the IncusOS certificate used to sign
				// the systemd-boot EFI stub to match what's in the TPM event log. If there's a mis-match, we are about
				// to boot with a new Secure Boot signing key. Fetch the expected new certificate from the EFI db variable
				// and use it for PCR7 computation.
				buf, err := computeExpectedVariableAuthority(e.Data)
				if err != nil {
					return nil, err
				}

				actualPCR7Buf, err = extendPCRValue(actualPCR7Buf, buf, true)
				if err != nil {
					return nil, err
				}
			default:
				// For all other types, re-use the existing digest from the event log.
				var err error

				actualPCR7Buf, err = extendPCRValue(actualPCR7Buf, e.ReplayedDigest(), false)
				if err != nil {
					return nil, err
				}
			}
		}
	}

	return actualPCR7Buf, nil
}

// computeExpectedVariableDriverConfig reads the current EFI variable, potentially updates the
// existing value, and returns an array of encoded bytes.
func computeExpectedVariableDriverConfig(rawBuf []byte) ([]byte, error) {
	v, err := tcg.ParseUEFIVariableData(bytes.NewReader(rawBuf))
	if err != nil {
		return nil, err
	}

	// Read the current variable.
	buf, err := util.ReadEFIVariable(v.VarName())
	if err != nil {
		return nil, err
	}

	// Update in-memory values.
	v.Header.VariableDataLength = uint64(len(buf))
	v.VariableData = buf

	// Get the updated buffer and use for PCR calculation.
	return v.Encode()
}

// computeExpectedVariableAuthority checks if the signature used by the systemd-boot EFI stub has
// changed, and if so, computes the new expected value.
func computeExpectedVariableAuthority(rawBuf []byte) ([]byte, error) {
	v, err := tcg.ParseUEFIVariableData(bytes.NewReader(rawBuf))
	if err != nil {
		return nil, err
	}

	va, err := tcg.ParseUEFIVariableAuthority(v)
	if err != nil {
		// The vast majority of the time each variable authority from the TPM event log will be a proper
		// certificate. However, when the a hash of a PE binary (usually an option ROM needed for a GPU
		// or NIC) has been manually enrolled, the contents will be a 16 byte GUID followed by the raw
		// contents of the PE binary's hash. In this case, return the current buffer back unchanged.
		//
		// There's really no way for us to validate if the hash from the TPM event log is correct or not,
		// so we'll just have to trust that the system administrator has properly setup their SecureBoot
		// environment.
		if err.Error() == "x509: malformed certificate" && (len(v.VariableData) == 36 || len(v.VariableData) == 48 || len(v.VariableData) == 64 || len(v.VariableData) == 80) {
			return rawBuf, nil
		}

		return nil, errors.New("unable to parse UEFI Variable Authority from PCR7 TPM event log: " + err.Error())
	}

	if len(va.Certs) != 1 {
		return nil, fmt.Errorf("expected exactly one certificate in VariableAuthority, got %d", len(va.Certs))
	}

	// Get existing certificate from systemd-boot EFI stub.
	efiFiles, err := getArchEFIFiles()
	if err != nil {
		return nil, err
	}

	existingCert, err := extractCertificateFromPE(efiFiles["bootEFI"])
	if err != nil {
		return nil, err
	}

	// If the certificates match, no need for further updates.
	if va.Certs[0].Equal(existingCert) {
		return rawBuf, nil
	}

	// Use the first four "words" of the existing certificate's Subject field to determine if the variable
	// authority certificate we're considering is third-party or not. We can't rely on a simple whitelist of
	// either "our" expected certificates or third-party certificates.
	existingCertPrefix := strings.Join(strings.Split(existingCert.Subject.String(), " ")[:4], " ")

	// If this is a third-party certificate, there's nothing for us to do.
	if !strings.HasPrefix(va.Certs[0].Subject.String(), existingCertPrefix) {
		return rawBuf, nil
	}

	// There was a mismatch between the EFI stub's certificate and the certificate in the event log.
	// Try to get the expected certificate from the db.
	certs, _, err := GetCertificatesAndHashesFromVar("db")
	if err != nil {
		return nil, err
	}

	// Find the matching certificate.
	index := slices.IndexFunc(certs, func(c *x509.Certificate) bool {
		return c.Equal(existingCert)
	})
	if index < 0 {
		return nil, fmt.Errorf("failed to find matching certificate '%s' used by systemd-boot stub in EFI db variable", existingCert.Subject.String())
	}

	// Update the variable's contents with the expected certificate value.
	var newBuf bytes.Buffer

	_, err = newBuf.Write(v.VariableData[:16]) // The first 16 bytes are the signature owner GUID, which shouldn't change.
	if err != nil {
		return nil, err
	}

	_, err = newBuf.Write(certs[index].Raw) // Write the new certificate's contents.
	if err != nil {
		return nil, err
	}

	if newBuf.Len() != 16+len(certs[index].Raw) {
		return nil, fmt.Errorf("resulting buffer size (%d) != expected size (%d)", newBuf.Len(), 16+len(certs[index].Raw))
	}

	// Update in-memory values.
	v.Header.VariableDataLength = uint64(newBuf.Len()) // #nosec G115
	v.VariableData = newBuf.Bytes()

	// Get the updated buffer and use for PCR calculation.
	return v.Encode()
}

// extractCertificateFromPE returns the signing certificate from a given PE binary.
// Adapted from https://github.com/doowon/sigtool/blob/master/sigtool.go, released under Apache-2.0 license.
func extractCertificateFromPE(filename string) (*x509.Certificate, error) {
	peFile, err := pe.Open(filename)
	if err != nil {
		return nil, err
	}
	defer peFile.Close()

	var certSize int64

	var offset int64

	switch t := peFile.OptionalHeader.(type) {
	case *pe.OptionalHeader64:
		certSize = int64(t.DataDirectory[pe.IMAGE_DIRECTORY_ENTRY_SECURITY].Size) - 8
		offset = int64(t.DataDirectory[pe.IMAGE_DIRECTORY_ENTRY_SECURITY].VirtualAddress) + 8
	default:
		return nil, fmt.Errorf("file '%s' doesn't appear to be a 64bit signed PE", filename)
	}

	if certSize <= -8 || offset <= 8 {
		return nil, fmt.Errorf("file '%s' doesn't appear to be a valid signed PE", filename)
	}

	// #nosec G304
	rawFile, err := os.Open(filename)
	if err != nil {
		return nil, err
	}
	defer rawFile.Close()

	buf := make([]byte, certSize)

	readBytes, err := rawFile.ReadAt(buf, offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	} else if int64(readBytes) != certSize {
		return nil, fmt.Errorf("only read %d of %d expected bytes for certificate from PE '%s'", readBytes, certSize, filename)
	}

	pkcs, err := pkcs7.Parse(buf)
	if err != nil {
		return nil, err
	}

	if len(pkcs.Certificates) != 1 {
		return nil, fmt.Errorf("got %d certificates from PE '%s', expected exactly one", len(pkcs.Certificates), filename)
	}

	return pkcs.Certificates[0], nil
}

// extendPCRValue takes an existing pcr and extends it using the provided content.
func extendPCRValue(pcr []byte, content []byte, computeSHA256 bool) ([]byte, error) {
	hash := crypto.SHA256.New()

	_, err := hash.Write(pcr)
	if err != nil {
		return nil, err
	}

	if computeSHA256 {
		sum := sha256.Sum256(content)

		_, err := hash.Write(sum[:])
		if err != nil {
			return nil, err
		}
	} else {
		_, err := hash.Write(content)
		if err != nil {
			return nil, err
		}
	}

	return hash.Sum(nil), nil
}
