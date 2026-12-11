// Package api exposes the loopback HTTP/SSE interface.
package api

import (
	"context"
	"net"
	"net/http"

	"github.com/medivhc/agent-runtime/internal/audit"
	"github.com/medivhc/agent-runtime/internal/engine"
	"github.com/medivhc/agent-runtime/internal/errs"
	"github.com/medivhc/agent-runtime/internal/session"
)

// Deps are the API's collaborators.
type Deps struct {
	Engine   *engine.Engine
	Sessions *session.Manager
	Audit    audit.Reader
	Token    string
	MaxBody  int64
	Version  string
}

// Server is the HTTP API server.
type Server struct {
	deps Deps
	mux  *http.ServeMux
}

// New builds the API server.
func New(d Deps) *Server {
	return &Server{deps: d, mux: http.NewServeMux()}
}

// Handler returns the HTTP handler.
func (s *Server) Handler() http.Handler {
	return s.mux
}

// Serve runs the HTTP server until ctx is cancelled.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	return errs.ErrNotImplemented
}
