package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// deliverySettings is the file of hubd serve -deliveries.
type deliverySettings struct {
	// Owner is the login on GitHub of the one person whose label starts work.
	Owner string `json:"owner"`
	// Label is the label that starts work, ready-for-agent by default.
	Label string `json:"label"`
	App   struct {
		ID int64 `json:"id"`
		// Key is the file with the App's private key. It counts from the folder of the
		// settings.
		Key string `json:"key"`
	} `json:"app"`
	// Models has the models for each kind of step, the preferred one first.
	Models map[string][]modelSettings `json:"models"`
}

type modelSettings struct {
	Vendor   string `json:"vendor"`
	Provider string `json:"provider"`
	ID       string `json:"id"`
}

// readDeliverySettings refuses a misspelled name, because it would silently do nothing.
func readDeliverySettings(path string) (s deliverySettings, err error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return s, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return s, fmt.Errorf("%s: %w", path, err)
	}
	if s.Owner == "" || s.App.ID == 0 || s.App.Key == "" {
		return s, fmt.Errorf("%s: %w", path, errors.New("owner, app.id and app.key are required"))
	}
	s.Label = cmp.Or(s.Label, "ready-for-agent")
	if !filepath.IsAbs(s.App.Key) {
		s.App.Key = filepath.Join(filepath.Dir(path), s.App.Key)
	}
	return s, nil
}
