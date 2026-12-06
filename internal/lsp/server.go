// Package lsp adapts the server's core packages to the Language Server
// Protocol. It is the only package that imports go.lsp.dev/protocol.
package lsp

import (
	"context"
	"io"
	"log"
	"sync"

	"go.lsp.dev/jsonrpc2"
	"go.lsp.dev/protocol"

	"github.com/xiantang/kustomize-ls/internal/document"
	"github.com/xiantang/kustomize-ls/internal/kustomize"
)

// Name is the server name reported to clients.
const Name = "kustomize-ls"

// Server implements the subset of protocol.Server that kustomize-ls supports.
// Unimplemented requests answer "method not found" via UnimplementedServer.
type Server struct {
	protocol.UnimplementedServer

	version string
	logger  *log.Logger
	store   *document.Store

	mu       sync.Mutex
	lastGood map[string]parsed // path -> last successful parse
	conn     jsonrpc2.Conn
}

// parsed is a successful parse together with the content it came from, so a
// later failed parse can reuse refs whose source text is unchanged.
type parsed struct {
	version int32
	content []byte
	file    *kustomize.File
}

var _ protocol.Server = (*Server)(nil)

// New returns a server. logger receives diagnostics about the server itself
// and must not write to stdout when serving over stdio.
func New(version string, logger *log.Logger) *Server {
	if logger == nil {
		logger = log.New(io.Discard, "", 0)
	}
	return &Server{
		version:  version,
		logger:   logger,
		store:    document.NewStore(),
		lastGood: make(map[string]parsed),
	}
}

// Serve runs the server on rwc until the connection closes or the client
// sends `exit`.
func (s *Server) Serve(ctx context.Context, rwc io.ReadWriteCloser) error {
	_, conn := newConn(ctx, s, jsonrpc2.NewStream(rwc))
	s.mu.Lock()
	s.conn = conn
	s.mu.Unlock()

	select {
	case <-ctx.Done():
		_ = conn.Close()
		<-conn.Done()
		return ctx.Err()
	case <-conn.Done():
		return conn.Err()
	}
}

// Initialize advertises full-document sync and go to definition. Positions
// use the default UTF-16 encoding.
func (s *Server) Initialize(_ context.Context, _ *protocol.InitializeParams) (*protocol.InitializeResult, error) {
	openClose := true
	change := protocol.TextDocumentSyncKindFull
	return &protocol.InitializeResult{
		Capabilities: protocol.ServerCapabilities{
			TextDocumentSync: &protocol.TextDocumentSyncOptions{
				OpenClose: &openClose,
				Change:    &change,
			},
			DefinitionProvider: protocol.Boolean(true),
		},
		ServerInfo: protocol.ServerInfo{
			Name:    Name,
			Version: protocol.NewOptional(s.version),
		},
	}, nil
}

// Initialized is a no-op.
func (s *Server) Initialized(context.Context, *protocol.InitializedParams) error { return nil }

// Shutdown is a no-op: the server holds no external resources.
func (s *Server) Shutdown(context.Context) error { return nil }

// Exit closes the connection, which ends Serve.
func (s *Server) Exit(context.Context) error {
	s.mu.Lock()
	conn := s.conn
	s.mu.Unlock()
	if conn != nil {
		go func() { _ = conn.Close() }() // don't close from inside the handler
	}
	return nil
}

// SetTrace is accepted and ignored.
func (s *Server) SetTrace(context.Context, *protocol.SetTraceParams) error { return nil }
