// Package github is what the Hub reads and does at GitHub. It acts as a GitHub App
// (ADR-0018), with tokens that live for an hour and are good for one repository.
package github

import (
	"bytes"
	"cmp"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
)

// Owner is the person whose label and whose changes count. A login can be changed, and
// somebody else can then take it. The id stays.
type Owner struct {
	Login string
	ID    int64
}

// App is a GitHub App that is signed in with its private key.
type App struct {
	id    int64
	owner Owner
	key   *rsa.PrivateKey
	url   string
	http  *http.Client
	clock clock.Clock

	mu     sync.Mutex
	self   *self                // what GitHub calls the App, once it has been asked
	tokens map[string]token     // by repository
	pauses map[string]time.Time // by the owner of repositories: GitHub counts requests for each installation
}

type token struct {
	value string
	until time.Time
}

// hubPermissions is what the Hub itself needs. A token has no more than this: not the
// App's right to push code.
var hubPermissions = map[string]string{"actions": "read", "checks": "read", "contents": "read", "issues": "write", "pull_requests": "write", "statuses": "read"}

// New signs in as the App with this id. The key is the PEM file that GitHub made. url is
// the address of the API, "" for github.com.
func New(id int64, key []byte, owner Owner, url string, c clock.Clock) (*App, error) {
	if owner.Login == "" || owner.ID <= 0 {
		return nil, errors.New("github: the owner needs a login and an id")
	}
	block, _ := pem.Decode(key)
	if id <= 0 || block == nil {
		return nil, errors.New("github: an App needs its id and its private key in PEM form")
	}
	parsed, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	if err != nil {
		other, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		var ok bool
		if parsed, ok = other.(*rsa.PrivateKey); err != nil || !ok {
			return nil, errors.New("github: the App's key is not an RSA private key")
		}
	}
	return &App{id: id, owner: owner, key: parsed, url: cmp.Or(strings.TrimSuffix(url, "/"), "https://api.github.com"), clock: c,
		// Without redirects: a repository that was renamed must not be followed to a name
		// that nobody registered.
		http:   &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		tokens: map[string]token{}, pauses: map[string]time.Time{}}, nil
}

// ReadKey reads the file with the App's private key. It refuses one that other accounts
// of the machine can read.
func ReadKey(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close() //nolint:errcheck // it was only read
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("other accounts can read the App's key: run chmod 600 %s", path)
	}
	return io.ReadAll(io.LimitReader(f, 1<<16))
}

// Error is an answer of GitHub that is no success.
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string { return fmt.Sprintf("GitHub answers %d: %s", e.Status, e.Message) }

func isStatus(err error, status int) bool {
	var e *Error
	return errors.As(err, &e) && e.Status == status
}

var repoName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+$`)

// split returns the owner and the name of a repository.
func split(repo string) (owner, name string, err error) {
	owner, name, _ = strings.Cut(repo, "/")
	if !repoName.MatchString(repo) || name == "." || name == ".." {
		return "", "", fmt.Errorf("%q is no repository at GitHub", repo)
	}
	return owner, name, nil
}

// proof is what the App signs in with: its id and the time, signed with its key.
func (a *App) proof() (string, error) {
	now := a.clock.Now()
	// GitHub allows 10 minutes, and the two clocks may differ.
	claims := fmt.Sprintf(`{"iat":%d,"exp":%d,"iss":"%d"}`, now.Add(-time.Minute).Unix(), now.Add(8*time.Minute).Unix(), a.id)
	text := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + base64.RawURLEncoding.EncodeToString([]byte(claims))
	sum := sha256.Sum256([]byte(text))
	signature, err := rsa.SignPKCS1v15(rand.Reader, a.key, crypto.SHA256, sum[:])
	return text + "." + base64.RawURLEncoding.EncodeToString(signature), err
}

// token returns a token for one repository, a new one when the last one ends soon.
func (a *App) token(ctx context.Context, repo string) (string, error) {
	_, name, err := split(repo)
	if err != nil {
		return "", err
	}
	a.mu.Lock()
	t := a.tokens[repo]
	a.mu.Unlock()
	if a.clock.Now().Add(5 * time.Minute).Before(t.until) {
		return t.value, nil
	}
	proof, err := a.proof()
	if err != nil {
		return "", err
	}
	made, err := a.mint(ctx, proof, repo, name, hubPermissions)
	if err != nil {
		return "", err
	}
	a.mu.Lock()
	a.tokens[repo] = made
	a.mu.Unlock()
	return made.value, nil
}

// mint makes a new token for one repository.
func (a *App) mint(ctx context.Context, proof, repo, name string, permissions map[string]string) (token, error) {
	var installation struct {
		ID int64 `json:"id"`
	}
	if err := a.send(ctx, proof, repo, "GET", "/repos/"+repo+"/installation", nil, &installation); err != nil {
		if isStatus(err, http.StatusNotFound) {
			return token{}, fmt.Errorf("the GitHub App is not installed on %s", repo)
		}
		return token{}, err
	}
	var made struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := a.send(ctx, proof, repo, "POST", fmt.Sprintf("/app/installations/%d/access_tokens", installation.ID),
		map[string]any{"repositories": []string{name}, "permissions": permissions}, &made); err != nil {
		return token{}, fmt.Errorf("get a token for %s: %w", repo, err)
	}
	return token{made.Token, made.ExpiresAt}, nil
}

// call sends a request about a repository and reads the answer into out, if out is not nil.
func (a *App) call(ctx context.Context, repo, method, path string, in, out any) error {
	for again := true; ; again = false {
		t, err := a.token(ctx, repo)
		if err != nil {
			return err
		}
		err = a.send(ctx, t, repo, method, path, in, out)
		if !again || !isStatus(err, http.StatusUnauthorized) {
			return err
		}
		// The token was revoked, for example because the App's permissions changed.
		a.mu.Lock()
		delete(a.tokens, repo)
		a.mu.Unlock()
	}
}

// query asks GitHub's GraphQL API. An answer with an error counts as none, also when it
// has data beside it.
func (a *App) query(ctx context.Context, repo, text string, variables map[string]any, out any) error {
	var answer struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := a.call(ctx, repo, "POST", "/graphql", map[string]any{"query": text, "variables": variables}, &answer); err != nil {
		return err
	}
	if len(answer.Errors) > 0 {
		if e := answer.Errors[0]; e.Type == "NOT_FOUND" {
			return &Error{http.StatusNotFound, e.Message}
		}
		return &Error{http.StatusOK, answer.Errors[0].Message}
	}
	return json.Unmarshal(answer.Data, out)
}

const maxAnswer = 32 << 20

func (a *App) send(ctx context.Context, secret, repo, method, path string, in, out any) error {
	if err := a.paused(repo); err != nil {
		return err
	}
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.url+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+secret)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "constellation-hub")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close() //nolint:errcheck // it was only read
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	if len(raw) > maxAnswer {
		return fmt.Errorf("%s %s: the answer is too long", method, path)
	}
	if resp.StatusCode/100 != 2 {
		var said struct {
			Message string `json:"message"`
			Errors  []struct {
				Message string `json:"message"`
			} `json:"errors"`
		}
		_ = json.Unmarshal(raw, &said) // not every answer is JSON
		for _, e := range said.Errors {
			if e.Message != "" {
				said.Message += ": " + e.Message
			}
		}
		a.slowDown(repo, resp, said.Message)
		return fmt.Errorf("%s %s: %w", method, path, &Error{resp.StatusCode, cmp.Or(said.Message, http.StatusText(resp.StatusCode))})
	}
	a.slowDown(repo, resp, "")
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	return nil
}

// account is whose repositories share one limit with this one.
func account(repo string) string {
	owner, _, _ := strings.Cut(strings.ToLower(repo), "/")
	return owner
}

func (a *App) paused(repo string) error {
	a.mu.Lock()
	pause := a.pauses[account(repo)]
	a.mu.Unlock()
	if a.clock.Now().Before(pause) {
		return fmt.Errorf("GitHub takes no more requests before %s", pause.UTC().Format(time.RFC3339))
	}
	return nil
}

// slowDown stops the requests for an account's repositories for as long as GitHub asks.
func (a *App) slowDown(repo string, resp *http.Response, said string) {
	var until time.Time
	now := a.clock.Now()
	if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil {
		until = now.Add(time.Duration(s) * time.Second)
	} else if reset, err := strconv.ParseInt(resp.Header.Get("X-RateLimit-Reset"), 10, 64); err == nil && resp.Header.Get("X-RateLimit-Remaining") == "0" {
		until = time.Unix(reset, 0)
	} else if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusForbidden && strings.Contains(strings.ToLower(said), "rate limit") {
		until = now.Add(time.Minute)
	}
	if latest := now.Add(time.Hour); until.After(latest) {
		until = latest
	}
	if until.After(now) {
		a.mu.Lock()
		a.pauses[account(repo)] = until
		a.mu.Unlock()
	}
}
