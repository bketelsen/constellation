package github_test

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/github"
)

var (
	ctx = context.Background()
	key = sync.OnceValue(func() *rsa.PrivateKey {
		k, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			panic(err)
		}
		return k
	})
)

func keyPEM() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key())})
}

const sha = "e75ad4ddedd9ffa915cad4f2ccd2cfe18d275a55"

// server plays GitHub's API for the App 7, installed on acme/web.
type server struct {
	t     *testing.T
	url   string
	clock *clock.Fake

	mu     sync.Mutex
	tokens int    // made so far; the newest one is valid
	dead   string // a token that was revoked
	asked  []string
	access []string // the rights of the tokens that were made for runners and merges
	valid  string   // the newest token, but for merges
	merger string   // the newest one for a merge, which is good for nothing else
	lacks  bool     // the App has no right to write contents
	// answers has what a path answers, without the query. A handler can also be set.
	answers map[string]any
	// graph answers each GraphQL query.
	graph func(query string, vars map[string]any) any
}

type answer struct {
	status int
	header map[string]string
	body   any
}

func newServer(t *testing.T) (*server, *github.App) {
	s := &server{t: t, clock: clock.NewFake(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)), answers: map[string]any{}}
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	s.url = srv.URL
	app, err := github.New(7, keyPEM(), github.Owner{Login: "ann", ID: 1}, s.url, s.clock)
	if err != nil {
		t.Fatal(err)
	}
	return s, app
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	secret := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	raw, _ := io.ReadAll(r.Body)
	var in map[string]any
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			s.t.Errorf("%s %s: %v", r.Method, r.URL, err)
		}
	}
	write := func(a answer) {
		for k, v := range a.header {
			w.Header().Set(k, v)
		}
		w.WriteHeader(a.status)
		if text, ok := a.body.(string); ok {
			io.WriteString(w, text) //nolint:errcheck // the client sees it
		} else if a.status != http.StatusNoContent {
			json.NewEncoder(w).Encode(a.body) //nolint:errcheck // the client sees it
		}
	}
	name := r.Method + " " + r.URL.Path
	s.asked = append(s.asked, name)
	switch {
	case name == "GET /repos/acme/web/installation" || strings.HasPrefix(name, "GET /repos/acme/other/installation"):
		s.checkProof(secret)
		if strings.Contains(name, "other") {
			write(answer{404, nil, map[string]any{"message": "Not Found"}})
			return
		}
		write(answer{200, nil, map[string]any{"id": 99}})
		return
	case name == "POST /app/installations/99/access_tokens":
		s.checkProof(secret)
		if repos := fmt.Sprint(in["repositories"]); repos != "[web]" {
			s.t.Errorf("a token for %s", repos)
		}
		if strings.Contains(fmt.Sprint(in["permissions"]), "contents:write") && s.lacks {
			write(answer{422, nil, map[string]any{"message": "The permissions requested are not granted to this installation."}})
			return
		}
		switch rights, _ := in["permissions"].(map[string]any); fmt.Sprint(rights) {
		case "map[actions:read checks:read contents:read issues:write pull_requests:write statuses:read]": // the Hub's own
		case "map[contents:read]", "map[contents:write workflows:write]", "map[contents:write]":
			s.access = append(s.access, fmt.Sprint(rights))
		default:
			s.t.Errorf("a token with the rights %v", rights)
		}
		s.tokens++
		valid := &s.valid
		if rights, _ := in["permissions"].(map[string]any); fmt.Sprint(rights) == "map[contents:write]" {
			valid = &s.merger
		}
		*valid = fmt.Sprintf("token-%d", s.tokens)
		write(answer{201, nil, map[string]any{"token": *valid, "expires_at": s.clock.Now().Add(time.Hour)}})
		return
	case name == "GET /app":
		s.checkProof(secret)
		write(answer{200, nil, map[string]any{"slug": "robot"}})
		return
	case strings.HasPrefix(name, "GET /storage/"):
		if secret != "" {
			s.t.Error("the storage gets a token")
		}
	case strings.HasSuffix(name, "/merge") && secret != s.merger, !strings.HasSuffix(name, "/merge") && secret != s.valid, secret == s.dead:
		write(answer{401, nil, map[string]any{"message": "Bad credentials"}})
		return
	}
	a, ok := s.answers[name]
	if name == "POST /graphql" && s.graph != nil {
		vars, _ := in["variables"].(map[string]any)
		query, _ := in["query"].(string)
		if strings.Contains(query, "repository(") && !strings.Contains(query, "followRenames:false") {
			s.t.Error("the query follows a repository to another name")
		}
		a, ok = s.graph(query, vars), true
	}
	switch a := a.(type) {
	case answer:
		write(a)
	case func(url map[string][]string, in map[string]any) answer:
		write(a(maps.Clone(map[string][]string(r.URL.Query())), in))
	default:
		if !ok {
			write(answer{404, nil, map[string]any{"message": "Not Found"}})
			return
		}
		write(answer{200, nil, a})
	}
}

// checkProof checks the signature and the times, as GitHub does.
func (s *server) checkProof(proof string) {
	parts := strings.Split(proof, ".")
	if len(parts) != 3 {
		s.t.Errorf("no signed proof: %d parts", len(parts))
		return
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	signature, _ := base64.RawURLEncoding.DecodeString(parts[2])
	if err := rsa.VerifyPKCS1v15(&key().PublicKey, crypto.SHA256, sum[:], signature); err != nil {
		s.t.Error(err)
	}
	raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var claims struct {
		Iat, Exp int64
		Iss      string
	}
	if err := json.Unmarshal(raw, &claims); err != nil || claims.Iss != "7" {
		s.t.Errorf("claims %s: %v", raw, err)
	}
	if now := s.clock.Now().Unix(); claims.Iat > now || claims.Exp <= now || claims.Exp > now+600 {
		s.t.Errorf("claims %s at %d", raw, now)
	}
}

func (s *server) count(name string) (n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range s.asked {
		if a == name {
			n++
		}
	}
	return n
}

// obj is short for a JSON object.
type obj = map[string]any

func repository(in obj) obj { return obj{"data": obj{"repository": in}} }
