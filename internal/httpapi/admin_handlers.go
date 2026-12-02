package httpapi

import (
	"net/http"

	"agents-ctf-blackboard/internal/service"
)

// ---------------------------------------------------------- competitions

func (s *Server) handleAdminListCompetitions(w http.ResponseWriter, r *http.Request) error {
	p, _ := Principal(r.Context())
	list, err := s.svc.ListCompetitions(r.Context(), p)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"competitions": list})
	return nil
}

func (s *Server) handleAdminCreateCompetition(w http.ResponseWriter, r *http.Request) error {
	p, _ := Principal(r.Context())
	var in service.CompInput
	if err := readJSON(w, r, &in, 64<<10); err != nil {
		return err
	}
	c, err := s.svc.CreateCompetition(r.Context(), p, in)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, map[string]any{"competition": c})
	return nil
}

func (s *Server) handleAdminUpdateCompetition(w http.ResponseWriter, r *http.Request) error {
	p, _ := Principal(r.Context())
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var patch service.CompPatch
	if err := readJSON(w, r, &patch, 64<<10); err != nil {
		return err
	}
	c, err := s.svc.UpdateCompetition(r.Context(), p, id, patch)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"competition": c})
	return nil
}

// ---------------------------------------------------------- accounts

func (s *Server) handleAdminListAccounts(w http.ResponseWriter, r *http.Request) error {
	p, _ := Principal(r.Context())
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	accounts, err := s.svc.ListAccounts(r.Context(), p, id)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"accounts": accounts})
	return nil
}

func (s *Server) handleAdminGenerateAccounts(w http.ResponseWriter, r *http.Request) error {
	p, _ := Principal(r.Context())
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req struct {
		Count int `json:"count"`
	}
	if err := readJSON(w, r, &req, 16<<10); err != nil {
		return err
	}
	creds, err := s.svc.GenerateAccounts(r.Context(), p, id, req.Count)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, map[string]any{"accounts": creds})
	return nil
}

func (s *Server) handleAdminResetPassword(w http.ResponseWriter, r *http.Request) error {
	p, _ := Principal(r.Context())
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	cred, err := s.svc.ResetPassword(r.Context(), p, id)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"account": cred})
	return nil
}

func (s *Server) handleAdminSetDisabled(w http.ResponseWriter, r *http.Request) error {
	p, _ := Principal(r.Context())
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req struct {
		Disabled bool `json:"disabled"`
	}
	if err := readJSON(w, r, &req, 16<<10); err != nil {
		return err
	}
	u, err := s.svc.SetDisabled(r.Context(), p, id, req.Disabled)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"account": u})
	return nil
}

func (s *Server) handleAdminRevealPassword(w http.ResponseWriter, r *http.Request) error {
	p, _ := Principal(r.Context())
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	cred, err := s.svc.RevealPassword(r.Context(), p, id)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"account": cred, "has_password": cred.Password != ""})
	return nil
}

func (s *Server) handleAdminSetPassword(w http.ResponseWriter, r *http.Request) error {
	p, _ := Principal(r.Context())
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req struct {
		Password string `json:"password"`
	}
	if err := readJSON(w, r, &req, 16<<10); err != nil {
		return err
	}
	cred, err := s.svc.SetPassword(r.Context(), p, id, req.Password)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"account": cred, "has_password": true})
	return nil
}

// ---------------------------------------------------------- rooms (admin)

func (s *Server) handleAdminCreateRoom(w http.ResponseWriter, r *http.Request) error {
	p, _ := Principal(r.Context())
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var in service.RoomInput
	if err := readJSON(w, r, &in, 64<<10); err != nil {
		return err
	}
	room, err := s.svc.CreateRoom(r.Context(), p, id, in)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, map[string]any{"room": room})
	return nil
}

func (s *Server) handleAdminUpdateRoom(w http.ResponseWriter, r *http.Request) error {
	p, _ := Principal(r.Context())
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var patch service.RoomPatch
	if err := readJSON(w, r, &patch, 64<<10); err != nil {
		return err
	}
	room, err := s.svc.UpdateRoom(r.Context(), p, id, patch)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"room": room})
	return nil
}

// ---------------------------------------------------------- announcements

func (s *Server) handleAdminPostAnnouncement(w http.ResponseWriter, r *http.Request) error {
	p, _ := Principal(r.Context())
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req struct {
		Body string `json:"body"`
	}
	if err := readJSON(w, r, &req, 64<<10); err != nil {
		return err
	}
	a, err := s.svc.PostAnnouncement(r.Context(), p, id, req.Body)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, map[string]any{"announcement": a})
	return nil
}
