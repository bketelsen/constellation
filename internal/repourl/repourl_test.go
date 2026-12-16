package repourl

import (
	"strings"
	"testing"
)

func TestCheck(t *testing.T) {
	for _, repo := range []string{"https://example.com/a/b.git", "https://example.com:8443/b", "ssh://git@example.com/b.git", "ssh://example.com:22/b", "git@example.com:a/b.git", "file:///srv/git/b.git", "https://github.com/acme/ghp_tools.git", "https://github.com/acme/github_pat_notes", "git@github.com:acme/ghost_web.git"} {
		if err := Check(repo); err != nil {
			t.Errorf("%s: %v", repo, err)
		}
	}
	const secret = "hunter2"
	for _, repo := range []string{"", "-u", "--upload-pack=x", "ext::sh -c x", "EXT::x", "a@b::x", "fd::17", "http://example.com/b", "git://example.com/b", "ftp://example.com/b",
		"/srv/git/b", "../b", "b", "file://host/b", "file:b", "https:///b", "https:b", "ssh://-oProxyCommand=x/b", "ssh://-x@host/b", "-oProxyCommand=x@host:b", "a@-host:b", "a@b:-x", "a@b: x",
		"https://" + secret + "@example.com/b", "https://u:" + secret + "@example.com/b", "ssh://u:" + secret + "@example.com/b",
		"https://example.com/b?token=" + secret, "https://example.com/b#" + secret, "https://u:" + secret + "@%zz/b", "https://example.com/\n" + secret} {
		if err := Check(repo); err == nil {
			t.Errorf("%q is allowed", repo)
		} else if strings.Contains(err.Error(), secret) {
			t.Errorf("%q: the error repeats the credential: %v", repo, err)
		}
	}
}

func TestCheckTokenInPath(t *testing.T) {
	const body = "abcdefghijklmnopqrstuvwxyz0123456789"
	for _, token := range []string{"ghp_" + body, "gho_" + body, "ghs_" + body, "github_pat_11ABCDEFG0" + body} {
		for _, repo := range []string{"https://github.com/" + token + "/web.git", "https://github.com/acme/" + token, "git@github.com:" + token + "/web.git", "ssh://git@github.com/" + token + "/web"} {
			if err := Check(repo); err == nil {
				t.Errorf("%q is allowed", repo)
			} else if strings.Contains(err.Error(), token) || strings.Contains(err.Error(), body) {
				t.Errorf("%q: the error repeats the token: %v", repo, err)
			}
		}
	}
}

func TestCheckEncodedTokenInPath(t *testing.T) {
	const body = "abcdefghijklmnopqrstuvwxyz0123456789"
	for _, repo := range []string{
		"https://github.com/%67hp_" + body + "/web.git",
		"https://github.com/acme/%67ithub_pat_" + body,
		"https://github.com/%2567hp_" + body + "/web.git",
		"git@github.com:%67hp_" + body + "/web.git",
	} {
		if err := Check(repo); err == nil {
			t.Errorf("%q is allowed", repo)
		} else if strings.Contains(err.Error(), body) {
			t.Errorf("%q: the error repeats the token: %v", repo, err)
		}
	}
}

func TestGitHub(t *testing.T) {
	for repo, want := range map[string]string{
		"https://github.com/Acme/Web.git": "acme/web", "https://GitHub.com/acme/web/": "acme/web", "git@github.com:acme/web.git": "acme/web", "ssh://git@github.com/acme/web": "acme/web",
		"https://example.com/acme/web.git": "", "https://github.com.example.com/acme/web": "", "git@example.com:acme/web": "", "file:///github.com/acme/web": "",
		"https://github.com/acme": "", "https://github.com/acme/web/tree": "", "https://github.com//web": "",
	} {
		if got := GitHub(repo); got != want {
			t.Errorf("%s: %q, want %q", repo, got, want)
		}
	}
}

func TestSame(t *testing.T) {
	for _, repo := range []string{"https://github.com/Acme/Web", "https://www.github.com/acme/web.git/", "git@github.com:acme/web.git", "ssh://git@ssh.github.com:443/acme/web", "https://github.com./acme//web", "https://github.com/acme/%77eb"} {
		if !Same(repo, "https://github.com/acme/web.git") {
			t.Errorf("%s is another repository", repo)
		}
	}
	for _, repo := range []string{"https://github.com/acme/web2", "https://example.com/acme/web.git", "file:///acme/web.git", "file:///github.com/acme/web.git"} {
		if Same(repo, "https://github.com/acme/web.git") {
			t.Errorf("%s is the same repository", repo)
		}
	}
	if !Same("file:///srv/git/a.git", "file:///srv/git/./a") || Same("file:///srv/git/a.git", "file:///srv/git/b.git") {
		t.Error("files are told apart by their path")
	}
}
