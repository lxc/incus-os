package main

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"

	apiseed "github.com/lxc/incus-os/incus-osd/api/seed"
)

// formatSection properly indents a text section.
func formatSection(header string, content string) string {
	var out strings.Builder

	// Add section header
	if header != "" {
		_, _ = out.WriteString(header + ":\n")
	}

	// Indent the content
	for line := range strings.SplitSeq(content, "\n") {
		if line != "" {
			_, _ = out.WriteString("  ")
		}

		_, _ = out.WriteString(line + "\n")
	}

	if header != "" {
		// Section separator (when rendering a full section
		_, _ = out.WriteString("\n")

		return out.String()
	}

	// Remove last newline when rendering partial section
	return strings.TrimSuffix(out.String(), "\n")
}

// seedTarget returns the struct that a given seed file gets parsed into.
func seedTarget(name string) any {
	switch name {
	case "applications":
		return &apiseed.Applications{}
	case "incus":
		return &apiseed.Incus{}
	case "install":
		return &apiseed.Install{}
	case "kernel":
		return &apiseed.Kernel{}
	case "migration-manager":
		return &apiseed.MigrationManager{}
	case "network":
		return &apiseed.Network{}
	case "operations-center":
		return &apiseed.OperationsCenter{}
	case "provider":
		return &apiseed.Provider{}
	case "security":
		return &apiseed.Security{}
	case "services":
		return &apiseed.Services{}
	case "storage":
		return &apiseed.Storage{}
	case "update":
		return &apiseed.Update{}
	default:
		return nil
	}
}

// loadSeed reads a seed tar archive and validates each of its seed files.
func loadSeed(filename string) ([]byte, error) {
	// #nosec G304
	buf, err := os.ReadFile(filename)
	if err != nil {
		return nil, err
	}

	seen := []string{}

	tr := tar.NewReader(bytes.NewReader(buf))

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			return nil, fmt.Errorf("seed '%s' isn't a valid tar archive: %w", filename, err)
		}

		// Some invocations of tar include an entry for the top-level directory.
		name := path.Clean(hdr.Name)
		if name == "." {
			continue
		}

		if hdr.Typeflag != tar.TypeReg || strings.Contains(name, "/") {
			return nil, fmt.Errorf("seed '%s' must only contain top-level files, found '%s'", filename, hdr.Name)
		}

		ext := path.Ext(name)
		seedName := strings.TrimSuffix(name, ext)

		target := seedTarget(seedName)
		if target == nil || !slices.Contains([]string{".json", ".yaml", ".yml"}, ext) {
			return nil, fmt.Errorf("seed '%s' contains unsupported file '%s'", filename, name)
		}

		if slices.Contains(seen, seedName) {
			return nil, fmt.Errorf("seed '%s' contains more than one '%s' file", filename, seedName)
		}

		seen = append(seen, seedName)

		err = validateSeedFile(tr, ext, target)
		if err != nil {
			// An empty install file is valid and triggers an install with the defaults.
			if seedName == "install" && errors.Is(err, io.EOF) {
				continue
			}

			return nil, fmt.Errorf("seed '%s' has an invalid '%s': %w", filename, name, err)
		}
	}

	if len(seen) == 0 {
		return nil, fmt.Errorf("seed '%s' doesn't contain any seed file", filename)
	}

	return buf, nil
}

// validateSeedFile strictly parses a seed file, the same way it gets parsed at install time.
func validateSeedFile(r io.Reader, ext string, target any) error {
	if ext == ".json" {
		decoder := json.NewDecoder(r)
		decoder.DisallowUnknownFields()

		return decoder.Decode(target)
	}

	loader, err := yaml.NewLoader(r, yaml.WithKnownFields())
	if err != nil {
		return err
	}

	return loader.Load(target)
}
