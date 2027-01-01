//go:build unix

// End-to-end tests: build the real binary and drive it as a subprocess over
// stdio, the way an editor (or a user in a terminal) would.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// exitTimeout is how long the process may take to exit; the server's own
// shutdown grace is 500ms, so this leaves ample headroom on slow CI.
const exitTimeout = 5 * time.Second

var binPath string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "kustomize-ls-e2e")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	binPath = filepath.Join(dir, "kustomize-ls")
	args := []string{"build", "-o", binPath}
	if mode := testing.CoverMode(); mode != "" && os.Getenv("GOCOVERDIR") != "" {
		// go test sets GOCOVERDIR and merges what the subprocess records there
		// into the test's own profile, provided both instrument the same
		// packages: run with -coverpkg=./... to see main covered.
		args = append(args, "-cover", "-covermode="+mode)
	}
	build := exec.Command("go", append(args, ".")...)
	build.Stdout, build.Stderr = os.Stderr, os.Stderr
	if err := build.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "build kustomize-ls:", err)
		os.RemoveAll(dir)
		os.Exit(1)
	}
	// The first launch of a fresh binary can be slow (e.g. macOS code
	// scanning); pay that cost here rather than inside a timed test.
	_ = exec.Command(binPath, "--version").Run()
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// proc is a running kustomize-ls with its stdio attached to pipes.
type proc struct {
	t      *testing.T
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *bufio.Reader
	ready  chan struct{} // closed once the server logs that it started
	exited chan error
}

func start(t *testing.T, args ...string) *proc {
	t.Helper()
	cmd := exec.Command(binPath, args...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p := &proc{
		t: t, cmd: cmd, stdin: stdin, stdout: bufio.NewReader(stdout),
		ready: make(chan struct{}), exited: make(chan error, 1),
	}
	logsDone := make(chan struct{})
	go func() {
		// Forward server logs to the test log and detect the startup line.
		defer close(logsDone)
		sc := bufio.NewScanner(stderr)
		started := false
		for sc.Scan() {
			t.Logf("server: %s", sc.Text())
			if !started && strings.Contains(sc.Text(), " started (pid ") {
				started = true
				close(p.ready)
			}
		}
	}()
	go func() {
		<-logsDone // Wait must not run before stderr is drained
		p.exited <- cmd.Wait()
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = stdin.Close()
	})
	return p
}

// waitExit fails the test unless the process exits successfully in time.
func (p *proc) waitExit(why string) {
	p.t.Helper()
	p.waitStatus(why, 0)
}

func (p *proc) waitStatus(why string, want int) {
	p.t.Helper()
	select {
	case err := <-p.exited:
		if p.cmd.ProcessState == nil || p.cmd.ProcessState.ExitCode() != want {
			p.t.Fatalf("%s: process exited with %v, want status %d", why, err, want)
		}
	case <-time.After(exitTimeout):
		p.t.Fatalf("%s: process still running after %v", why, exitTimeout)
	}
}

// signal sends sig once the server has installed its signal handler. Sent
// earlier, the default action would kill the process and hide a hang.
func (p *proc) signal(sig syscall.Signal) {
	p.t.Helper()
	select {
	case <-p.ready:
	case <-time.After(exitTimeout):
		p.t.Fatal("server never logged its startup line")
	}
	// Let the read loop reach its blocking stdin read, where issue #4 hung.
	time.Sleep(100 * time.Millisecond)
	if err := p.cmd.Process.Signal(sig); err != nil {
		p.t.Fatalf("send %v: %v", sig, err)
	}
}

func (p *proc) send(msg map[string]any) {
	p.t.Helper()
	msg["jsonrpc"] = "2.0"
	body, err := json.Marshal(msg)
	if err != nil {
		p.t.Fatal(err)
	}
	if _, err := fmt.Fprintf(p.stdin, "Content-Length: %d\r\n\r\n%s", len(body), body); err != nil {
		p.t.Fatalf("write %s: %v", msg["method"], err)
	}
}

// recv reads LSP messages until the response with the given id arrives,
// skipping server-initiated notifications and requests.
func (p *proc) recv(id int) map[string]any {
	p.t.Helper()
	type result struct {
		msg map[string]any
		err error
	}
	ch := make(chan result, 1)
	go func() {
		for {
			msg, err := readMessage(p.stdout)
			if err != nil || msg["id"] == float64(id) && msg["method"] == nil {
				ch <- result{msg, err}
				return
			}
		}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			p.t.Fatalf("read response %d: %v", id, r.err)
		}
		return r.msg
	case <-time.After(exitTimeout):
		p.t.Fatalf("no response to request %d", id)
		return nil
	}
}

func readMessage(r *bufio.Reader) (map[string]any, error) {
	length := -1
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		if v, ok := strings.CutPrefix(line, "Content-Length: "); ok {
			if length, err = strconv.Atoi(v); err != nil {
				return nil, err
			}
		}
	}
	if length < 0 {
		return nil, fmt.Errorf("missing Content-Length header")
	}
	body := make([]byte, length)
	if _, err := io.ReadFull(r, body); err != nil {
		return nil, err
	}
	var msg map[string]any
	return msg, json.Unmarshal(body, &msg)
}

// initialize performs the LSP handshake so the server is fully running.
func (p *proc) initialize() {
	p.t.Helper()
	p.send(map[string]any{"id": 1, "method": "initialize", "params": map[string]any{
		"processId":    nil,
		"rootUri":      nil,
		"capabilities": map[string]any{},
	}})
	if res := p.recv(1); res["result"] == nil {
		p.t.Fatalf("initialize: %v", res)
	}
	p.send(map[string]any{"method": "initialized", "params": map[string]any{}})
}

// Issue #4: running kustomize-ls by hand and pressing Ctrl-C must exit, even
// though stdin stays open and idle.
func TestSignalExitsWhileIdle(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			p := start(t)
			p.signal(sig)
			p.waitExit(sig.String() + " with idle stdin")
		})
	}
}

// Signals must also stop a server that an editor has already initialized.
func TestSignalExitsAfterInitialize(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			p := start(t, "--stdio")
			p.initialize()
			p.signal(sig)
			p.waitExit(sig.String() + " after initialize")
		})
	}
}

// Repeated Ctrl-C presses (as in the issue report) must not wedge or crash
// the process.
func TestRepeatedSIGINT(t *testing.T) {
	p := start(t)
	p.signal(syscall.SIGINT)
	for range 5 {
		_ = p.cmd.Process.Signal(syscall.SIGINT)
	}
	p.waitExit("repeated SIGINT")
}

// The editor closing the pipe is the normal way a server dies; keep it working.
func TestStdinEOFExits(t *testing.T) {
	p := start(t)
	p.initialize()
	if err := p.stdin.Close(); err != nil {
		t.Fatal(err)
	}
	p.waitExit("stdin closed")
}

// The LSP shutdown/exit sequence must end the process even though the client
// keeps stdin open, as editors commonly do.
func TestShutdownExit(t *testing.T) {
	p := start(t)
	p.initialize()
	p.send(map[string]any{"id": 2, "method": "shutdown"})
	if res := p.recv(2); res["error"] != nil {
		t.Fatalf("shutdown: %v", res)
	}
	p.send(map[string]any{"method": "exit"})
	p.waitExit("shutdown + exit")
}

func TestVersionFlag(t *testing.T) {
	out, err := exec.Command(binPath, "--version").Output()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(out), "kustomize-ls ") {
		t.Fatalf("--version output = %q", out)
	}
}

// An `exit` already buffered on stdin when the server starts reading must
// still end the process while stdin stays open.
func TestEarlyExit(t *testing.T) {
	p := start(t)
	p.send(map[string]any{"method": "exit"})
	p.waitStatus("early exit", 1)
}

func TestExitWithoutShutdown(t *testing.T) {
	p := start(t)
	p.initialize()
	p.send(map[string]any{"method": "exit"})
	p.waitStatus("exit without shutdown", 1)
}

func TestRequestLifecycle(t *testing.T) {
	p := start(t)
	reject := func(id int, method string, code int) {
		t.Helper()
		p.send(map[string]any{"method": method, "id": id, "params": map[string]any{}})
		res := p.recv(id)
		if e, ok := res["error"].(map[string]any); !ok || e["code"] != float64(code) {
			t.Fatalf("%s: got %v, want error %d", method, res, code)
		}
	}
	reject(2, "textDocument/hover", -32002)
	reject(3, "shutdown", -32002)
	// Notifications and malformed requests cannot advance the handshake.
	p.send(map[string]any{"method": "initialize", "params": map[string]any{}})
	p.send(map[string]any{"id": 8, "method": "initialize", "params": false})
	if res := p.recv(8); res["error"] == nil {
		t.Fatalf("malformed initialize: %v", res)
	}
	reject(9, "textDocument/hover", -32002)
	p.initialize()
	p.send(map[string]any{"method": "shutdown"})
	reject(4, "initialize", -32600)
	p.send(map[string]any{"id": 5, "method": "shutdown"})
	if res := p.recv(5); res["error"] != nil {
		t.Fatalf("shutdown: %v", res)
	}
	reject(6, "textDocument/hover", -32600)
	reject(7, "shutdown", -32600)
	p.send(map[string]any{"method": "exit"})
	p.waitExit("exit after rejected requests")
}
