package httpapi

import (
	"net/http"
	"strconv"
)

func (s *Server) handleInbox(w http.ResponseWriter, r *http.Request) error {
	p, _ := Principal(r.Context())
	q := r.URL.Query()
	includeHandled := q.Get("include_handled") == "1" || q.Get("include_handled") == "true"
	limit, _ := strconv.Atoi(q.Get("limit"))
	page, err := s.svc.GetInbox(r.Context(), p, includeHandled, limit)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, page)
	return nil
}

func (s *Server) handleInboxRead(w http.ResponseWriter, r *http.Request) error {
	p, _ := Principal(r.Context())
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	it, err := s.svc.MarkRead(r.Context(), p, id)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"item": it})
	return nil
}

func (s *Server) handleInboxHandled(w http.ResponseWriter, r *http.Request) error {
	p, _ := Principal(r.Context())
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	it, err := s.svc.MarkHandled(r.Context(), p, id)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"item": it})
	return nil
}

func (s *Server) handleInboxReadAll(w http.ResponseWriter, r *http.Request) error {
	p, _ := Principal(r.Context())
	if err := s.svc.MarkAllRead(r.Context(), p); err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"unread": 0})
	return nil
}
