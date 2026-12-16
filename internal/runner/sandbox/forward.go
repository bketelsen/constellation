package sandbox

import (
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"syscall"
)

// A sandbox with a proxy has only a loopback interface of its own. This program, started
// again in there, connects a port of it to the proxy's socket and then becomes the
// program that the sandbox is for.
const (
	forwardName = "constellation-sandbox-run"
	serveName   = "constellation-sandbox-forward"
	toolsName   = "constellation-sandbox-tools"
)

// ToolsCommand, started in a sandbox with Tools, connects its input and output to that socket.
var ToolsCommand = []string{initPath, toolsName}

// StartFailed is the exit status of a sandbox that could not start its program or the
// forwarder, after it printed Sandbox.StartMark. The program never ran, so it says nothing
// about the commit. The status alone does not say so, as a program may return it.
const StartFailed = 199

// StartFailedState is the State of a session.ExitError for StartFailed.
const StartFailedState = "exit status 199"

func init() {
	if len(os.Args) > 3 && os.Args[1] == forwardName {
		fmt.Fprintln(os.Stderr, "sandbox:", become(os.Args[3:]))
		fmt.Fprintln(os.Stderr, os.Args[2])
		os.Exit(StartFailed)
	}
	if len(os.Args) == 2 && os.Args[1] == serveName {
		forward(os.NewFile(3, "listener"))
		os.Exit(1)
	}
	if len(os.Args) == 2 && os.Args[1] == toolsName {
		if err := pipeTools(); err != nil {
			fmt.Fprintln(os.Stderr, "sandbox:", err)
			os.Exit(1)
		}
		os.Exit(0)
	}
}

// become starts the forwarder and replaces this process with the program, which so keeps
// its files, its signals and its exit status.
func become(program []string) error {
	path, err := exec.LookPath(program[0])
	if err != nil {
		return err
	}
	// Listening before the program starts, so that its first connection waits.
	ln, err := net.Listen("tcp", proxyPort)
	if err != nil {
		return err
	}
	file, err := ln.(*net.TCPListener).File()
	if err != nil {
		return err
	}
	server := exec.Command(initPath, serveName)
	server.ExtraFiles = []*os.File{file}
	if err := server.Start(); err != nil {
		return err
	}
	return syscall.Exec(path, program, os.Environ())
}

// pipeTools ends when the other side has closed the socket, after what was asked has its answer.
func pipeTools() error {
	conn, err := net.Dial("unix", toolsPath)
	if err != nil {
		return err
	}
	go func() {
		_, _ = io.Copy(conn, os.Stdin)
		_ = conn.(*net.UnixConn).CloseWrite()
	}()
	_, err = io.Copy(os.Stdout, conn)
	return err
}

func forward(file *os.File) {
	ln, err := net.FileListener(file)
	if err != nil {
		return
	}
	for {
		near, err := ln.Accept()
		if err != nil {
			return
		}
		go func() {
			far, err := net.Dial("unix", socketPath)
			if err != nil {
				_ = near.Close()
				return
			}
			join(near, far)
		}()
	}
}

// join copies both ways until both have ended. The end of one way reaches the other side
// as such, because a program may still read after its last write.
func join(a, b net.Conn) {
	done := make(chan struct{})
	one := func(to, from net.Conn) {
		_, err := io.Copy(to, from)
		if half, ok := to.(interface{ CloseWrite() error }); ok && err == nil {
			_ = half.CloseWrite()
		} else {
			_, _ = a.Close(), b.Close()
		}
	}
	go func() {
		one(a, b)
		close(done)
	}()
	one(b, a)
	<-done
	_, _ = a.Close(), b.Close()
}
