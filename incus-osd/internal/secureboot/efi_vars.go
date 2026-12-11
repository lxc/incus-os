package secureboot

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/binary"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/lxc/incus/v7/shared/subprocess"

	incusoscerts "github.com/lxc/incus-os/incus-osd/certs"
	"github.com/lxc/incus-os/incus-osd/internal/state"
	"github.com/lxc/incus-os/incus-osd/internal/util"
)

// espKeysPath is where certificates are offered for manual enrollment.
const espKeysPath = "/boot/keys"

// Systems managed by Operations Center frequently have their SecureBoot state queried. If such a system
// also has a bad certificate in the PK, KEK, db, or dbx variables, the log quickly gets spammed by
// repeated warnings. So, suppress those warnings after three notifications. In theory we could setup a
// custom log handler for slog, but that seems a bit overkill for just this one use case.
var numCertWarnings = 0

// GetCertificatesAndHashesFromVar returns a list of certificates and hashes currently in a given EFI variable.
func GetCertificatesAndHashesFromVar(varName string) ([]*x509.Certificate, [][]byte, error) {
	var certs []*x509.Certificate

	var hashes [][]byte

	// Determine Secure Boot state.
	sbEnabled, err := Enabled()
	if err != nil {
		return nil, nil, err
	}

	if sbEnabled {
		// In normal operation, Secure Boot will be enabled and we can
		// directly fetch certificates and hashes from a trusted EFI variable.
		val, err := util.ReadEFIVariable(varName)
		if err != nil {
			return nil, nil, err
		}

		certList, h, err := parseEfiSignatureList(val)
		if err != nil {
			return nil, nil, err
		}

		// Check for and report if any certificate failed to parse.
		for i, certInfo := range certList {
			if certInfo.err != nil {
				slog.Warn(fmt.Sprintf("Failed to parse Secure Boot variable '%s' certificate at index %d: %s", varName, i, certInfo.err.Error()))

				continue
			}

			certs = append(certs, certInfo.cert)
		}

		// Pass through any hashes that have been manually enrolled by the system administrator.
		hashes = h
	} else {
		// When Secure Boot is disabled, rely on any certificates baked into the IncusOS daemon.
		// Since the executable is part of the usr-verity image, it is read-only and the verity
		// image has been verified both during install/upgrade as well as boot-time checks against
		// the TPM event log. Therefore it should to be relatively safe to trust the contents.
		embeddedCerts, err := incusoscerts.GetEmbeddedCertificates()
		if err != nil {
			return nil, nil, err
		}

		switch varName {
		case "PK":
			certs = []*x509.Certificate{embeddedCerts.SecureBootCertificates.PK}
		case "KEK":
			certs = embeddedCerts.SecureBootCertificates.KEK
		case "db":
			certs = embeddedCerts.SecureBootCertificates.DB
		case "dbx":
			certs = embeddedCerts.SecureBootCertificates.DBX
		default:
			return nil, nil, errors.New("unable to get SecureBoot certificates from daemon for variable " + varName)
		}
	}

	// Some consumer-grade manufacturers ship invalid Secure Boot certificates. Unfortunately, sometimes
	// they are required for hardware such as storage or video cards to work. Since they are already in
	// the PK/KEK/db EFI variable we still process them, but log a warning each time we do.
	//
	// To prevent spamming the system logs and TUI, after three rounds of warnings, don't print any further
	// ones until the system is restarted.
	printedWarning := false

	if numCertWarnings < 3 {
		for _, cert := range certs {
			if cert.SerialNumber.Sign() < 0 {
				slog.Warn(fmt.Sprintf("Secure Boot variable '%s' contains invalid certificate '%s': serial number is negative", varName, cert.Subject))

				printedWarning = true
			}

			switch publicKey := cert.PublicKey.(type) {
			case *rsa.PublicKey:
				if publicKey.Size()*8 > 2048 {
					slog.Warn(fmt.Sprintf("Secure Boot variable '%s' contains invalid certificate '%s': RSA key length %d is greater than 2048 bits", varName, cert.Subject, publicKey.Size()*8))

					printedWarning = true
				}
			default:
				slog.Warn(fmt.Sprintf("Secure Boot variable '%s' contains invalid certificate '%s': expected a RSA key, got %s", varName, cert.Subject, cert.PublicKeyAlgorithm))

				printedWarning = true
			}
		}
	}

	if printedWarning {
		numCertWarnings++

		if numCertWarnings == 3 {
			slog.Warn("Further warnings about invalid Secure Boot certificates will be suppressed until next reboot")
		}
	}

	return certs, hashes, nil
}

// UpdateSecureBootCerts takes a given tar archive and applies any SecureBoot KEK, db, or dbx
// updates that are not yet present on the current system.
func UpdateSecureBootCerts(ctx context.Context, s *state.State, tarArchive string) (bool, error) {
	// Only a single EFI variable update can be awaiting confirmation.
	if s.SecureBoot.Pending.Variable != "" {
		return false, ErrPendingUpdate
	}

	kekUpdates := make(map[string][]byte)
	dbUpdates := make(map[string][]byte)
	dbxUpdates := make(map[string][]byte)

	// Determine Secure Boot state.
	sbEnabled, err := Enabled()
	if err != nil {
		return false, err
	}

	if !sbEnabled {
		return false, errors.New("Secure Boot is disabled, refusing to attempt a certificate update") //nolint:staticcheck
	}

	// #nosec G304
	archive, err := os.Open(tarArchive)
	if err != nil {
		return false, err
	}
	defer archive.Close()

	// Iterate through each update in the tar archive.
	tr := tar.NewReader(archive)
	for {
		header, err := tr.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}

			return false, err
		}

		// Only consider signed SecureBoot variable updates.
		if !strings.HasSuffix(header.Name, ".auth") {
			continue
		}

		if header.Size > 8192 {
			return false, fmt.Errorf("file '%s' is greater than 8192 bytes, rejecting update", header.Name)
		}

		// Filenames are of the format db_71CA141362BFE014F290119630C536451D575064C6336BEB0DF871F67E5323A8.auth.
		parts := strings.Split(header.Name, "_")
		if len(parts) != 2 {
			return false, fmt.Errorf("invalid filename '%s', rejecting update", header.Name)
		}

		fingerprint := strings.TrimSuffix(parts[1], ".auth")
		buf := make([]byte, header.Size)

		n, err := tr.Read(buf)
		if err != nil && !errors.Is(err, io.EOF) {
			return false, err
		} else if int64(n) != header.Size {
			return false, fmt.Errorf("only read %d of %d bytes for file '%s'", n, header.Size, header.Name)
		}

		switch parts[0] {
		case "KEK":
			kekUpdates[fingerprint] = buf
		case "db":
			dbUpdates[fingerprint] = buf
		case "dbx":
			dbxUpdates[fingerprint] = buf
		default:
			return false, fmt.Errorf("unsupported SecureBoot variable update type '%s'", parts[0])
		}
	}

	// Apply any updates in order: KEK, then db, then dbx.
	needsReboot, err := applySecureBootUpdates(ctx, s, "KEK", kekUpdates)
	if err != nil {
		return needsReboot, err
	} else if needsReboot {
		return true, nil
	}

	needsReboot, err = applySecureBootUpdates(ctx, s, "db", dbUpdates)
	if err != nil {
		return needsReboot, err
	} else if needsReboot {
		return true, nil
	}

	needsReboot, err = applySecureBootUpdates(ctx, s, "dbx", dbxUpdates)
	if err != nil {
		return needsReboot, err
	} else if needsReboot {
		return true, nil
	}

	return false, nil
}

func applySecureBootUpdates(ctx context.Context, s *state.State, varName string, newCerts map[string][]byte) (bool, error) {
	existingCerts, _, err := GetCertificatesAndHashesFromVar(varName)
	if err != nil {
		return false, fmt.Errorf("failed to read EFI variable %q: %w", varName, err)
	}

	for certFingerprint, certContents := range newCerts {
		certFingerprintBytes, err := hex.DecodeString(certFingerprint)
		if err != nil {
			return false, err
		}

		if slices.ContainsFunc(existingCerts, func(c *x509.Certificate) bool {
			cFingerprint := sha256.Sum256(c.Raw)

			return bytes.Equal(certFingerprintBytes, cFingerprint[:])
		}) {
			// This update is already present on the system, so nothing to do.
			continue
		}

		// Gather what's needed to enroll the certificate manually should the firmware drop the update.
		pending, err := newPendingUpdate(varName, certFingerprintBytes, certContents)
		if err != nil {
			return false, err
		}

		slog.InfoContext(ctx, "Appending certificate SHA256:"+certFingerprint+" to EFI variable "+varName)

		// Create a temp file for efi-updatevar to read from.
		f, err := os.CreateTemp("", "incus-os-sb-update")
		if err != nil {
			return false, err
		}
		defer os.Remove(f.Name()) //nolint:revive

		_, err = f.Write(certContents)
		if err != nil {
			return false, err
		}

		err = f.Close()
		if err != nil {
			return false, err
		}

		err = appendEFIVarUpdate(ctx, f.Name(), varName)
		if err != nil {
			if varName != "KEK" {
				return false, err
			}

			slog.WarnContext(ctx, "Failed to automatically apply KEK update, likely because a custom PK is configured")

			continue
		}

		slog.InfoContext(ctx, "Successfully updated EFI variable")

		// Track the update until the next boot confirms the firmware kept it.
		eventLog, err := GetValidatedTPMEventLog()
		if err != nil {
			return true, err
		}

		newPCR7, err := computeNewPCR7Value(eventLog)
		if err != nil {
			return true, err
		}

		pending.ExpectedPCR7 = hex.EncodeToString(newPCR7)
		s.SecureBoot.Pending = *pending

		err = s.Save()
		if err != nil {
			return true, err
		}

		// After applying a SecureBoot update, we need to restart before applying the next (if any).
		return true, nil
	}

	return false, nil
}

// appendEFIVarUpdate takes a pre-signed (.auth) EFI variable update, appends it
// to the current EFI value, and then adds a TPM binding for the PCR7 value
// expected on next boot. The existing bindings are kept as some firmware
// drops variable updates made at runtime.
//
// NOTE: This function should never be called if Secure Boot is disabled, so the encryption
// binding logic doesn't include PCR4.
func appendEFIVarUpdate(ctx context.Context, efiUpdateFile string, varName string) error {
	// Verify the file exists.
	_, err := os.Stat(efiUpdateFile)
	if err != nil {
		return err
	}

	// When updating the list of revoked certificates, ensure neither of the UKIs are signed
	// with it, otherwise we'd brick on a reboot with the affected UKI(s).
	if varName == "dbx" {
		err := checkDbxUpdateWouldBrickUKI(efiUpdateFile)
		if err != nil {
			return err
		}
	}

	// Get and verify the current PCR7 state.
	eventLog, err := GetValidatedTPMEventLog()
	if err != nil {
		return err
	}

	// By default, sysfs mounts EFI variables with the immutable attribute set. We need to remove it prior to appending the update.
	efiVarPath, err := util.EfiVariableToFilename(varName)
	if err != nil {
		return err
	}

	_, err = os.Stat(efiVarPath)
	if err == nil {
		_, err = subprocess.RunCommandContext(ctx, "chattr", "-i", efiVarPath)
		if err != nil {
			return err
		}
	}

	// Apply the EFI variable update.
	_, err = subprocess.RunCommandContext(ctx, "efi-updatevar", "-a", "-f", efiUpdateFile, varName)
	if err != nil {
		if strings.Contains(err.Error(), "wrong filesystem permissions") {
			// Internally, if an EFI update doesn't apply (such as when signed by an untrusted certificate),
			// EACCES is returned and ultimately is reported as a file system error, which is a bit
			// confusing, so return a nicer error message.
			return fmt.Errorf("failed to apply %s update, likely due to a bad/untrusted signature", varName)
		}

		return err
	}

	// Compute the new expected PCR7 value on next boot.
	newPCR7, err := computeNewPCR7Value(eventLog)
	if err != nil {
		return err
	}

	// Add a binding for the new PCR7 value to the LUKS-encrypted volumes.
	return enrollTPMBindings(ctx, pcrBindingArgument(nil, newPCR7, nil), false)
}

// checkDbxUpdateWouldBrickUKI checks if a proposed dbx update would invalidate a signed UKI
// currently present on the system, resulting in a bricked boot.
func checkDbxUpdateWouldBrickUKI(dbxFilePath string) error {
	// Get the pending dbx update certificate from signed .auth file.
	// #nosec G304
	dbxFile, err := os.Open(dbxFilePath)
	if err != nil {
		return err
	}
	defer dbxFile.Close()

	buf, err := io.ReadAll(dbxFile)
	if err != nil {
		return err
	}

	certList, err := parseAuthCertificates(buf)
	if err != nil {
		return err
	} else if len(certList) != 1 {
		return fmt.Errorf("expected exactly one certificate in dbx update, got %d", len(certList))
	}

	if certList[0].err != nil {
		return errors.New("Failed to parse dbx certificate: " + certList[0].err.Error())
	}

	publicKeyDer, err := x509.MarshalPKIXPublicKey(certList[0].cert.PublicKey)
	if err != nil {
		return err
	}

	publicKeyBlock := pem.Block{
		Type:  "PUBLIC KEY",
		Bytes: publicKeyDer,
	}

	// Check each UKI image.
	ukis, err := os.ReadDir("/boot/EFI/Linux/")
	if err != nil {
		return err
	}

	for _, uki := range ukis {
		ukiFile := filepath.Join("/boot/EFI/Linux/", uki.Name())

		ukiPubKey, err := getPublicKeyFromUKI(ukiFile)
		if err != nil {
			return err
		}

		if bytes.Equal(pem.EncodeToMemory(&publicKeyBlock), ukiPubKey) {
			return fmt.Errorf("unable to apply dbx update, since UKI image '%s' is signed by the key which would be revoked", ukiFile)
		}
	}

	return nil
}

// parseAuthCertificates returns the certificates from a signed (.auth) EFI variable update.
func parseAuthCertificates(buf []byte) ([]parsedSignatureList, error) {
	// .auth files have a EFI_VARIABLE_AUTHENTICATION_2 header before the EFI signature list.
	// The first 16 bytes are EFI_TIME, followed by WIN_CERTIFICATE. The first four bytes of
	// WIN_CERTIFICATE are the total size of the header including the PKCS7 certificate data.
	// So the proper offset to the start of the EFI signature list is 16 + WIN_CERTIFICATE->dwLength.
	if len(buf) < 20 {
		return nil, errors.New("truncated EFI variable update")
	}

	offset := 16 + uint64(binary.LittleEndian.Uint32(buf[16:20]))
	if offset > uint64(len(buf)) {
		return nil, errors.New("truncated EFI variable update")
	}

	certList, _, err := parseEfiSignatureList(buf[offset:])

	return certList, err
}

// espCertificateName returns the ESP file name used to offer a certificate for manual enrollment.
func espCertificateName(varName string, cert *x509.Certificate) string {
	// The file name is derived from the subject, such as "Incus OS - Secure Boot 2026 R1" or "Incus OS - Secure Boot KEK R1".
	_, suffix, found := strings.Cut(cert.Subject.CommonName, " - Secure Boot ")
	if !found {
		return ""
	}

	name := strings.Join(strings.Fields(suffix), "-")
	if name == "" || strings.Contains(name, "/") {
		return ""
	}

	switch varName {
	case "PK", "KEK":
		// The subject of those certificates may not include the variable name.
		if !strings.HasPrefix(name, varName+"-") {
			name = varName + "-" + name
		}
	case "db":
		name = "DB-" + name
	case "dbx":
		name = "DBX-" + name
	default:
		return ""
	}

	return "secureboot-" + name + ".der"
}

// SyncESPCertificates writes any missing embedded Secure Boot certificate to the ESP for manual enrollment.
func SyncESPCertificates() error {
	embeddedCerts, err := incusoscerts.GetEmbeddedCertificates()
	if err != nil {
		return err
	}

	err = os.MkdirAll(espKeysPath, 0o755)
	if err != nil {
		return err
	}

	// Track the certificates already on the ESP, whatever their file name.
	existing := map[string]string{}

	paths, err := filepath.Glob(filepath.Join(espKeysPath, "*.der"))
	if err != nil {
		return err
	}

	for _, path := range paths {
		content, err := os.ReadFile(path) // #nosec G304
		if err != nil {
			return err
		}

		existing[string(content)] = path
	}

	// Use the embedded certificates so the keys are available even before they get enrolled.
	sbCerts := embeddedCerts.SecureBootCertificates
	certsByVar := map[string][]*x509.Certificate{
		"KEK": sbCerts.KEK,
		"db":  sbCerts.DB,
		"dbx": sbCerts.DBX,
	}

	if sbCerts.PK != nil {
		certsByVar["PK"] = []*x509.Certificate{sbCerts.PK}
	}

	for _, varName := range []string{"PK", "KEK", "db", "dbx"} {
		for _, cert := range certsByVar[varName] {
			name := espCertificateName(varName, cert)
			if name == "" {
				continue
			}

			existingPath, ok := existing[string(cert.Raw)]

			// Don't offer revoked certificates for enrollment in db.
			if varName == "dbx" && ok && strings.HasPrefix(filepath.Base(existingPath), "secureboot-DB-") {
				err := os.Remove(existingPath)
				if err != nil {
					return err
				}

				ok = false
			}

			if ok {
				continue
			}

			path := filepath.Join(espKeysPath, name)

			err = os.WriteFile(path, cert.Raw, 0o644) // #nosec G306
			if err != nil {
				return err
			}

			existing[string(cert.Raw)] = path
		}
	}

	return nil
}

// ClearIncusOSInstallComplete removes the "IncusOSInstallComplete" UEFI variable, if it exists.
func ClearIncusOSInstallComplete(ctx context.Context) error {
	_, err := subprocess.RunCommandContext(ctx, "chattr", "-i", "/sys/firmware/efi/efivars/IncusOSInstallComplete-12f075e0-2d07-493d-811a-00920a72c04c")
	if err == nil {
		err := os.Remove("/sys/firmware/efi/efivars/IncusOSInstallComplete-12f075e0-2d07-493d-811a-00920a72c04c")
		if err != nil {
			return err
		}
	}

	return nil
}
