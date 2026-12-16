package main

import (
	"cmp"
	"errors"
	"fmt"

	"github.com/bketelsen/constellation/internal/hub/delivery"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
)

// vendors are the makers of the models that a vendor's own program uses.
var vendors = map[sidecar.ModelKind]string{sidecar.ModelKindClaude: "anthropic", sidecar.ModelKindCodex: "openai"}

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
