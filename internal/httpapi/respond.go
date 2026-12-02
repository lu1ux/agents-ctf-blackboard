// Package httpapi exposes the service over HTTP: JSON handlers, SSE
// streams, static frontend, and the auth/CSRF/security middleware.
package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"agents-ctf-blackboard/internal/auth"
	"agents-ctf-blackboard/internal/config"
	"agents-ctf-blackboard/internal/service"
)

// handlerFunc lets handlers return errors that wrap() renders.
type handlerFunc func(w http.ResponseWriter, r *http.Request) error

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if v == nil {
		return
	}
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, err error) {
	var ae *service.APIError
	if errors.As(err, &ae) {
		body := map[string]any{"error": ae.Msg, "code": ae.Code}
		if ae.Details != nil {
			body["details"] = ae.Details
		}
		writeJSON(w, ae.Status, body)
		return
	}
	writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "服务器内部错误", "code": "internal"})
}

func readJSON(w http.ResponseWriter, r *http.Request, dst any, maxBytes int64) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return service.TooLarge("请求体过大")
		}
		return service.BadRequest("请求 JSON 格式错误")
	}
	return nil
}

func pathID(r *http.Request, name string) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue(name), 10, 64)
	if err != nil || id <= 0 {
		return 0, service.NotFound("资源不存在")
	}
	return id, nil
}

func cookieToken(r *http.Request) string {
	c, err := r.Cookie(auth.CookieName)
	if err != nil {
		return ""
	}
	return c.Value
}

func setSessionCookie(w http.ResponseWriter, cfg config.Config, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     auth.CookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   cfg.CookieSecure,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   int(cfg.SessionTTL.Seconds()),
	})
}

func clearSessionCookie(w http.ResponseWriter, cfg config.Config) {
	http.SetCookie(w, &http.Cookie{
		Name: auth.CookieName, Value: "", Path: "/", HttpOnly: true,
		Secure: cfg.CookieSecure, SameSite: http.SameSiteStrictMode, MaxAge: -1,
	})
}

// sameOrigin reports whether the Origin header matches this host or the
// configured public URL.
func sameOrigin(r *http.Request, publicURL string) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	if strings.EqualFold(u.Host, r.Host) {
		return true
	}
	if publicURL != "" {
		if pu, err := url.Parse(publicURL); err == nil && strings.EqualFold(u.Host, pu.Host) {
			return true
		}
	}
	return false
}
