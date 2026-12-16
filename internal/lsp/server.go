// Package lsp adapts the server's core packages to the Language Server
// Protocol. It is the only package that imports go.lsp.dev/protocol.
package lsp

import (
	"context"
	"errors"
	"io"
	"log"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"go.lsp.dev/jsonrpc2"
	"go.lsp.dev/protocol"
	lspuri "go.lsp.dev/uri"

	"github.com/xiantang/kustomize-ls/internal/crd"
	"github.com/xiantang/kustomize-ls/internal/document"
	"github.com/xiantang/kustomize-ls/internal/kustomize"
	"github.com/xiantang/kustomize-ls/internal/uri"
	"github.com/xiantang/kustomize-ls/internal/workspace"
)

// Name is the server name reported to clients.
const Name = "kustomize-ls"

// ErrExitWithoutShutdown signals that the client sent exit out of sequence.
// The LSP requires an exit status of 1 in this case.
var ErrExitWithoutShutdown = errors.New("received exit without shutdown")

// shutdownGrace bounds how long Serve waits for the connection to wind down
// after its context is cancelled.
const shutdownGrace = 500 * time.Millisecond

// Server implements the subset of protocol.Server that kustomize-ls supports.
// Unimplemented requests answer "method not found" via UnimplementedServer.
type Server struct {
	protocol.UnimplementedServer

	version string
	logger  *log.Logger
	store   *document.Store

	mu       sync.Mutex
	lastGood map[string]parsed       // path -> last successful parse
	stop     context.CancelCauseFunc // ends Serve; set while serving
	phase    sessionPhase
	roots    []string              // workspace roots from initialize
	uris     map[string]lspuri.URI // open document path -> URI as the client sent it

	dirty chan struct{} // signals the diagnostics worker

	index        *workspace.Index
	watchDynamic bool // client supports dynamic didChangeWatchedFiles registration
	renameFiles  bool // client applies file renames in workspace edits

	crdPaths    []string            // crdPaths setting
	crdExpanded map[string][]string // root -> files matched by crdPaths, nil until watching
	crdCache    *crd.Cache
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
		index:    workspace.NewIndex(false),
		uris:     make(map[string]lspuri.URI),
		dirty:    make(chan struct{}, 1),
		crdCache: crd.NewCache(),
	}
}

// Serve runs the server on rwc until the connection closes or the client
// sends `exit`.
func (s *Server) Serve(ctx context.Context, rwc io.ReadWriteCloser) error {
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	// Install stop before newConn starts the read loop, so an `exit` that is
	// already buffered on rwc still finds it.
	s.mu.Lock()
	s.stop = stop
	s.mu.Unlock()
	_, conn, client := newConn(ctx, s, jsonrpc2.NewStream(rwc))
	go s.diagnosticsLoop(ctx, client, conn.Done())

	select {
	case <-ctx.Done():
		// conn.Close waits for the read loop to exit, but that loop may be
		// stuck in a read nothing can interrupt (os.Stdin on a terminal or
		// an idle pipe). Close in the background and give up waiting after
		// a grace period so SIGINT/SIGTERM always stop the process.
		go func() { _ = conn.Close() }()
		select {
		case <-conn.Done():
		case <-time.After(shutdownGrace):
		}
	case <-conn.Done():
	}
	// The read loop can finish concurrently with exit.
	if err := context.Cause(ctx); err != nil {
		return err
	}
	return conn.Err()
}

// Initialize records the workspace roots and advertises full-document sync,
// go to definition and find references. Positions use the default UTF-16
// encoding.
func (s *Server) Initialize(_ context.Context, params *protocol.InitializeParams) (*protocol.InitializeResult, error) {
	roots := workspaceRoots(params)
	dynamic := false
	if ws := params.Capabilities.Workspace; ws != nil && ws.DidChangeWatchedFiles != nil && ws.DidChangeWatchedFiles.DynamicRegistration != nil {
		dynamic = *ws.DidChangeWatchedFiles.DynamicRegistration
	}
	renameFiles := false
	// Resource operations only exist inside documentChanges, so advertising
	// them implies documentChanges support (Neovim sets only the former).
	if ws := params.Capabilities.Workspace; ws != nil && ws.WorkspaceEdit != nil {
		renameFiles = slices.Contains(ws.WorkspaceEdit.ResourceOperations, protocol.ResourceOperationKindRename)
	}
	s.mu.Lock()
	s.phase = awaitingInitialized
	s.roots = roots
	s.watchDynamic = dynamic
	s.renameFiles = renameFiles
	if paths, ok := parseCRDPaths(params.InitializationOptions); ok {
		s.crdPaths = paths
	}
	s.mu.Unlock()
	s.logger.Printf("workspace roots: %v", roots)

	openClose := true
	change := protocol.TextDocumentSyncKindFull
	return &protocol.InitializeResult{
		Capabilities: protocol.ServerCapabilities{
			TextDocumentSync: &protocol.TextDocumentSyncOptions{
				OpenClose: &openClose,
				Change:    &change,
				Save:      protocol.Boolean(true),
			},
			DefinitionProvider:   protocol.Boolean(true),
			ReferencesProvider:   protocol.Boolean(true),
			HoverProvider:        protocol.Boolean(true),
			DocumentLinkProvider: &protocol.DocumentLinkOptions{},
			CompletionProvider: &protocol.CompletionOptions{
				TriggerCharacters: []string{"/", " ", "="},
			},
			RenameProvider: &protocol.RenameOptions{PrepareProvider: &prepareRename},
			Workspace: &protocol.WorkspaceOptions{FileOperations: &protocol.FileOperationOptions{
				WillRename: protocol.FileOperationRegistrationOptions{Filters: []protocol.FileOperationFilter{
					{Scheme: &fileScheme, Pattern: protocol.FileOperationPattern{Glob: "**"}},
				}},
			}},
			ExecuteCommandProvider: protocol.ExecuteCommandOptions{
				Commands: []string{CommandBuild},
			},
		},
		ServerInfo: protocol.ServerInfo{
			Name:    Name,
			Version: protocol.NewOptional(s.version),
		},
	}, nil
}

// watchRegistration asks the client to report files created or deleted
// anywhere (a reference may start or stop resolving) and changes to
// kustomizations and potential CRD schema files.
const watchRegistration = `{"watchers":[` +
	`{"globPattern":"**/*","kind":5},` +
	`{"globPattern":"**/*.{yaml,yml,json}","kind":2},` +
	`{"globPattern":"**/Kustomization","kind":2}]}`

// Initialized registers file watching when the client supports it.
func (s *Server) Initialized(ctx context.Context, _ *protocol.InitializedParams) error {
	s.mu.Lock()
	s.phase = running
	dynamic := s.watchDynamic
	s.mu.Unlock()
	// newConn installs the dispatcher before starting the read loop, so it
	// is available even if initialized arrives before newConn returns.
	client, ok := protocol.ClientFromContext(ctx)
	if !ok || !dynamic {
		return nil
	}
	// This handler runs on the read loop; a request back to the client must
	// not block it, or the client's response could never be read. The
	// notification context is pooled, so don't retain it in the goroutine.
	go func() {
		err := client.RegisterCapability(context.Background(), &protocol.RegistrationParams{
			Registrations: []protocol.Registration{{
				ID:              "kustomize-ls-watch",
				Method:          protocol.MethodWorkspaceDidChangeWatchedFiles,
				RegisterOptions: protocol.LSPAny(watchRegistration),
			}},
		})
		if err != nil {
			s.logger.Printf("register file watching: %v", err)
			return
		}
		// Start with fresh lists only after the client has confirmed it
		// will report creates and deletes. Earlier queries may still run.
		s.mu.Lock()
		s.index = workspace.NewIndex(true)
		s.crdExpanded = make(map[string][]string)
		s.mu.Unlock()
		s.scheduleDiagnostics()
	}()
	return nil
}

// DidChangeWatchedFiles drops cached directory scans and re-checks
// diagnostics after files change on disk.
func (s *Server) DidChangeWatchedFiles(_ context.Context, params *protocol.DidChangeWatchedFilesParams) error {
	for _, event := range params.Changes {
		if event.Type != protocol.FileChangeTypeChanged {
			s.workspaceIndex().InvalidateFiles()
			s.invalidateCRDFiles()
			break
		}
	}
	s.scheduleDiagnostics()
	return nil
}

// Shutdown stops accepting work while the client prepares to send exit.
func (s *Server) Shutdown(context.Context) error {
	s.mu.Lock()
	s.phase = shutDown
	s.mu.Unlock()
	return nil
}

// Exit ends Serve. It cancels Serve's context rather than closing the
// connection directly: closing waits for the read loop, which may be blocked
// on a stdin the client keeps open after sending exit.
func (s *Server) Exit(context.Context) error {
	s.mu.Lock()
	stop := s.stop
	var cause error
	if s.phase != shutDown {
		cause = ErrExitWithoutShutdown
	}
	s.mu.Unlock()
	if stop != nil {
		stop(cause)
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

func (s *Server) workspaceIndex() *workspace.Index {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.index
}

// rootsFor returns the directories to scan for a query about path.
func (s *Server) rootsFor(path string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return workspace.Roots(s.roots, path)
}
