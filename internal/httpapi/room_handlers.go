package httpapi

import (
	"net/http"
	"strconv"

	"agents-ctf-blackboard/internal/service"
)

func (s *Server) handleRoomSnapshot(w http.ResponseWriter, r *http.Request) error {
	p, _ := Principal(r.Context())
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	// 0 → service default (recent entries + outline of older threads).
	limit, _ := strconv.ParseInt(r.URL.Query().Get("entries_limit"), 10, 64)
	snap, err := s.svc.RoomSnapshot(r.Context(), p, id, limit)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, snap)
	return nil
}

func (s *Server) handleRoomEvents(w http.ResponseWriter, r *http.Request) error {
	p, _ := Principal(r.Context())
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	events, last, err := s.svc.ListEvents(r.Context(), p, id, after, limit)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events, "last_seq": last})
	return nil
}

func (s *Server) handleUpsertWorkCard(w http.ResponseWriter, r *http.Request) error {
	p, _ := Principal(r.Context())
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var in service.CardInput
	if err := readJSON(w, r, &in, 64<<10); err != nil {
		return err
	}
	res, err := s.svc.UpsertWorkCard(r.Context(), p, id, in)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, res)
	return nil
}

func (s *Server) handleHeartbeatCard(w http.ResponseWriter, r *http.Request) error {
	p, _ := Principal(r.Context())
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req struct {
		ProgressNote *string `json:"progress_note"`
	}
	if r.ContentLength > 0 {
		if err := readJSON(w, r, &req, 32<<10); err != nil {
			return err
		}
	}
	card, err := s.svc.HeartbeatCard(r.Context(), p, id, req.ProgressNote)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"card": card})
	return nil
}

func (s *Server) handlePublishEntry(w http.ResponseWriter, r *http.Request) error {
	p, _ := Principal(r.Context())
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var in service.EntryInput
	if err := readJSON(w, r, &in, 256<<10); err != nil {
		return err
	}
	res, err := s.svc.PublishEntry(r.Context(), p, id, in)
	if err != nil {
		return err
	}
	status := http.StatusCreated
	if res.Replayed {
		status = http.StatusOK
	}
	writeJSON(w, status, res)
	return nil
}

func (s *Server) handleClaimHelp(w http.ResponseWriter, r *http.Request) error {
	p, _ := Principal(r.Context())
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	eid, err := pathID(r, "eid")
	if err != nil {
		return err
	}
	var req struct {
		RequestID string `json:"request_id"`
	}
	if err := readJSON(w, r, &req, 16<<10); err != nil {
		return err
	}
	e, lastSeq, err := s.svc.ClaimHelp(r.Context(), p, id, eid, req.RequestID)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"entry": e, "last_seq": lastSeq})
	return nil
}

func (s *Server) handleEntryThread(w http.ResponseWriter, r *http.Request) error {
	p, _ := Principal(r.Context())
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	eid, err := pathID(r, "eid")
	if err != nil {
		return err
	}
	res, err := s.svc.GetEntryThread(r.Context(), p, id, eid)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, res)
	return nil
}

func (s *Server) handleCardHistory(w http.ResponseWriter, r *http.Request) error {
	p, _ := Principal(r.Context())
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	cid, err := pathID(r, "cid")
	if err != nil {
		return err
	}
	versions, err := s.svc.CardHistory(r.Context(), p, id, cid)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"versions": versions})
	return nil
}
