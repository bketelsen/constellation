package delivery_test

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	githubapp "github.com/bketelsen/constellation/internal/github"
)

// The engine and the App together, with GitHub's own answers about CI. The Hub opens a draft, so a job
// that waits for the end of a draft is skipped, and when the draft ends, no new run starts. Nothing has
// then looked at the commit, although GitHub has no failure and would merge it.
func TestCIThatSkippedEveryJob(t *testing.T) {
	for conclusion, want := range map[string]string{"skipped": "ready", "success": "merged"} {
		w := newWorld(t)
		type obj = map[string]any
		var ended []obj // the draft
		mux := http.NewServeMux()
		answer := func(path string, body func(*http.Request) any) {
			mux.HandleFunc(path, func(rw http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/access_tokens") {
					rw.WriteHeader(http.StatusCreated)
				}
				if err := json.NewEncoder(rw).Encode(body(r)); err != nil {
					t.Error(err)
				}
			})
		}
		began := w.clock.Now().Add(-time.Hour)
		head := func() string { return w.gh.heads[w.gh.branches[0]] }
		answer("GET /repos/acme/web/installation", func(*http.Request) any { return obj{"id": 99} })
		answer("POST /app/installations/99/access_tokens", func(*http.Request) any {
			return obj{"token": "made-up", "expires_at": w.clock.Now().Add(time.Hour)}
		})
		answer("POST /graphql", func(r *http.Request) any {
			pull := obj{"number": w.gh.pulls[0].Number, "state": "OPEN", "headRefOid": head(), "baseRefName": "trunk", "headRefName": w.gh.branches[0], "mergeable": "MERGEABLE",
				"createdAt": began, "timelineItems": obj{"nodes": ended}}
			return obj{"data": obj{"repository": obj{"pullRequest": pull, "pullRequests": obj{"nodes": []obj{pull}}}}}
		})
		answer("GET /repos/acme/web/actions/runs", func(*http.Request) any {
			return obj{"total_count": 1, "workflow_runs": []obj{{"id": 1, "check_suite_id": 101, "workflow_id": 1, "name": "Tests", "path": ".github/workflows/ci.yml",
				"event": "pull_request", "head_branch": w.gh.branches[0], "status": "completed", "conclusion": conclusion, "created_at": began}}}
		})
		answer("GET /repos/acme/web/commits/{sha}/check-runs", func(*http.Request) any {
			return obj{"total_count": 1, "check_runs": []obj{{"id": 8, "name": "unit", "app": obj{"id": 15368}, "check_suite": obj{"id": 101}, "status": "completed", "conclusion": conclusion, "started_at": began}}}
		})
		answer("GET /repos/acme/web/commits/{sha}/status", func(*http.Request) any { return obj{"total_count": 0, "statuses": []obj{}} })
		answer("GET /repos/acme/web/rules/branches/trunk", func(*http.Request) any { return []obj{} })
		srv := httptest.NewServer(mux)
		defer srv.Close()
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		w.ok(err)
		app, err := githubapp.New(7, pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}), githubapp.Owner{Login: owner, ID: 1}, srv.URL, w.clock)
		w.ok(err)
		w.gh.realCI = app.CI
		w.gh.before = func(op string) {
			if op == "end draft" {
				ended = []obj{{"createdAt": w.clock.Now()}}
			}
		}

		w.rule("L3")
		id := w.admit()
		if want == "merged" {
			if w.run(id, merged); len(w.gh.merges) != 1 {
				t.Errorf("with a success: %v", w.gh.merges)
			}
			continue
		}
		d := w.run(id, ready)
		if len(ended) == 0 || len(w.gh.merges) != 0 || !strings.Contains(d.Reason, "The Hub did not merge it: no check that runs by itself") {
			t.Errorf("%q, merges %v", d.Reason, w.gh.merges)
		}
	}
}
