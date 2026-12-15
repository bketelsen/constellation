package repourl

import (
	"strings"
	"testing"
)

func TestCheck(t *testing.T) {
	for _, repo := range []string{"https://example.com/a/b.git", "https://example.com:8443/b", "ssh://git@example.com/b.git", "ssh://example.com:22/b", "git@example.com:a/b.git", "file:///srv/git/b.git"} {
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
