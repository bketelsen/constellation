package sidecartest

import (
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// GitServer serves one repository over HTTP to those who have its token, as GitHub does.
type GitServer struct {
	URL string // of the repository
	Dir string // the repository itself

	mu sync.Mutex
	// before runs before each request, with "pull" or "push" for what it is part of. On
	// true it has answered.
	before func(w http.ResponseWriter, r *http.Request, part string) bool
}

// Before sets what runs before each request; see GitServer.
func (s *GitServer) Before(f func(w http.ResponseWriter, r *http.Request, part string) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.before = f
}

// Serve answers a request from the repository.
func (s *GitServer) Serve(w http.ResponseWriter, r *http.Request) {
	handler := cgi.Handler{Path: "/bin/sh", Args: []string{"-c", "exec git http-backend"}, Root: "/",
		Env: []string{"GIT_PROJECT_ROOT=" + filepath.Dir(s.Dir), "GIT_HTTP_EXPORT_ALL=1", "REMOTE_USER=runner", "GIT_CONFIG_GLOBAL=/dev/null"}, InheritEnv: []string{"PATH"}}
	handler.ServeHTTP(w, r)
}

// ServeGit serves a bare repository. Without the token, or with none, it answers 401.
func ServeGit(t testing.TB, bare, token string) *GitServer {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Fatal(err)
	}
	Git(t, bare, "config", "http.receivepack", "true")
	Git(t, bare, "config", "uploadpack.allowAnySHA1InWant", "true")
	s := &GitServer{Dir: bare}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, password, ok := r.BasicAuth(); !ok || password != token || token == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		part := "pull"
		if strings.Contains(r.URL.String(), "git-receive-pack") {
			part = "push"
		}
		s.mu.Lock()
		before := s.before
		s.mu.Unlock()
		if before == nil || !before(w, r, part) {
			s.Serve(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	s.URL = srv.URL + "/" + filepath.Base(bare)
	return s
}
