package httpapi

import (
	"net/http"

	"agents-ctf-blackboard/internal/config"
	"agents-ctf-blackboard/internal/service"
)

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) error {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "version": config.Version})
	return nil
}

type loginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) error {
	ip := s.clientIP(r)
	if !s.limiter.Allow(ip) {
		w.Header().Set("Retry-After", "300")
		return service.RateLimited("尝试过于频繁，请稍后再试")
	}
	defer s.limiter.Done(ip)

	var req loginRequest
	if err := readJSON(w, r, &req, 16<<10); err != nil {
		return err
	}
	res, err := s.svc.Login(r.Context(), req.Username, req.Password)
	if err != nil {
		if statusOf(err) == http.StatusUnauthorized {
			s.limiter.Fail(ip)
		}
		return err
	}
	setSessionCookie(w, s.cfg, res.Token)
	writeJSON(w, http.StatusOK, map[string]any{"user": res.User})
	return nil
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) error {
	if tok := cookieToken(r); tok != "" {
		_ = s.svc.Logout(r.Context(), tok)
	}
	clearSessionCookie(w, s.cfg)
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) error {
	p, _ := Principal(r.Context())
	me, err := s.svc.Me(r.Context(), p)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, me)
	return nil
}

func (s *Server) handlePatchMe(w http.ResponseWriter, r *http.Request) error {
	p, _ := Principal(r.Context())
	var req struct {
		DisplayName string `json:"display_name"`
	}
	if err := readJSON(w, r, &req, 16<<10); err != nil {
		return err
	}
	u, err := s.svc.UpdateDisplayName(r.Context(), p, req.DisplayName)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"user": u})
	return nil
}

func (s *Server) handlePassword(w http.ResponseWriter, r *http.Request) error {
	p, _ := Principal(r.Context())
	var req struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	if err := readJSON(w, r, &req, 16<<10); err != nil {
		return err
	}
	if err := s.svc.ChangePassword(r.Context(), p, req.CurrentPassword, req.NewPassword); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
