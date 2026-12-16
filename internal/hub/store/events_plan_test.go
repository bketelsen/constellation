package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
)

// The stream filter is in the query, and the query does not read the log from
// its first row for each wakeup.
func TestEventsAfterPlan(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "hub.db"), clock.NewFake(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	for _, streams := range [][]string{{"delivery/*"}, {"a/b/*"}, {"delivery/*", "thread/1"}, {"thread/1"}, nil} {
		where, args := afterWhere(5, streams)
		rows, err := s.read.QueryContext(ctx, "EXPLAIN QUERY PLAN SELECT pos FROM events WHERE "+where+" ORDER BY pos LIMIT ?", append(args, 256)...)
		if err != nil {
			t.Fatal(err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		_ = rows.Close()
		t.Logf("%v: %s", streams, strings.Join(plan, " | "))
		// Each whole name must be read from the cursor on (a seek on pos), and
		// not from the start of its stream.
		if len(plan) > 0 && strings.Contains(strings.Join(plan, " "), "stream=?") && !strings.Contains(strings.Join(plan, " "), "pos>?") {
			t.Errorf("%v: %v reads whole streams", streams, plan)
		}
		for _, d := range plan {
			if strings.HasPrefix(d, "SCAN events") && !strings.Contains(d, "INDEX") {
				// A scan of the primary key is only fine from the cursor on.
				t.Errorf("%v: %q reads the whole log", streams, d)
			}
		}
	}
}
