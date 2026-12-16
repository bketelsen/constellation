package store_test

import (
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/bketelsen/constellation/internal/hub/store"
)

// The database keeps who turned which rule on and off, and takes no rule for risky changes.
func TestMergeRulesAreKept(t *testing.T) {
	s, path, d := admitted(t)
	for _, upTo := range []string{"L3", "L4", ""} {
		if err := s.SetMergeRule(ctx, store.MergeRule{Repo: "Acme/Web", Base: "main", UpTo: upTo, Browser: "phone" + upTo}, store.Change{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetMergeRule(ctx, store.MergeRule{Repo: "acme/web", Base: "main", UpTo: "L3", Browser: "phone"}, store.Change{}); err != nil {
		t.Fatal(err)
	}
	for _, upTo := range []string{"L1", "L2", "L5", " "} {
		if err := s.SetMergeRule(ctx, store.MergeRule{Repo: "acme/web", Base: "main", UpTo: upTo, Browser: "phone"}, store.Change{}); err == nil {
			t.Errorf("a rule up to %s is taken", upTo)
		}
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // the test is over
	var history string
	if err := db.QueryRowContext(ctx, "SELECT group_concat(up_to || ' ' || browser || ' ' || coalesce(ended_by, 'holds'), '; ' ORDER BY ord) FROM merge_rules").Scan(&history); err != nil {
		t.Fatal(err)
	}
	if want := "L3 phoneL3 phoneL4; L4 phoneL4 phone; L3 phone holds"; history != want {
		t.Errorf("stored %q, want %q", history, want)
	}
	for _, change := range []string{"DELETE FROM merge_rules", "UPDATE merge_rules SET up_to = 'L3' WHERE up_to = 'L4'", "UPDATE merge_rules SET ended_by = NULL, ended_at = NULL WHERE ended_at IS NOT NULL",
		"INSERT INTO merge_rules (repo, base, up_to, browser, at) VALUES ('ACME/web', 'main', 'L4', 'x', 1)"} {
		if _, err := db.ExecContext(ctx, change); err == nil {
			t.Errorf("%s: no error", change)
		}
	}

	// Nobody knows whether a delivery of an older Hub had a note from a client token.
	if d.Steered {
		t.Error("a new delivery is taken for one with such a note")
	}
	if _, err := db.ExecContext(ctx, "UPDATE deliveries SET state = 'cancelled', waits_for = 'nothing', until = NULL"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO deliveries (id, rev, project_id, repo, base, issue, issue_title, issue_body, approved_by, created_at, state, waits_for, until, reason, resume, level)
		SELECT 'older', 1, project_id, repo, base, issue, issue_title, issue_body, approved_by, created_at, 'admitted', 'event', 1, reason, resume, level FROM deliveries`); err != nil {
		t.Fatal(err)
	}
	if older, err := s.Delivery(ctx, "older"); err != nil || !older.Steered {
		t.Errorf("%+v: %v", older, err)
	}
	if d, err = s.Delivery(ctx, d.ID); err != nil {
		t.Fatal(err)
	}

	// A commit that a rule has taken up is asked for only while this rule holds, and until it is
	// the owner's.
	rule, err := s.MergeRule(ctx, "ACME/WEB", "main")
	if err != nil || rule == nil {
		t.Fatalf("rule %+v: %v", rule, err)
	}
	try := store.MergeTry{Head: strings.Repeat("a", 40), Rule: *rule}
	save := func() {
		t.Helper()
		if d, err = s.SaveDelivery(ctx, store.DeliveryChange{Delivery: d, Try: &try}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.AskMerge(ctx, d.ID, try.Head); !errors.Is(err, store.ErrNoRule) {
		t.Errorf("a commit that no rule took up: %v", err)
	}
	save()
	if err := s.AskMerge(ctx, d.ID, try.Head); err != nil {
		t.Error(err)
	}
	if err := s.SetMergeRule(ctx, store.MergeRule{Repo: "acme/web", Base: "main", UpTo: "L3", Browser: "laptop"}, store.Change{}); err != nil {
		t.Fatal(err)
	}
	if err := s.AskMerge(ctx, d.ID, try.Head); !errors.Is(err, store.ErrNoRule) {
		t.Errorf("the rule was set anew: %v", err)
	}
	try.Refused = "why"
	save()
	if tries, err := s.MergeTries(ctx, d.ID); err != nil || len(tries) != 1 || tries[0].Refused != "why" || tries[0].AskedAt.IsZero() || tries[0].Rule.ID != rule.ID {
		t.Errorf("tries %+v: %v", tries, err)
	}
}
