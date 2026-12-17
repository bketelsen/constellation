package main

import (
	"cmp"
	"errors"
	"fmt"

	"github.com/bketelsen/constellation/internal/hub/delivery"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
)

// vendors are the makers of the models that a vendor's own program uses.
var vendors = map[sidecar.ModelKind]string{sidecar.ModelKindClaude: "anthropic", sidecar.ModelKindCodex: "openai"}

// withDefault names the model of an entry without an id: the default of its provider for this
// kind of step. The plan and the look take the model for code, and the steward's check (accept) the one
// for reviews. An entry with an id is left as it is.
func (m modelSettings) withDefault(kind runner.StepKind, providers map[string]providerSettings) (modelSettings, error) {
	if m.ID != "" {
		return m, nil
	}
	if _, own := vendors[sidecar.ModelKind(m.Runtime)]; m.Runtime != "" && !own && m.Runtime != string(sidecar.ModelKindPi) {
		return m, fmt.Errorf("there is no runtime %q: it is claude, codex or pi", m.Runtime)
	}
	name, field := cmp.Or(m.Runtime, m.Provider), "code"
	if m.Runtime == string(sidecar.ModelKindPi) {
		name = m.Provider
	}
	if kind == runner.StepKindReview || kind == runner.StepKindAccept {
		field = "review"
	}
	if name == "" {
		return m, errors.New("a model needs an id, or a provider with a default")
	}
	p, ok := providers[name]
	if !ok {
		return m, fmt.Errorf("a model needs an id: provider %q has no default, and is not in providers", name)
	}
	if _, own := vendors[sidecar.ModelKind(m.Provider)]; own && m.Runtime == string(sidecar.ModelKindPi) {
		return m, fmt.Errorf("pi has no provider %q: it is a program of its own", m.Provider)
	}
	if m.Runtime != "" && m.Runtime != string(sidecar.ModelKindPi) && m.Provider != "" || m.Vendor != "" && m.Vendor != p.Vendor {
		return m, fmt.Errorf("an entry for provider %q that names no id has no vendor of its own and no other provider", name)
	}
	if m.ID = map[string]string{"code": p.Code, "review": p.Review}[field]; m.ID == "" {
		return m, fmt.Errorf("provider %q has no default model for %s: set providers.%s.%s, or name an id", name, field, name, field)
	}
	if _, own := vendors[sidecar.ModelKind(name)]; own {
		m.Runtime, m.Provider, m.Vendor = name, "", ""
	} else {
		m.Runtime, m.Provider, m.Vendor = "", name, p.Vendor
	}
	return m, nil
}

func (m modelSettings) model() (delivery.Model, error) {
	kind := sidecar.ModelKind(cmp.Or(m.Runtime, string(sidecar.ModelKindPi)))
	vendor, own := vendors[kind]
	switch {
	case m.ID == "":
		return delivery.Model{}, errors.New("a model needs an id")
	case own && (m.Vendor != "" || m.Provider != ""):
		return delivery.Model{}, fmt.Errorf("a model of %s has no vendor and no provider here: they are always the same", kind)
	case own:
		return delivery.Model{Vendor: vendor, Model: sidecar.Model{Kind: kind, ID: &m.ID}}, nil
	case kind != sidecar.ModelKindPi:
		return delivery.Model{}, fmt.Errorf("there is no runtime %q: it is claude, codex or pi", kind)
	case m.Vendor == "" || m.Provider == "":
		return delivery.Model{}, errors.New("a model of pi needs a vendor and a provider")
	}
	return delivery.Model{Vendor: m.Vendor, Model: sidecar.Model{Kind: kind, Provider: &m.Provider, ID: &m.ID}}, nil
}

// chiefModels is the name in models for the chief, which is no step of a delivery.
const chiefModels = "chief"

// chiefModel returns the model of the chief, "" when the settings have none. It is always one of
// Claude Code (ADR-0030), and has an id: no default of a step takes its place.
func chiefModel(models map[string][]modelSettings) (string, error) {
	list, ok := models[chiefModels]
	if !ok {
		return "", nil
	}
	if len(list) != 1 || list[0].Runtime != string(sidecar.ModelKindClaude) || list[0].ID == "" || list[0].Vendor != "" || list[0].Provider != "" {
		return "", errors.New(`the chief has exactly one model, such as {"runtime": "claude", "id": "sonnet"}`)
	}
	return list[0].ID, nil
}

// checkProviders refuses a vendor for a program, whose vendor is known, and a provider of pi
// without one.
func checkProviders(providers map[string]providerSettings) error {
	for name, p := range providers {
		_, own := vendors[sidecar.ModelKind(name)]
		switch {
		case own && p.Vendor != "":
			return fmt.Errorf("provider %s has no vendor here: it is always the same", name)
		case !own && p.Vendor == "":
			return fmt.Errorf("provider %s of pi needs a vendor", name)
		}
	}
	return nil
}
