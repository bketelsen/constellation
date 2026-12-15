package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/github"
	"github.com/bketelsen/constellation/internal/hub/delivery"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
)

// deliveries is the part of the Hub that takes labelled issues to pull requests.
type deliveries struct {
	app    *github.App
	engine *delivery.Engine
	intake *delivery.Intake
}

// newDeliveries reads the settings. api is the address of GitHub's API, "" for github.com.
func newDeliveries(db *store.Store, path, api string, wake func(), logger *slog.Logger) (*deliveries, error) {
	s, err := readDeliverySettings(path)
	if err != nil {
		return nil, err
	}
	key, err := github.ReadKey(s.App.Key)
	if err != nil {
		return nil, err
	}
	app, err := github.New(s.App.ID, key, github.Owner{Login: s.Owner.Login, ID: s.Owner.ID}, api, clock.Real{})
	if err != nil {
		return nil, err
	}
	models := map[runner.StepKind][]delivery.Model{}
	kinds := []runner.StepKind{runner.StepKindPlan, runner.StepKindCode, runner.StepKindReview, runner.StepKindAccept}
	for kind, list := range s.Models {
		if !slices.Contains(kinds, runner.StepKind(kind)) {
			return nil, fmt.Errorf("%s: there is no step %q", path, kind)
		}
		for _, m := range list {
			if m.Provider == "" || m.ID == "" {
				return nil, fmt.Errorf("%s: a model for %s needs a provider and an id", path, kind)
			}
			models[runner.StepKind(kind)] = append(models[runner.StepKind(kind)],
				delivery.Model{Vendor: m.Vendor, Model: sidecar.Model{Kind: sidecar.ModelKindPi, Provider: &m.Provider, ID: &m.ID}})
		}
	}
	engine, err := delivery.New(delivery.Config{Store: db, GitHub: app, Clock: clock.Real{}, Logger: logger, Owner: s.Owner.Login, Check: noCheck, Models: models, Wake: wake})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &deliveries{app, engine, &delivery.Intake{Engine: engine, Issues: app, Label: s.Label}}, nil
}

// noCheck stops each delivery before its pull request: the checks of a diff are not built
// yet, and nothing may pass without them.
func noCheck(context.Context, store.Delivery, delivery.Diff) (string, runner.Findings, error) {
	return "", nil, errors.New("this Hub cannot check a change yet")
}

func (d *deliveries) run(ctx context.Context, wg *sync.WaitGroup) {
	wg.Go(func() { _ = d.engine.Run(ctx) }) // it returns only when ctx ends
	wg.Go(func() { _ = d.intake.Run(ctx) })
}
