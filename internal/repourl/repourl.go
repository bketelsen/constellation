// Package repourl decides which clone URLs a project may have. The Hub uses it
// before it saves a spec, and the runner before it clones.
package repourl

import (
	"errors"
	"net/url"
	"regexp"
	"strings"
)

// scpLike is git's short form of an ssh URL, such as git@host:path. Nothing in
// it can look like an option or like the helper syntax <transport>::<address>.
var scpLike = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*@[A-Za-z0-9][A-Za-z0-9.-]*:[A-Za-z0-9_./~][^\x00-\x20\x7f]*$`)

// tokenForm is a well-known GitHub token: a classic token (ghp_, gho_, ghu_,
// ghs_, ghr_) or a fine-grained one (github_pat_). A repo path never holds one.
var tokenForm = regexp.MustCompile(`gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}`)

// hasToken looks for a token in the text and in its percent-decoded forms, as
// %67hp_… is a token to git after the URL is parsed. It decodes until the text
// no longer changes, so a double encoding does not hide one either.
func hasToken(s string) bool {
	for range 5 {
		if tokenForm.MatchString(s) {
			return true
		}
		d, err := url.PathUnescape(s)
		if err != nil || d == s {
			return false
		}
		s = d
	}
	return true
}

// GitHub returns owner/name of a clone URL at github.com, in lower case because
// GitHub does not tell case apart, or "" for every other URL.
func GitHub(repo string) string {
	var host, path string
	if scpLike.MatchString(repo) {
		_, rest, _ := strings.Cut(repo, "@")
		host, path, _ = strings.Cut(rest, ":")
	} else if u, err := url.Parse(repo); err == nil && (u.Scheme == "https" || u.Scheme == "ssh") {
		host, path = u.Hostname(), u.Path
	}
	path = strings.ToLower(strings.TrimSuffix(strings.Trim(path, "/"), ".git"))
	if owner, name, ok := strings.Cut(path, "/"); !strings.EqualFold(host, "github.com") || !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return ""
	}
	return path
}

// Check allows only clone URLs that cannot run a command on the runner, and that
// hold no credential: it would stay in the registry, whose versions never
// change, and in the checkout, where the agent's commands can read it. Its
// errors do not repeat the URL.
func Check(repo string) error {
	if hasToken(repo) {
		return errors.New("the project's repo must have no token in its path")
	}
	if scpLike.MatchString(repo) {
		return nil
	}
	u, err := url.Parse(repo)
	if err != nil {
		return errors.New("the project's repo is not a URL")
	}
	if _, password := u.User.Password(); password || u.Scheme == "https" && u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("the project's repo must have no credential, query or fragment")
	}
	option := strings.HasPrefix(u.Host, "-") || strings.HasPrefix(u.User.Username(), "-")
	switch u.Scheme {
	case "https", "ssh":
		if u.Hostname() != "" && !option {
			return nil
		}
	case "file":
		if u.Host == "" && u.User == nil && strings.HasPrefix(u.Path, "/") {
			return nil
		}
	}
	return errors.New("the project's repo must be like https://host/path, ssh://user@host/path, user@host:path or file:///path")
}
