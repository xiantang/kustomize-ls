// Command kustomize-ls is a Language Server for Kustomize. It speaks LSP over
// stdio; stdout is reserved for the protocol and logs go to stderr or a file.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"

	"github.com/xiantang/kustomize-ls/internal/lsp"
)

// version is overridden at build time with -ldflags "-X main.version=...".
var version = ""

func main() {
	showVersion := flag.Bool("version", false, "print version and exit")
	logFile := flag.String("log-file", "", "append logs to this file instead of stderr")
	_ = flag.Bool("stdio", true, "communicate over stdio (the only transport; accepted for client compatibility)")
	flag.Parse()

	if *showVersion {
		fmt.Println(lsp.Name, resolveVersion())
		return
	}

	logOut := io.Writer(os.Stderr)
	if *logFile != "" {
		f, err := os.OpenFile(*logFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s: open log file: %v\n", lsp.Name, err)
			os.Exit(2)
		}
		defer f.Close()
		logOut = f
	}
	logger := log.New(logOut, lsp.Name+": ", log.LstdFlags)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// Logged once signal handling is in place; e2e tests wait for it.
	logger.Printf("%s %s started (pid %d)", lsp.Name, resolveVersion(), os.Getpid())

	err := lsp.New(resolveVersion(), logger).Serve(ctx, stdio{})
	if errors.Is(err, lsp.ErrExitWithoutShutdown) {
		os.Exit(1)
	}
	if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, io.EOF) {
		logger.Printf("server stopped: %v", err)
	}
}

func resolveVersion() string {
	if version != "" {
		return version
	}
	return buildVersion(debug.ReadBuildInfo())
}

func buildVersion(bi *debug.BuildInfo, ok bool) string {
	if ok && bi.Main.Version != "" {
		return bi.Main.Version
	}
	return "devel"
}

// stdio joins stdin and stdout into the io.ReadWriteCloser the transport needs.
type stdio struct{}

func (stdio) Read(p []byte) (int, error)  { return os.Stdin.Read(p) }
func (stdio) Write(p []byte) (int, error) { return os.Stdout.Write(p) }
func (stdio) Close() error {
	return errors.Join(os.Stdin.Close(), os.Stdout.Close())
}
