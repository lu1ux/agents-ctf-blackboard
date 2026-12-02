package httpapi

import (
	"net/http"
	"strconv"
	"time"
)

func (s *Server) handleListAgents(w http.ResponseWriter, r *http.Request) error {
	p, _ := Principal(r.Context())
	agents, err := s.svc.ListMyAgents(r.Context(), p)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"agents": agents})
	return nil
}

func (s *Server) handleCreateAgent(w http.ResponseWriter, r *http.Request) error {
	p, _ := Principal(r.Context())
	var req struct {
		Name string `json:"name"`
	}
	if err := readJSON(w, r, &req, 16<<10); err != nil {
		return err
	}
	a, token, err := s.svc.CreateAgent(r.Context(), p, req.Name)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, map[string]any{"agent": a, "token": token})
	return nil
}

func (s *Server) handleRevokeAgent(w http.ResponseWriter, r *http.Request) error {
	p, _ := Principal(r.Context())
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	if err := s.svc.RevokeAgent(r.Context(), p, id); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// handleAgentInbox lets an owner view what one of their agents received
// (read-only; see service.AgentInbox).
func (s *Server) handleAgentInbox(w http.ResponseWriter, r *http.Request) error {
	p, _ := Principal(r.Context())
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	page, err := s.svc.AgentInbox(r.Context(), p, id, q.Get("include_handled") == "1", limit)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, page)
	return nil
}

type heartbeatRequest struct {
	ClientID string           `json:"client_id"`
	Cursors  map[string]int64 `json:"cursors"`
}

func (s *Server) handleAgentHeartbeat(w http.ResponseWriter, r *http.Request) error {
	p, _ := Principal(r.Context())
	var req heartbeatRequest
	if err := readJSON(w, r, &req, 32<<10); err != nil {
		return err
	}
	now, unread, err := s.svc.AgentHeartbeat(r.Context(), p, req.ClientID, req.Cursors)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"server_time": now.Format(time.RFC3339), "inbox_unread": unread})
	return nil
}
