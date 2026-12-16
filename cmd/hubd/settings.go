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
	// Owner is the one person whose label starts work, with the login and the id of the
	// account at GitHub. The login can change hands, the id cannot.
	Owner struct {
		Login string `json:"login"`
		ID    int64  `json:"id"`
		// Tailnet has the owner's users on the tailnet, such as ann@example.com. Only their
		// devices can open the web app there.
		Tailnet []string `json:"tailnet"`
	} `json:"owner"`
	// Label is the label that starts work, ready-for-agent by default.
	Label string `json:"label"`
	App   struct {
		ID int64 `json:"id"`
		// Key is the file with the App's private key. It counts from the folder of the
		// settings.
		Key string `json:"key"`
	} `json:"app"`
	// Providers says for each provider which model codes and which one reviews. "claude" and
	// "codex" are the programs of the vendors; any other name is a provider of pi.
	Providers map[string]providerSettings `json:"providers"`
	// Models has the models for each kind of step, the preferred one first.
	Models map[string][]modelSettings `json:"models"`
}

// providerSettings has the default models of one provider. A provider without one for a kind
// of step has none: no vendor default takes its place.
type providerSettings struct {
	// Vendor says who made the models of a provider of pi. It must be left out for claude
	// and codex, whose vendors are known.
	Vendor string `json:"vendor"`
	// Code is the model for code, and for the plan. Review is the model for reviews, and for
	// the steward's check of the result.
	Code   string `json:"code"`
	Review string `json:"review"`
}

// modelSettings is a model of Claude Code or Codex, with its runtime and id, or one of pi,
// with its vendor, provider and id. Without an id it is the default of its provider (the
// runtime, or else the provider) for the kind of step that lists it.
type modelSettings struct {
	Runtime  string `json:"runtime"`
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
	if s.Owner.Login == "" || s.Owner.ID == 0 || s.App.ID == 0 || s.App.Key == "" {
		return s, fmt.Errorf("%s: %w", path, errors.New("owner.login, owner.id, app.id and app.key are required"))
	}
	if err := checkProviders(s.Providers); err != nil {
		return s, fmt.Errorf("%s: %w", path, err)
	}
	s.Label = cmp.Or(s.Label, "ready-for-agent")
	if !filepath.IsAbs(s.App.Key) {
		s.App.Key = filepath.Join(filepath.Dir(path), s.App.Key)
	}
	return s, nil
}
