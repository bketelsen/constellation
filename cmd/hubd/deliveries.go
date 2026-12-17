package main

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/github"
	"github.com/bketelsen/constellation/internal/hub/checks"
	"github.com/bketelsen/constellation/internal/hub/delivery"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

// deliveries is the part of the Hub that takes labelled issues to pull requests.
type deliveries struct {
	app    *github.App
	engine *delivery.Engine
	intake *delivery.Intake
	pulls  *delivery.PullWatch
	looks  *delivery.Looks
	users  []string // the owner's on the tailnet
	chief  string   // the model of the chief, "" for none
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
	kinds := []runner.StepKind{runner.StepKindPlan, runner.StepKindCode, runner.StepKindReview, runner.StepKindAccept, runner.StepKindLook}
	for kind := range s.Models {
		if kind != chiefModels && !slices.Contains(kinds, runner.StepKind(kind)) {
			return nil, fmt.Errorf("%s: there is no step %q", path, kind)
		}
	}
	// In a fixed order, so that the same settings always give the same error.
	for _, k := range kinds {
		kind := string(k)
		for _, m := range s.Models[kind] {
			m, err := m.withDefault(runner.StepKind(kind), s.Providers)
			if err != nil {
				return nil, fmt.Errorf("%s: models for %s: %w", path, kind, err)
			}
			model, err := m.model()
			if err != nil {
				return nil, fmt.Errorf("%s: models for %s: %w", path, kind, err)
			}
			models[runner.StepKind(kind)] = append(models[runner.StepKind(kind)], model)
		}
	}
	chief, err := chiefModel(s.Models)
	if err != nil {
		return nil, fmt.Errorf("%s: models for %s: %w", path, chiefModels, err)
	}
	engine, err := delivery.New(delivery.Config{Store: db, GitHub: app, Clock: clock.Real{}, Logger: logger, Owner: s.Owner.Login, Check: checks.Change, Models: models, Wake: wake})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &deliveries{app, engine, &delivery.Intake{Engine: engine, Issues: app, Label: s.Label},
		delivery.NewPullWatch(db, app, clock.Real{}, logger), &delivery.Looks{Engine: engine, GitHub: app}, s.Owner.Tailnet, chief}, nil
}

func (d *deliveries) run(ctx context.Context, wg *sync.WaitGroup) {
	wg.Go(func() { _ = d.engine.Run(ctx) }) // it returns only when ctx ends
	wg.Go(func() { _ = d.intake.Run(ctx) })
	wg.Go(func() { d.pulls.Run(ctx) })
	wg.Go(func() { d.looks.Run(ctx) })
}
