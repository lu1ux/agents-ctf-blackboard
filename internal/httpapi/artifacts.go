package httpapi

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"agents-ctf-blackboard/internal/service"
)

// handleUploadArtifact accepts either multipart/form-data (browser: fields
// file, note, parent_label, request_id) or application/json ({filename,
// content_type, note, parent_label, request_id, data_b64}) for agents.
func (s *Server) handleUploadArtifact(w http.ResponseWriter, r *http.Request) error {
	p, _ := Principal(r.Context())
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	maxBytes := int64(s.cfg.MaxArtifactMB)<<20 + (1 << 20)
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)

	ct := r.Header.Get("Content-Type")
	mt, _, _ := mime.ParseMediaType(ct)
	var (
		in service.ArtifactInput
		rd io.Reader
	)
	switch mt {
	case "multipart/form-data":
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			return service.BadRequest("multipart 解析失败")
		}
		defer r.MultipartForm.RemoveAll()
		f, hdr, err := r.FormFile("file")
		if err != nil {
			return service.BadRequest("缺少 file 字段")
		}
		defer f.Close()
		in = service.ArtifactInput{
			RequestID:   r.FormValue("request_id"),
			Filename:    hdr.Filename,
			ContentType: hdr.Header.Get("Content-Type"),
			Note:        r.FormValue("note"),
			ParentLabel: r.FormValue("parent_label"),
		}
		rd = f
	case "application/json":
		var req struct {
			service.ArtifactInput
			DataB64 string `json:"data_b64"`
		}
		if err := readJSON(w, r, &req, maxBytes); err != nil {
			return err
		}
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(req.DataB64))
		if err != nil {
			return service.BadRequest("data_b64 不是合法的 base64")
		}
		in = req.ArtifactInput
		rd = bytes.NewReader(raw)
	default:
		return service.BadRequest("Content-Type 必须是 multipart/form-data 或 application/json")
	}

	res, err := s.svc.PutArtifact(r.Context(), p, id, in, rd)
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

func (s *Server) handleListArtifacts(w http.ResponseWriter, r *http.Request) error {
	p, _ := Principal(r.Context())
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	arts, err := s.svc.ListArtifacts(r.Context(), p, id)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"artifacts": arts})
	return nil
}

func artifactVersion(r *http.Request) int64 {
	v, _ := strconv.ParseInt(r.URL.Query().Get("version"), 10, 64)
	if v < 0 {
		return 0
	}
	return v
}

func (s *Server) handleArtifactMeta(w http.ResponseWriter, r *http.Request) error {
	p, _ := Principal(r.Context())
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	art, f, err := s.svc.GetArtifact(r.Context(), p, id, r.PathValue("label"), artifactVersion(r))
	if err != nil {
		return err
	}
	f.Close()
	writeJSON(w, http.StatusOK, map[string]any{"artifact": art})
	return nil
}

func (s *Server) handleArtifactContent(w http.ResponseWriter, r *http.Request) error {
	p, _ := Principal(r.Context())
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	art, f, err := s.svc.GetArtifact(r.Context(), p, id, r.PathValue("label"), artifactVersion(r))
	if err != nil {
		return err
	}
	defer f.Close()
	h := w.Header()
	h.Set("Content-Type", art.ContentType)
	h.Set("Content-Length", strconv.FormatInt(art.Size, 10))
	h.Set("Content-Disposition", `attachment; filename="`+sanitizeDisposition(art.Filename)+`"`)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "private, max-age=60")
	if _, err := io.Copy(w, f); err != nil && !errors.Is(err, http.ErrAbortHandler) {
		return err
	}
	return nil
}

func sanitizeDisposition(name string) string {
	return strings.Map(func(r rune) rune {
		if r == '"' || r == '\\' || r == '\n' || r == '\r' {
			return '_'
		}
		return r
	}, name)
}
