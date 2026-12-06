// Package lsp adapts the server's core packages to the Language Server
// Protocol. It is the only package that imports go.lsp.dev/protocol.
package lsp

import (
	"context"
	"io"
	"log"
	"path/filepath"
	"sync"

	"go.lsp.dev/jsonrpc2"
	"go.lsp.dev/protocol"

	"github.com/xiantang/kustomize-ls/internal/document"
	"github.com/xiantang/kustomize-ls/internal/kustomize"
	"github.com/xiantang/kustomize-ls/internal/uri"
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
	roots    []string // workspace roots from initialize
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

// Initialize records the workspace roots and advertises full-document sync,
// go to definition and find references. Positions use the default UTF-16
// encoding.
func (s *Server) Initialize(_ context.Context, params *protocol.InitializeParams) (*protocol.InitializeResult, error) {
	roots := workspaceRoots(params)
	s.mu.Lock()
	s.roots = roots
	s.mu.Unlock()
	s.logger.Printf("workspace roots: %v", roots)

	openClose := true
	change := protocol.TextDocumentSyncKindFull
	return &protocol.InitializeResult{
		Capabilities: protocol.ServerCapabilities{
			TextDocumentSync: &protocol.TextDocumentSyncOptions{
				OpenClose: &openClose,
				Change:    &change,
			},
			DefinitionProvider: protocol.Boolean(true),
			ReferencesProvider: protocol.Boolean(true),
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

// workspaceRoots extracts filesystem roots from workspaceFolders, falling
// back to the deprecated rootUri and rootPath.
func workspaceRoots(params *protocol.InitializeParams) []string {
	if params == nil {
		return nil
	}
	var roots []string
	if folders, ok := params.WorkspaceFolders.Get(); ok {
		for _, f := range folders {
			if p, err := uri.ToPath(string(f.URI)); err == nil {
				roots = append(roots, p)
			}
		}
	}
	if len(roots) == 0 && params.RootURI != nil {
		if p, err := uri.ToPath(string(*params.RootURI)); err == nil {
			roots = append(roots, p)
		}
	}
	if len(roots) == 0 {
		if p, ok := params.RootPath.Get(); ok && p != "" {
			roots = append(roots, filepath.Clean(p))
		}
	}
	return roots
}
