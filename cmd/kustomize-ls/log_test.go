//go:build unix

package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"
)

func TestBuildVersion(t *testing.T) {
	if got := buildVersion(nil, false); got != "devel" {
		t.Fatalf("missing build info: got %q", got)
	}
	var bi debug.BuildInfo
	if got := buildVersion(&bi, true); got != "devel" {
		t.Fatalf("unversioned module: got %q", got)
	}
	bi.Main.Version = "v1.2.3"
	if got := buildVersion(&bi, true); got != bi.Main.Version {
		t.Fatalf("module version: got %q, want %q", got, bi.Main.Version)
	}
}

func TestMalformedTransport(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), binPath)
	cmd.Stdin = strings.NewReader("Content-Length: invalid\r\n\r\n")
	var logs bytes.Buffer
	cmd.Stderr = &logs
	out, err := cmd.Output()
	if err != nil || len(out) != 0 || !strings.Contains(logs.String(), "server stopped: jsonrpc2: invalid message header") {
		t.Fatalf("malformed frame: err=%v stdout=%q stderr=%q", err, out, logs.String())
	}
}

func TestVersionOverride(t *testing.T) {
	old := version
	t.Cleanup(func() { version = old })
	version = "v1.2.3-test"
	if got := resolveVersion(); got != version {
		t.Fatalf("resolveVersion() = %q, want %q", got, version)
	}
}

func TestLogFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.log")
	for i := 1; i <= 2; i++ {
		// Empty stdin ends the session. Logs must stay off the protocol stream.
		out, err := exec.CommandContext(t.Context(), binPath, "--log-file", path).CombinedOutput()
		if err != nil || len(out) != 0 {
			t.Fatalf("launch %d: %v, unexpected output %q", i, err, out)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Count(string(data), "started (pid ") != i {
			t.Fatalf("launch %d: expected appended startup log, got %q", i, data)
		}
	}
}

func TestInvalidLogFile(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), binPath, "--log-file", t.TempDir())
	out, err := cmd.Output()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 2 || len(out) != 0 || !strings.Contains(string(exit.Stderr), "open log file") {
		t.Fatalf("want exit 2 with log error on stderr; stdout=%q, err=%v", out, err)
	}
}
