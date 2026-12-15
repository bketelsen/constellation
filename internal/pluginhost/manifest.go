package pluginhost

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/bketelsen/constellation/internal/yamljson"
	"github.com/bketelsen/constellation/pkg/schema/plugin"
	"github.com/bketelsen/constellation/pkg/wire"
)

// ManifestFile is the name of the manifest in a plugin's directory.
const ManifestFile = "plugin.yaml"

const maxManifestBytes = 64 << 10

// Package is a plugin's directory with its manifest.
type Package struct {
	Dir      string // absolute
	Raw      []byte // the manifest as the file has it
	Manifest plugin.Manifest
}

// Read reads the manifest of the plugin in a directory. It fails when the
// manifest breaks the contract or wants something that this Hub does not have.
func Read(dir string) (Package, error) {
	raw, err := readManifest(dir)
	if err != nil {
		return Package{}, err
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		return Package{}, err
	}
	p, err := parse(dir, raw)
	if err == nil {
		err = p.supported()
	}
	if err != nil {
		return Package{}, fmt.Errorf("%s: %w", ManifestFile, err)
	}
	return p, nil
}

func readManifest(dir string) ([]byte, error) {
	path := filepath.Join(dir, ManifestFile)
	// A device or a pipe could keep the Hub waiting.
	if info, err := os.Stat(path); err != nil {
		return nil, err
	} else if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close() //nolint:errcheck // only read
	raw, err := io.ReadAll(io.LimitReader(f, maxManifestBytes+1))
	if err == nil && len(raw) > maxManifestBytes {
		err = fmt.Errorf("%s is larger than %d bytes", path, maxManifestBytes)
	}
	return raw, err
}

// parse reads a manifest through the contract.
func parse(dir string, raw []byte) (Package, error) {
	p := Package{Dir: dir, Raw: raw}
	document, err := yamljson.ToJSON(raw)
	if err == nil {
		err = wire.Plugin.Decode(document, &p.Manifest)
	}
	return p, err
}

// Digest names the exact manifest, so an approval can say which one it means.
func (p Package) Digest() string {
	sum := sha256.Sum256(p.Raw)
	return hex.EncodeToString(sum[:])
}

// supported refuses a manifest that asks for what this Hub cannot give, so that
// nobody relies on a part of a plugin that never runs.
func (p Package) supported() error {
	m := p.Manifest
	if _, _, err := p.program(); err != nil {
		return err
	}
	for _, point := range m.Provides {
		if point != plugin.ExtensionPointSubscriber {
			return fmt.Errorf("provides %s: this Hub has only the extension point subscriber", point)
		}
	}
	if len(m.Subscribes) > 0 && !slices.Contains(m.Provides, plugin.ExtensionPointSubscriber) {
		return errors.New("subscribes needs subscriber in provides")
	}
	if m.Permissions == nil {
		return nil
	}
	for _, permission := range m.Permissions.Hub {
		if !offered(permission) {
			return fmt.Errorf("permission %s: this Hub has no API for it", permission)
		}
	}
	if len(m.Permissions.Secrets) > 0 {
		return errors.New("permissions.secrets: this Hub cannot hand over secrets yet, so the plugin would run without them")
	}
	return nil
}

// program returns the program's path and its arguments. The program is a file
// below the plugin's directory, never one that the PATH happens to have.
func (p Package) program() (path string, args []string, err error) {
	words := strings.Fields(p.Manifest.Command)
	if len(words) == 0 {
		return "", nil, errors.New("command names no program")
	}
	if !filepath.IsLocal(words[0]) {
		return "", nil, fmt.Errorf("command %q: the program must be in the plugin's directory", words[0])
	}
	return filepath.Join(p.Dir, words[0]), words[1:], nil
}
