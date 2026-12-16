package sandbox_test

import (
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bketelsen/constellation/internal/runner/sandbox"
	"github.com/bketelsen/constellation/internal/runner/sandbox/sandboxtest"
)

// newSandbox makes the directories of a task.
func newSandbox(t *testing.T) (sandbox.Sandbox, string) {
	t.Helper()
	sandboxtest.Need(t)
	dir := t.TempDir()
	for _, name := range []string{"repo", "home", "tmp", "cache", "out", "source", "secret"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(dir, "layer", "work", "work"), 0o700) })
	return sandbox.Sandbox{Work: filepath.Join(dir, "repo"), Home: filepath.Join(dir, "home"), Tmp: filepath.Join(dir, "tmp"),
		Source: filepath.Join(dir, "source"), Out: filepath.Join(dir, "out"), Cache: filepath.Join(dir, "cache"), Layer: filepath.Join(dir, "layer")}, dir
}

// run runs a shell script in a sandbox and returns what it prints.
func run(t *testing.T, s sandbox.Sandbox, script string) (string, error) {
	t.Helper()
	command, err := s.Command("bash", "-c", script)
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.CommandContext(t.Context(), command[0], command[1:]...).CombinedOutput()
	return string(out), err
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// A program writes to its own directories only.
func TestWhatAProgramCanWrite(t *testing.T) {
	s, dir := newSandbox(t)
	write(t, filepath.Join(s.Cache, "tool"), "old")
	write(t, filepath.Join(s.Source, "commit"), "clean")
	out, err := run(t, s, `set -e
		pwd; cat /cache/tool /run/constellation/source.git/commit; echo
		for f in /work/w "$HOME/h" /tmp/t /run/constellation/out/o /cache/tool; do echo new > "$f"; done
		cat /cache/tool
		for f in /x /usr/x /etc/x /run/constellation/source.git/commit /run/constellation/x; do
			if (echo bad > "$f") 2>/dev/null; then echo "wrote $f"; fi
		done`)
	if want := "/work\noldclean\nnew\n"; err != nil || out != want {
		t.Errorf("%q, %v, want %q", out, err, want)
	}
	for path, want := range map[string]string{"repo/w": "new\n", "home/h": "new\n", "tmp/t": "new\n", "out/o": "new\n", "cache/tool": "old", "source/commit": "clean"} {
		if got := read(t, filepath.Join(dir, path)); got != want {
			t.Errorf("%s is %q, want %q", path, got, want)
		}
	}
	// What prepares the cache changes it.
	s.Layer = ""
	if out, err := run(t, s, "echo prepared > /cache/tool"); err != nil || read(t, filepath.Join(s.Cache, "tool")) != "prepared\n" {
		t.Errorf("%q, %v", out, err)
	}
}

// A program sees nothing of this process, its user or other tasks.
func TestWhatAProgramCanSee(t *testing.T) {
	s, dir := newSandbox(t)
	t.Setenv("CONSTELLATION_TEST_SECRET", "in-the-environment")
	write(t, filepath.Join(dir, "secret", "token"), "in-a-file")
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	s.Env = []string{"EXTRA=a=b"}
	out, err := run(t, s, `
		env; cat /proc/[0-9]*/environ /proc/[0-9]*/cmdline | tr '\0' '\n'
		for f in `+dir+` `+home+` /root /var /srv /opt /sys /etc/shadow /etc/gitconfig /run/user; do [ ! -e "$f" ] || echo "sees $f"; done
		ls /proc | grep -c '^[0-9]*$' | sed 's/^/processes: /'
		hostname`)
	// No message here has the output: when this test fails, it has what must stay secret.
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"in-the-environment", "in-a-file", "SANDBOX_TESTS"} {
		if strings.Contains(out, bad) {
			t.Errorf("a program in the sandbox can read %q", bad)
		}
	}
	for line := range strings.Lines(out) {
		if strings.HasPrefix(line, "sees ") {
			t.Error("a program in the sandbox " + strings.TrimSpace(line))
		}
	}
	for _, want := range []string{"EXTRA=a=b\n", "HOME=/home/agent\n", "GOMODCACHE=/cache/go-mod\n", "sandbox\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("a program in the sandbox has no %q", want)
		}
	}
	// The last one, because the script itself is in the output too.
	if count := out[strings.LastIndex(out, "processes: ")+len("processes: "):]; len(strings.Fields(count)[0]) > 1 {
		t.Error("a program in the sandbox sees the processes of the machine")
	}
}

// The network is the proxy, or nothing. This test needs no host: the proxy refuses each
// one here.
func TestTheOnlyNetworkIsTheProxy(t *testing.T) {
	s, dir := newSandbox(t)
	const ask = `exec 3<>/dev/tcp/127.0.0.1/3128 && printf 'CONNECT other.example:443 HTTP/1.1\r\nHost: other.example:443\r\n\r\n' >&3 && head -1 <&3`
	if out, err := run(t, s, ask); err == nil || !strings.Contains(out, "Connection refused") {
		t.Errorf("without a proxy: %q, %v", out, err)
	}
	s.Proxy = filepath.Join(dir, "egress.sock")
	p, err := sandbox.Listen(s.Proxy, []string{"allowed.example"}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	out, err := run(t, s, `echo "$HTTPS_PROXY"; ls /sys/class/net 2>/dev/null; tail -n +3 /proc/net/dev | cut -d: -f1 | tr -d ' '; `+ask)
	if want := "http://127.0.0.1:3128\nlo\nHTTP/1.1 403 Forbidden\r\n"; err != nil || out != want {
		t.Errorf("%q, %v, want %q", out, err, want)
	}
	if got := p.Denied(); !slices.Equal(got, []string{"other.example"}) {
		t.Errorf("denied %q", got)
	}
	// The program keeps its exit status and its standard files.
	if out, err := run(t, s, "cat; exit 7"); err == nil || err.Error() != "exit status 7" || out != "" {
		t.Errorf("%q, %v", out, err)
	}
	s.StartMark = "the mark"
	if command, err := s.Command("no-such-program"); err != nil {
		t.Fatal(err)
	} else if out, err := exec.CommandContext(t.Context(), command[0], command[1:]...).CombinedOutput(); err == nil || err.Error() != sandbox.StartFailedState || !strings.Contains(string(out), "no-such-program") || !strings.Contains(string(out), "the mark\n") {
		t.Errorf("a program that cannot start: %q, %v", out, err)
	}
	if out, err := run(t, s, "exec no-such-program"); err == nil || !strings.Contains(out, "not found") {
		t.Errorf("%q, %v", out, err)
	}
}

// The vendors' programs run the commands of their agents in a sandbox of their own,
// which must work in this one.
func TestASandboxInTheSandbox(t *testing.T) {
	s, _ := newSandbox(t)
	if out, err := run(t, s, "bwrap --ro-bind / / --unshare-all --proc /proc --dev /dev --tmpfs /home/agent echo inner"); err != nil || out != "inner\n" {
		t.Errorf("%q, %v", out, err)
	}
}

func TestCheckNamesWhatIsWrong(t *testing.T) {
	sandboxtest.Need(t)
	if err := sandbox.Check(t.Context(), []string{"/no/such/directory"}); err == nil || !strings.Contains(err.Error(), "/no/such/directory") {
		t.Errorf("%v", err)
	}
	t.Setenv("PATH", t.TempDir())
	if err := sandbox.Check(t.Context(), nil); err == nil || !strings.Contains(err.Error(), "no bubblewrap") {
		t.Errorf("%v", err)
	}
}
