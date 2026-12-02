package httpapi

import (
	"net/http"
)

// handleCompetitionHome serves the member's landing view for one competition.
func (s *Server) handleCompetitionHome(w http.ResponseWriter, r *http.Request) error {
	p, _ := Principal(r.Context())
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	home, err := s.svc.CompetitionHome(r.Context(), p, id)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, home)
	return nil
}
