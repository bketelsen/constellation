package vendors

import (
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/bketelsen/constellation/pkg/jsonint"
)

// ReadKeys reads the API keys of pi's file auth.json, by model provider. The sign-in to a
// plan that pi can also have there is left out: a plan is used only through its vendor's own
// program. Without the file there are no keys.
func ReadKeys(path string) (map[string]string, error) {
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s can be read by other users (%v)", path, info.Mode())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var entries map[string]struct{ Type, Key string }
	if jsonint.Unmarshal(raw, &entries) != nil {
		return nil, fmt.Errorf("%s has no list of keys by provider", path) // the parser's error can quote a key
	}
	keys := map[string]string{}
	for provider, entry := range entries {
		if entry.Type == "api_key" && entry.Key != "" {
			keys[provider] = entry.Key
		}
	}
	return keys, nil
}
