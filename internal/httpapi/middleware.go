package httpapi

import (
	"context"
	"errors"
	"net"
	"net/http"
	"runtime/debug"
	"strings"
	"time"

	"agents-ctf-blackboard/internal/auth"
	"agents-ctf-blackboard/internal/service"
)

type ctxKey int

const principalKey ctxKey = iota

func withPrincipal(ctx context.Context, p auth.Principal) context.Context {
	return context.WithValue(ctx, principalKey, p)
}

// Principal returns the authenticated principal, if any.
func Principal(ctx context.Context) (auth.Principal, bool) {
	p, ok := ctx.Value(principalKey).(auth.Principal)
	return p, ok
}

// resolvePrincipal authenticates via Bearer (agent) or cookie (member).
// A present-but-invalid Bearer header is an error; a stale cookie is
// treated as anonymous so the frontend can show the login page.
func (s *Server) resolvePrincipal(r *http.Request) (*auth.Principal, error) {
	if h := r.Header.Get("Authorization"); h != "" {
		tok, err := auth.ParseBearer(h)
		if err != nil {
			return nil, service.Unauthorized("Agent 令牌格式无效")
		}
		p, err := s.svc.PrincipalFromBearer(r.Context(), tok)
		if err != nil {
			return nil, err
		}
		return p, nil
	}
	if c := cookieToken(r); c != "" {
		p, err := s.svc.PrincipalFromSession(r.Context(), c)
		if err != nil {
			return nil, nil // expired/invalid cookie → anonymous
		}
		return p, nil
	}
	return nil, nil
}

// public wraps a handler that needs no authentication.
func (s *Server) public(h handlerFunc) http.HandlerFunc { return s.wrap(h, false) }

// authed wraps a handler that requires a principal; cookie-authenticated
// mutations additionally pass the Origin (CSRF) check.
func (s *Server) authed(h handlerFunc) http.HandlerFunc { return s.wrap(h, true) }

func (s *Server) wrap(h handlerFunc, requireAuth bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		defer func() {
			if v := recover(); v != nil {
				s.log.Error("panic", "err", v, "path", r.URL.Path, "stack", string(debug.Stack()))
				writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "服务器内部错误", "code": "internal"})
			}
		}()

		s.securityHeaders(w)
		w.Header().Set("X-Content-Type-Options", "nosniff")

		p, err := s.resolvePrincipal(r)
		if err != nil {
			writeError(w, err)
			return
		}
		if p != nil {
			r = r.WithContext(withPrincipal(r.Context(), *p))
		}
		if requireAuth && p == nil {
			w.Header().Set("Cache-Control", "no-store")
			writeError(w, service.Unauthorized("未登录"))
			return
		}
		if p != nil && p.ViaCookie && !isSafeMethod(r.Method) && !sameOrigin(r, s.cfg.PublicURL) {
			writeError(w, service.Forbidden("Origin 校验失败"))
			return
		}

		if err := h(w, r); err != nil {
			status := statusOf(err)
			if status >= 500 {
				s.log.Error("handler error", "err", err, "method", r.Method, "path", r.URL.Path)
			}
			writeError(w, err)
			return
		}
		s.log.Debug("request", "method", r.Method, "path", r.URL.Path, "ip", s.clientIP(r), "dur", time.Since(start))
	}
}

func isSafeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

func statusOf(err error) int {
	var ae *service.APIError
	if errors.As(err, &ae) {
		return ae.Status
	}
	return 500
}

func (s *Server) securityHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	if strings.HasPrefix(s.cfg.PublicURL, "https://") {
		h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
	}
	// The frontend is self-contained (no CDN); connect-src 'self' covers
	// fetch + EventSource on the same origin.
	h.Set("Content-Security-Policy",
		"default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
}

// clientIP honors X-Forwarded-For only when the direct peer is trusted.
func (s *Server) clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if ip := net.ParseIP(host); ip != nil && s.isTrustedProxy(ip) {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			first := strings.TrimSpace(strings.Split(xff, ",")[0])
			if net.ParseIP(first) != nil {
				return first
			}
		}
	}
	return host
}

func (s *Server) isTrustedProxy(ip net.IP) bool {
	for _, v := range s.trustedIPs {
		if v.Equal(ip) {
			return true
		}
	}
	for _, n := range s.trustedNets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// requireAdmin is a helper for admin handlers.
func requireAdmin(p auth.Principal) error {
	if !p.IsAdmin() {
		return service.Forbidden("需要管理员权限")
	}
	return nil
}
