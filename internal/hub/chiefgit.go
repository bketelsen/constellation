package hub

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/internal/repourl"
)

// The chief's access to GitHub (ADR-0035): a short token that can push nothing, and the Hub pushes for it, because
// GitHub has no right to push a branch that is not also the right to merge.

// chiefRepo returns the repository in the path, when a project of this Hub has it.
func (h *Hub) chiefRepo(w http.ResponseWriter, r *http.Request, token store.Token) (repo string, ok bool) {
	if h.ChiefAccess == nil {
		http.Error(w, "this Hub has no access to GitHub: it was started without -deliveries", http.StatusNotFound)
		return "", false
	}
	asked := r.PathValue("owner") + "/" + strings.TrimSuffix(r.PathValue("repo"), ".git")
	all, err := h.Store.Projects(r.Context())
	if err != nil {
		h.failed(w, token, "projects", err)
		return "", false
	}
	for _, p := range all {
		if name := repourl.GitHub(p.Spec.Repo); name != "" && strings.EqualFold(name, asked) {
			return name, true
		}
	}
	http.Error(w, "no project of this Hub has the repository "+strconv.Quote(asked), http.StatusNotFound)
	return "", false
}

// serveChiefAccess answers with a token for an hour, which reads the code and writes issues and pull requests.
func (h *Hub) serveChiefAccess(w http.ResponseWriter, r *http.Request, token store.Token) {
	repo, ok := h.chiefRepo(w, r, token)
	if !ok {
		return
	}
	access, err := h.ChiefAccess(r.Context(), repo, false)
	if err != nil {
		h.Logger.Error("access for the chief", "client", token.Name, "repo", repo, "error", err)
		http.Error(w, "the Hub cannot get access at the moment: "+err.Error(), http.StatusBadGateway)
		return
	}
	h.Logger.Info("access for the chief", "client", token.Name, "repo", repo)
	h.writeJSON(w, http.StatusOK, token, access)
}

// gitPassword lets git send the token in the only way that it knows, as a password.
func (h *Hub) gitPassword(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			w.Header().Set("WWW-Authenticate", `Basic realm="constellation"`)
			http.Error(w, "git needs the token of the chief as its password", http.StatusUnauthorized)
			return
		}
		if _, password, ok := r.BasicAuth(); ok {
			r.Header.Set("Authorization", "Bearer "+password)
		}
		next(w, r)
	}
}

const (
	receivePack = "git-receive-pack"
	// pushTime is how long one push may take.
	pushTime = 10 * time.Minute
	// maxPush is the size of one push.
	maxPush = 1 << 30
	// maxCommands is the size of the part that names the branches.
	maxCommands = 1 << 20
)

// serveChiefPush passes one push on to GitHub, when it changes only branches of the chief. It is the HTTP protocol of git, in which a
// push asks for the branches first and then sends its commands with the commits behind them.
func (h *Hub) serveChiefPush(w http.ResponseWriter, r *http.Request, token store.Token) {
	repo, ok := h.chiefRepo(w, r, token)
	if !ok {
		return
	}
	path, body, changes := "/"+receivePack, io.Reader(nil), []string(nil)
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		if r.URL.RawQuery != "service="+receivePack {
			http.Error(w, "the Hub only pushes: read the repository at GitHub", http.StatusForbidden)
			return
		}
		path = "/info/refs?service=" + receivePack
	} else {
		if r.Header.Get("Content-Encoding") != "" {
			http.Error(w, "a push must not be compressed", http.StatusUnsupportedMediaType)
			return
		}
		all := bufio.NewReader(http.MaxBytesReader(w, r.Body, maxPush))
		commands, refs, bad, err := pushCommands(all)
		switch {
		case err != nil:
			h.Logger.Warn("a push of the chief is refused", "client", token.Name, "repo", repo, "error", err)
			http.Error(w, "the Hub does not push this: "+err.Error(), http.StatusForbidden)
			return
		case len(bad) > 0:
			h.Logger.Warn("a push of the chief is refused", "client", token.Name, "repo", repo, "branches", bad)
			_, _ = io.Copy(io.Discard, all) // git reads the answer only after it has sent everything
			w.Header().Set("Content-Type", "application/x-"+receivePack+"-result")
			_, _ = w.Write(refusedPush(append(refs, bad...), bytes.Contains(commands, []byte("side-band-64k"))))
			return
		}
		body, changes = io.MultiReader(bytes.NewReader(commands), all), refs
	}
	ctx, cancel := context.WithTimeout(r.Context(), pushTime)
	defer cancel()
	access, err := h.ChiefAccess(ctx, repo, true)
	if err != nil {
		h.Logger.Error("access for a push of the chief", "client", token.Name, "repo", repo, "error", err)
		http.Error(w, "the Hub cannot get access at the moment", http.StatusBadGateway)
		return
	}
	out, err := http.NewRequestWithContext(ctx, r.Method, strings.TrimSuffix(access.Url, "/")+path, body)
	if err != nil {
		h.failed(w, token, "push", err)
		return
	}
	for _, name := range []string{"Accept", "Content-Type", "Git-Protocol", "User-Agent"} {
		if v := r.Header.Get(name); v != "" {
			out.Header.Set(name, v)
		}
	}
	out.ContentLength = r.ContentLength // -1 when git sends it in pieces
	out.SetBasicAuth("x-access-token", access.Token)
	// Without redirects: a repository that was renamed must not be followed to a name that nobody registered.
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	answer, err := client.Do(out)
	if err != nil {
		h.Logger.Error("push of the chief", "client", token.Name, "repo", repo, "error", err)
		http.Error(w, "GitHub does not answer", http.StatusBadGateway)
		return
	}
	defer answer.Body.Close() //nolint:errcheck // it was only read
	if answer.StatusCode != http.StatusOK {
		// Not as it is: a 401 would make git ask for another password.
		h.Logger.Error("push of the chief", "client", token.Name, "repo", repo, "status", answer.StatusCode)
		http.Error(w, fmt.Sprintf("GitHub answers %d", answer.StatusCode), http.StatusBadGateway)
		return
	}
	if len(changes) > 0 {
		h.Logger.Info("the chief pushes", "client", token.Name, "repo", repo, "branches", changes)
	}
	w.Header().Set("Content-Type", answer.Header.Get("Content-Type"))
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.Copy(flushing{w}, answer.Body) // git sees when it is cut short
}

// flushing sends each part at once, because git shows how the push goes.
type flushing struct{ w http.ResponseWriter }

func (f flushing) Write(p []byte) (int, error) {
	n, err := f.w.Write(p)
	if err == nil {
		err = http.NewResponseController(f.w).Flush()
	}
	return n, err
}

// refusedPush is what git gets for a push of which nothing is done, so that it shows the reason beside each branch.
func refusedPush(refs []string, band bool) []byte {
	line := func(s string) string { return fmt.Sprintf("%04x%s", len(s)+4, s) }
	report := line("unpack ok\n")
	for _, ref := range refs {
		report += line("ng " + ref + " the Hub pushes only branches below chief/, and all or none\n")
	}
	report += "0000"
	if !band {
		return []byte(report)
	}
	var out string
	for len(report) > 0 {
		n := min(len(report), 8000)
		out += line("\x01" + report[:n])
		report = report[n:]
	}
	return []byte(out + "0000")
}

var (
	// A command names the old commit, the new one and the branch.
	pushCommand = regexp.MustCompile(`^[0-9a-f]{40} [0-9a-f]{40} (refs/[!-~]+)$`)
	// Only the chief's own branches may be there, so that a push can change nothing of anybody else: no base branch, no
	// tag, no branch of a delivery.
	chiefBranch = regexp.MustCompile(`^refs/heads/chief/[A-Za-z0-9][A-Za-z0-9._/-]*$`)
	// A clone without the whole history says first where it ends.
	shallowLine = regexp.MustCompile(`^shallow [0-9a-f]{40}$`)
)

// pushCommands reads the commands at the begin of a push, and returns them as they came, with the branches that may be pushed
// and those that may not.
func pushCommands(in *bufio.Reader) (raw []byte, refs, bad []string, err error) {
	for {
		size := make([]byte, 4)
		if _, err = io.ReadFull(in, size); err != nil {
			return nil, nil, nil, errors.New("it ends in the middle")
		}
		raw = append(raw, size...)
		n, err := strconv.ParseUint(string(size), 16, 16)
		if err != nil || n > 0 && n <= 4 {
			return nil, nil, nil, errors.New("it is no push")
		}
		if n == 0 {
			return raw, refs, bad, nil // none at all is how git asks whether its password is good
		}
		line := make([]byte, n-4)
		if _, err = io.ReadFull(in, line); err != nil {
			return nil, nil, nil, errors.New("it ends in the middle")
		}
		if raw = append(raw, line...); len(raw) > maxCommands {
			return nil, nil, nil, errors.New("it changes too many branches")
		}
		first := len(refs)+len(bad) == 0
		if first && shallowLine.Match(bytes.TrimSuffix(line, []byte("\n"))) {
			continue
		}
		command := line
		if first { // it has what git can do behind it
			command, _, _ = bytes.Cut(line, []byte{0})
		}
		found := pushCommand.FindSubmatch(bytes.TrimSuffix(command, []byte("\n")))
		if found == nil {
			return nil, nil, nil, fmt.Errorf("it is no push of branches: %.200q", command)
		}
		if ref := string(found[1]); chiefBranch.MatchString(ref) && !strings.Contains(ref, "..") {
			refs = append(refs, ref)
		} else {
			bad = append(bad, ref)
		}
	}
}
