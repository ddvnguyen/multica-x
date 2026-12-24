package moctmcp

// Streamable-HTTP front for the same tool surface (M-1116). The stdio server
// stays the daemon's per-task transport: its identity is environment, set once
// per process. A shared HTTP instance serves many callers, so identity travels
// on every request as headers instead. The tools, the moct client and the
// failure rule are the stdio server's own — only the framing differs.
//
// Trust: this handler trusts the X-Moct-* headers. It is meant to sit behind a
// gateway that authenticates the caller and OVERWRITES those headers from a
// per-caller binding (Caddy on ctrl-mcp), and to bind loopback. A request that
// reaches it without the required identity is refused, never defaulted.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

// Identity headers. Workspace and Expert are required; the rest are optional,
// matching Scope.
const (
	HeaderWorkspace  = "X-Moct-Workspace"
	HeaderExpert     = "X-Moct-Expert"
	HeaderReadExpert = "X-Moct-Read-Expert"
	HeaderTask       = "X-Moct-Task"
	HeaderChannel    = "X-Moct-Channel"
)

// ScopeFromHeaders reads the per-request identity.
func ScopeFromHeaders(h http.Header) Scope {
	get := func(name string) string { return strings.TrimSpace(h.Get(name)) }
	return Scope{
		WorkspaceRef:  get(HeaderWorkspace),
		ExpertRef:     get(HeaderExpert),
		ReadExpertRef: get(HeaderReadExpert),
		TaskRef:       get(HeaderTask),
		ChannelRef:    get(HeaderChannel),
	}
}

// HTTPHandler serves MCP over streamable HTTP at /mcp (single JSON response per
// POST, no SSE stream) and a liveness probe at /healthz. The server's own
// scope is ignored: identity comes from each request's headers.
func (s *Server) HTTPHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "ok\n")
	})
	mux.HandleFunc("/mcp", s.serveMCP)
	return mux
}

func (s *Server) serveMCP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		// No server-initiated stream and no sessions: GET/DELETE are not offered.
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBytes))
	if err != nil {
		writeHTTPFrame(w, http.StatusRequestEntityTooLarge, response{JSONRPC: "2.0", ID: json.RawMessage("null"),
			Error: &rpcError{Code: -32600, Message: "request body too large"}})
		return
	}
	var req request
	if err := json.Unmarshal(body, &req); err != nil || req.Method == "" {
		writeHTTPFrame(w, http.StatusBadRequest, response{JSONRPC: "2.0", ID: json.RawMessage("null"),
			Error: &rpcError{Code: -32700, Message: "request is not valid JSON-RPC"}})
		return
	}
	// Notifications take no reply (JSON-RPC), answered 202 per the transport.
	if len(req.ID) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	scope := ScopeFromHeaders(r.Header)
	// Fail closed on identity for the calls that act on memory. The protocol
	// handshake and tool listing carry no data, so they stay open to a
	// connectivity check; tools/call without identity is refused outright.
	if req.Method == "tools/call" && !scope.Complete() {
		writeHTTPFrame(w, http.StatusBadRequest, response{JSONRPC: "2.0", ID: req.ID,
			Error: &rpcError{Code: -32602, Message: "missing " + HeaderWorkspace + " / " + HeaderExpert + " identity header"}})
		return
	}

	// A per-request copy: Server is otherwise immutable, and the scope must not
	// leak between callers.
	reqServer := &Server{client: s.client, scope: scope, logger: s.logger}
	result, rpcErr := reqServer.handle(r.Context(), req)
	if result == nil && rpcErr == nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	writeHTTPFrame(w, http.StatusOK, response{JSONRPC: "2.0", ID: req.ID, Result: result, Error: rpcErr})
}

func writeHTTPFrame(w http.ResponseWriter, status int, frame response) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(frame)
}

// ServeHTTP runs the handler on addr until ctx is cancelled.
func (s *Server) ServeHTTP(ctx context.Context, addr string) error {
	srv := &http.Server{Addr: addr, Handler: s.HTTPHandler()}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	select {
	case <-ctx.Done():
		_ = srv.Shutdown(context.Background())
		return nil
	case err := <-errc:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}
