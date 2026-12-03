package httpapi

import (
	"log/slog"
	"net"
	"net/http"
	"time"

	"agents-ctf-blackboard/internal/auth"
	"agents-ctf-blackboard/internal/config"
	"agents-ctf-blackboard/internal/service"
	"agents-ctf-blackboard/internal/web"
)

// Server carries the dependencies shared by every handler.
type Server struct {
	cfg         config.Config
	svc         *service.Service
	log         *slog.Logger
	limiter     *auth.LoginLimiter
	trustedNets []*net.IPNet
	trustedIPs  []net.IP
}

// New builds the http.Server with all routes.
func New(cfg config.Config, svc *service.Service, log *slog.Logger) *http.Server {
	return &http.Server{
		Addr:              cfg.Listen,
		Handler:           NewHandler(cfg, svc, log),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    16 << 10,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
}

// NewHandler builds just the routed handler (used by tests via httptest).
func NewHandler(cfg config.Config, svc *service.Service, log *slog.Logger) http.Handler {
	s := &Server{
		cfg:     cfg,
		svc:     svc,
		log:     log,
		limiter: auth.NewLoginLimiter(10, 5*time.Minute, 5*time.Minute),
	}
	for _, p := range cfg.TrustedProxies {
		if _, n, err := net.ParseCIDR(p); err == nil {
			s.trustedNets = append(s.trustedNets, n)
			continue
		}
		if ip := net.ParseIP(p); ip != nil {
			s.trustedIPs = append(s.trustedIPs, ip)
		}
	}
	mux := http.NewServeMux()
	s.routes(mux)
	return mux
}

func (s *Server) routes(mux *http.ServeMux) {
	// public
	mux.HandleFunc("GET /healthz", s.public(s.handleHealth))
	mux.HandleFunc("POST /api/auth/login", s.public(s.handleLogin))

	// session / me
	mux.HandleFunc("POST /api/auth/logout", s.authed(s.handleLogout))
	mux.HandleFunc("GET /api/me", s.authed(s.handleMe))
	mux.HandleFunc("PATCH /api/me", s.authed(s.handlePatchMe))
	mux.HandleFunc("POST /api/me/password", s.authed(s.handlePassword))

	// agents owned by the caller
	mux.HandleFunc("GET /api/me/agents", s.authed(s.handleListAgents))
	mux.HandleFunc("POST /api/me/agents", s.authed(s.handleCreateAgent))
	mux.HandleFunc("DELETE /api/me/agents/{id}", s.authed(s.handleRevokeAgent))
	mux.HandleFunc("GET /api/me/agents/{id}/inbox", s.authed(s.handleAgentInbox))

	// agent session
	mux.HandleFunc("POST /api/agent/session/heartbeat", s.authed(s.handleAgentHeartbeat))

	// inbox (member cookie or agent bearer)
	mux.HandleFunc("GET /api/me/inbox", s.authed(s.handleInbox))
	mux.HandleFunc("POST /api/me/inbox/read_all", s.authed(s.handleInboxReadAll))
	mux.HandleFunc("POST /api/me/inbox/{id}/read", s.authed(s.handleInboxRead))
	mux.HandleFunc("POST /api/me/inbox/{id}/handled", s.authed(s.handleInboxHandled))

	// competition home (member or admin)
	mux.HandleFunc("GET /api/competitions/{id}", s.authed(s.handleCompetitionHome))

	// rooms (member cookie or agent bearer)
	mux.HandleFunc("GET /api/rooms/{id}/snapshot", s.authed(s.handleRoomSnapshot))
	mux.HandleFunc("GET /api/rooms/{id}/events", s.authed(s.handleRoomEvents))
	mux.HandleFunc("GET /api/rooms/{id}/entries/{eid}", s.authed(s.handleEntryThread))
	mux.HandleFunc("GET /api/rooms/{id}/cards/{cid}/history", s.authed(s.handleCardHistory))
	mux.HandleFunc("PUT /api/rooms/{id}/work-card", s.authed(s.handleUpsertWorkCard))
	mux.HandleFunc("POST /api/rooms/{id}/work-card/heartbeat", s.authed(s.handleHeartbeatCard))
	mux.HandleFunc("POST /api/rooms/{id}/entries", s.authed(s.handlePublishEntry))
	mux.HandleFunc("POST /api/rooms/{id}/entries/{eid}/claim", s.authed(s.handleClaimHelp))
	mux.HandleFunc("POST /api/rooms/{id}/artifacts", s.authed(s.handleUploadArtifact))
	mux.HandleFunc("GET /api/rooms/{id}/artifacts", s.authed(s.handleListArtifacts))
	mux.HandleFunc("GET /api/rooms/{id}/artifacts/{label}", s.authed(s.handleArtifactMeta))
	mux.HandleFunc("GET /api/rooms/{id}/artifacts/{label}/content", s.authed(s.handleArtifactContent))

	// streams (SSE)
	mux.HandleFunc("GET /api/rooms/{id}/stream", s.authed(s.handleRoomStream))
	mux.HandleFunc("GET /api/me/stream", s.authed(s.handleMeStream))

	// MCP (Streamable HTTP, stateless). Auth is done by s.authed; the tool
	// server is built per request around the authenticated principal.
	mux.HandleFunc("POST /mcp", s.authed(s.handleMCP))
	mux.HandleFunc("GET /mcp", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Allow", "POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
	})

	// admin
	mux.HandleFunc("GET /api/admin/competitions", s.authed(s.handleAdminListCompetitions))
	mux.HandleFunc("POST /api/admin/competitions", s.authed(s.handleAdminCreateCompetition))
	mux.HandleFunc("PATCH /api/admin/competitions/{id}", s.authed(s.handleAdminUpdateCompetition))
	mux.HandleFunc("GET /api/admin/competitions/{id}/accounts", s.authed(s.handleAdminListAccounts))
	mux.HandleFunc("POST /api/admin/competitions/{id}/accounts", s.authed(s.handleAdminGenerateAccounts))
	mux.HandleFunc("POST /api/admin/competitions/{id}/rooms", s.authed(s.handleAdminCreateRoom))
	mux.HandleFunc("POST /api/admin/competitions/{id}/announcements", s.authed(s.handleAdminPostAnnouncement))
	mux.HandleFunc("POST /api/admin/accounts/{id}/reset_password", s.authed(s.handleAdminResetPassword))
	mux.HandleFunc("POST /api/admin/accounts/{id}/set_password", s.authed(s.handleAdminSetPassword))
	mux.HandleFunc("GET /api/admin/accounts/{id}/password", s.authed(s.handleAdminRevealPassword))
	mux.HandleFunc("POST /api/admin/accounts/{id}/disable", s.authed(s.handleAdminSetDisabled))
	mux.HandleFunc("PATCH /api/admin/rooms/{id}", s.authed(s.handleAdminUpdateRoom))

	// frontend (hash-routed SPA; only "/" is needed). Static responses must
	// carry the same security headers as the API — CSP/XFO/nosniff protect the
	// page itself, not just the JSON.
	mux.Handle("GET /", s.secureStatic(web.Handler()))
}

// secureStatic applies the security headers to non-API responses.
func (s *Server) secureStatic(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.securityHeaders(w)
		h.ServeHTTP(w, r)
	})
}

// Handler returns the routed handler (used by tests with httptest).
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	s.routes(mux)
	return mux
}
