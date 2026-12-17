// Package sandbox puts a program into a bubblewrap sandbox (ADR-0019). The program
// sees the system read-only, the few directories that it is given, and no network but
// an allow list of hosts, through a proxy of this process.
package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Where a sandboxed program finds its directories.
const (
	Work   = "/work"
	Home   = "/home/agent"
	Cache  = "/cache"
	Source = "/run/constellation/source.git"
	Out    = "/run/constellation/out"
	Config = "/run/constellation/config"
	SignIn = "/run/constellation/signin"

	// The home of a program with a sign-in, which is empty and read-only.
	programHome = "/run/constellation/home"
	systemPath  = "/usr/local/bin:/usr/bin:/bin"
	toolPath    = Cache + "/mise/shims:" + systemPath

	initPath   = "/run/constellation/init"
	socketPath = "/run/constellation/egress.sock"
	toolsPath  = "/run/constellation/tools.sock"
	proxyPort  = "127.0.0.1:3128"
)

// etc has what programs need from /etc. Nothing in it is a secret, and the rest of /etc
// is not there.
var etc = []string{"alternatives", "ca-certificates", "group", "hosts", "ld.so.cache", "ld.so.conf", "ld.so.conf.d", "localtime",
	"mime.types", "nsswitch.conf", "os-release", "passwd", "pki", "protocols", "services", "ssl"}

// Label is the label of a runner that puts each task in a sandbox, and so can do the
// steps of a delivery.
const Label = "sandbox"

// LabelRefine is the label of a runner that also knows the step refine.
const LabelRefine = "step:refine"

// LabelLook is the label of a runner that also knows the step look.
const LabelLook = "step:look"

// CommandEnv is the environment that the commands of an agent need, as NAME=value. A program
// with a sign-in does not have it: what it starts outside of its own sandbox, such as a shell,
// would run the files of a home, or the programs of a PATH, that the agent can write. So the
// program has to give it to the commands.
var CommandEnv = []string{"HOME=" + Home, "PATH=" + toolPath}

// Sandbox says what a program sees. All paths are absolute.
type Sandbox struct {
	// Work, Home and Tmp are the directories that it can write to, at Work, Home and
	// /tmp.
	Work, Home, Tmp string
	// Source is a git repository that it can read at Source, and Out a directory that it
	// can write to at Out. "" leaves them out.
	Source, Out string
	// Config has files for the program, which it can read at Config. SignIn is the folder of
	// its sign-in, at SignIn, where it can also write: a program refreshes its own. What git
	// starts for it cannot read that folder, and its HOME and PATH have nothing that an agent
	// can write, see CommandEnv. "" leaves them out.
	Config, SignIn string
	// Cache is at Cache. With Layer, a directory on the same disk, what the program
	// writes there goes to Layer. Without it, Cache itself changes.
	Cache, Layer string
	// Programs are files and directories that it can read at the same path as here,
	// next to the system's /usr.
	Programs []string
	// Env has more variables, as NAME=value.
	Env []string
	// Proxy is the socket of a Proxy, and "" means no network at all.
	Proxy string
	// Tools is the socket of a server of tools, which ToolsCommand connects to in the sandbox. It needs a
	// Proxy. "" means none.
	Tools string
	// StartMark is a text that a sandbox with a Proxy prints, on a line of its own, when it
	// cannot start its program. Only with it does the exit status StartFailed say so: a
	// program may return that status too.
	StartMark string
}

// Command returns the command line that runs a program in the sandbox. Its environment
// is only what the sandbox sets.
func (s Sandbox) Command(program ...string) ([]string, error) {
	bwrap, err := exec.LookPath("bwrap")
	if err != nil {
		return nil, errors.New("no bubblewrap (bwrap) on this machine")
	}
	// bwrap stays in the sandbox as process 1, where the program can read the environment
	// that bwrap was started with. --clearenv is only for the program's own.
	args := []string{"/usr/bin/env", "-i", bwrap, "--unshare-user", "--unshare-all", "--die-with-parent", "--new-session", "--clearenv", "--hostname", "sandbox",
		"--tmpfs", "/", "--ro-bind", "/usr", "/usr"}
	for _, name := range []string{"/bin", "/sbin", "/lib", "/lib32", "/lib64", "/libx32"} {
		if target, err := os.Readlink(name); err == nil {
			args = append(args, "--symlink", target, name)
		} else if _, err := os.Stat(name); err == nil {
			args = append(args, "--ro-bind", name, name)
		}
	}
	for _, name := range etc {
		args = append(args, "--ro-bind-try", "/etc/"+name, "/etc/"+name)
	}
	args = append(args, "--proc", "/proc", "--dev", "/dev", "--bind", s.Tmp, "/tmp", "--bind", s.Home, Home, "--bind", s.Work, Work)
	if s.Source != "" {
		args = append(args, "--ro-bind", s.Source, Source)
	}
	if s.Out != "" {
		args = append(args, "--bind", s.Out, Out)
	}
	if s.Config != "" {
		args = append(args, "--ro-bind", s.Config, Config)
	}
	home, path := Home, systemPath
	if s.Cache != "" {
		path = toolPath
	}
	if s.SignIn != "" {
		// The root is read-only in the end, and so is this directory.
		args = append(args, "--bind", s.SignIn, SignIn, "--dir", programHome)
		home, path = programHome, systemPath
	}
	env := []string{"HOME=" + home, "USER=agent", "LOGNAME=agent", "SHELL=/bin/bash", "LANG=C.UTF-8", "TMPDIR=/tmp"}
	if s.Cache != "" {
		env = append(env, "MISE_DATA_DIR="+Cache+"/mise", "MISE_CACHE_DIR="+Cache+"/mise-cache", "MISE_STATE_DIR="+Cache+"/mise-state",
			"MISE_YES=1", "MISE_TRUSTED_CONFIG_PATHS="+Work, "GOMODCACHE="+Cache+"/go-mod", "GOCACHE="+Cache+"/go-build", "npm_config_cache="+Cache+"/npm")
		if s.Layer == "" {
			args = append(args, "--bind", s.Cache, Cache)
		} else {
			upper, work := filepath.Join(s.Layer, "upper"), filepath.Join(s.Layer, "work")
			if err := errors.Join(os.MkdirAll(upper, 0o700), os.MkdirAll(work, 0o700)); err != nil {
				return nil, err
			}
			args = append(args, "--overlay-src", s.Cache, "--overlay", upper, work, Cache)
		}
	}
	for _, name := range s.Programs {
		args = append(args, "--ro-bind", name, name)
	}
	if s.SignIn != "" {
		mounts, err := gitMounts(bwrap)
		if err != nil {
			return nil, err
		}
		args = append(args, mounts...)
		path = gitDir + ":" + path
	}
	if s.Proxy != "" {
		self, err := os.Executable()
		if err != nil {
			return nil, err
		}
		args = append(args, "--ro-bind", self, initPath, "--bind", s.Proxy, socketPath)
		if s.Tools != "" {
			args = append(args, "--bind", s.Tools, toolsPath)
		}
		program = append([]string{initPath, forwardName, s.StartMark}, program...)
		for _, name := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
			env = append(env, name+"=http://"+proxyPort)
		}
		env = append(env, "NO_PROXY=localhost,127.0.0.1,::1", "no_proxy=localhost,127.0.0.1,::1", "NODE_USE_ENV_PROXY=1")
	}
	for _, entry := range append(append(env, "PATH="+path), s.Env...) {
		name, value, _ := strings.Cut(entry, "=")
		args = append(args, "--setenv", name, value)
	}
	// Last, because each mount makes its own directory in the root.
	args = append(args, "--remount-ro", "/", "--chdir", Work, "--")
	return append(args, program...), nil
}

// Check says why this machine cannot run a sandbox. It tries one, with everything that
// a task's sandbox uses.
func Check(ctx context.Context, programs []string) error {
	if out, err := Try(ctx, Sandbox{Programs: programs}, "true"); err != nil {
		return fmt.Errorf("this machine cannot run a sandbox: %w: %s", err, out)
	}
	return nil
}

// Try runs a program in a sandbox with empty directories and no network, and returns what
// it prints.
func Try(ctx context.Context, s Sandbox, program ...string) (string, error) {
	dir, err := os.MkdirTemp("", "constellation-sandbox-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir) //nolint:errcheck // nothing of a task is in it
	s.Work, s.Home, s.Tmp = filepath.Join(dir, "repo"), filepath.Join(dir, "home"), filepath.Join(dir, "tmp")
	s.Cache, s.Layer = filepath.Join(dir, "cache"), filepath.Join(dir, "layer")
	for _, name := range []string{s.Work, s.Home, s.Tmp, s.Cache} {
		if err := os.Mkdir(name, 0o700); err != nil {
			return "", err
		}
	}
	command, err := s.Command(program...)
	if err != nil {
		return "", err
	}
	out, err := exec.CommandContext(ctx, command[0], command[1:]...).CombinedOutput()
	// The kernel makes a directory in the layer that only its owner can open again.
	_ = os.Chmod(filepath.Join(s.Layer, "work", "work"), 0o700)
	return strings.TrimSpace(string(out)), err
}
