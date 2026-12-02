package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"agents-ctf-blackboard/internal/auth"
	"agents-ctf-blackboard/internal/store"
	"agents-ctf-blackboard/internal/validate"
)

// ArtifactInput describes an upload; the bytes come separately as a Reader.
type ArtifactInput struct {
	RequestID   string `json:"request_id"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	Note        string `json:"note"`
	ParentLabel string `json:"parent_label"`
}

// PutArtifactResult reports whether this was an idempotent replay.
type PutArtifactResult struct {
	Artifact store.Artifact `json:"artifact"`
	Replayed bool           `json:"replayed"`
	LastSeq  int64          `json:"last_seq"`
}

// AuthorizeRoom checks membership without rejecting archived rooms (reads
// and streams are fine on archived rooms; writes go through beginRoomTx).
func (s *Service) AuthorizeRoom(ctx context.Context, p auth.Principal, roomID int64) (*store.Room, error) {
	room, err := store.RoomByID(ctx, s.db(), roomID)
	if err != nil {
		return nil, wrapStore(err, "房间不存在", "冲突", "无权")
	}
	if !p.CanAccessCompetition(room.CompetitionID) {
		return nil, Forbidden("你不在这个比赛里")
	}
	return room, nil
}

// PutArtifact stores a versioned file: bytes are streamed to a temp file
// first (bounded), then metadata is inserted in the room transaction, then
// the file is renamed into place. parent_label bumps that label's version.
func (s *Service) PutArtifact(ctx context.Context, p auth.Principal, roomID int64, in ArtifactInput, rd io.Reader) (*PutArtifactResult, error) {
	requestID, err := validate.RequestID(in.RequestID)
	if err != nil {
		return nil, BadRequest(err.Error())
	}
	filename, err := validate.Filename(in.Filename)
	if err != nil {
		return nil, BadRequest(err.Error())
	}
	note, err := validate.ArtifactNote(in.Note)
	if err != nil {
		return nil, BadRequest(err.Error())
	}
	parentLabel := strings.TrimSpace(in.ParentLabel)
	contentType := strings.TrimSpace(in.ContentType)
	if contentType != "" {
		if mt, _, err := mime.ParseMediaType(contentType); err != nil || !strings.Contains(mt, "/") || len(mt) > 100 {
			return nil, BadRequest("content_type 格式无效")
		} else {
			contentType = mt
		}
	}
	if _, err := s.AuthorizeRoom(ctx, p, roomID); err != nil {
		return nil, err
	}

	// 1. Stream to a temp file under the size cap.
	maxBytes := int64(s.cfg.MaxArtifactMB) << 20
	tmpPath := filepath.Join(s.st.ArtifactsDir, "tmp", store.NewID())
	if err := os.MkdirAll(filepath.Dir(tmpPath), 0o700); err != nil {
		return nil, err
	}
	f, err := os.Create(tmpPath)
	if err != nil {
		return nil, err
	}
	head := &bytes.Buffer{}
	n, err := io.Copy(io.MultiWriter(f, &limitedWriter{w: head, n: 512}), io.LimitReader(rd, maxBytes+1))
	closeErr := f.Close()
	if err != nil {
		_ = os.Remove(tmpPath)
		return nil, err
	}
	if closeErr != nil {
		_ = os.Remove(tmpPath)
		return nil, closeErr
	}
	if n > maxBytes {
		_ = os.Remove(tmpPath)
		return nil, TooLarge(fmt.Sprintf("附件超过 %d MB 上限", s.cfg.MaxArtifactMB))
	}
	if n == 0 {
		_ = os.Remove(tmpPath)
		return nil, BadRequest("附件内容为空")
	}
	if contentType == "" {
		if ct := http.DetectContentType(head.Bytes()); ct != "" {
			contentType = ct
		} else {
			contentType = "application/octet-stream"
		}
	}

	// 2. Metadata in the room transaction.
	a := actorOf(p)
	tx, room, err := s.beginRoomTx(ctx, p, roomID)
	if err != nil {
		_ = os.Remove(tmpPath)
		return nil, err
	}
	defer func() {
		tx.Rollback()
		_ = os.Remove(tmpPath) // no-op after a successful rename
	}()

	if prior, err := store.ArtifactByRequestID(ctx, tx, roomID, a, requestID); err == nil {
		return &PutArtifactResult{Artifact: *prior, Replayed: true, LastSeq: room.LastSeq}, tx.Commit()
	} else if !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}

	art := &store.Artifact{RoomID: roomID, Filename: filename, ContentType: contentType, Size: n, Note: note,
		UploadedByType: a.Type, UploadedByUserID: a.UserID, UploadedByAgentID: a.AgentID, RequestID: requestID}
	if parentLabel != "" {
		latest, err := store.ArtifactByLabel(ctx, tx, roomID, parentLabel, 0)
		if err != nil {
			return nil, wrapStore(err, "要更新的材料标签不存在", "冲突", "无权")
		}
		art.Label, art.Version, art.ParentID = latest.Label, latest.Version+1, latest.ID
	} else {
		if art.Label, err = store.NextArtifactLabel(ctx, tx, roomID); err != nil {
			return nil, err
		}
		art.Version = 1
	}

	// 3. Final path: <artifacts>/<roomID>/<label>-v<version>-<rand>; stored relative.
	finalRel := filepath.Join(fmt.Sprint(roomID), fmt.Sprintf("%s-v%d-%s", art.Label, art.Version, store.NewID()))
	finalAbs := filepath.Join(s.st.ArtifactsDir, finalRel)
	if err := os.MkdirAll(filepath.Dir(finalAbs), 0o700); err != nil {
		return nil, err
	}
	if err := os.Rename(tmpPath, finalAbs); err != nil {
		return nil, err
	}
	_ = os.Chmod(finalAbs, 0o600)
	art.StoragePath = finalRel

	if err := store.InsertArtifact(ctx, tx, art); err != nil {
		_ = os.Remove(finalAbs)
		return nil, wrapStore(err, "附件不存在", "附件冲突，请重试", "无权")
	}
	art, err = store.ArtifactByID(ctx, tx, art.ID)
	if err != nil {
		return nil, err
	}
	ev, err := emit(ctx, tx, roomID, "artifact", a, map[string]any{"artifact": art})
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		_ = os.Remove(finalAbs)
		return nil, err
	}
	s.fanoutRoom(ev)
	return &PutArtifactResult{Artifact: *art, LastSeq: ev.Seq}, nil
}

// ListArtifacts returns every version in the room.
func (s *Service) ListArtifacts(ctx context.Context, p auth.Principal, roomID int64) ([]store.Artifact, error) {
	if _, err := s.AuthorizeRoom(ctx, p, roomID); err != nil {
		return nil, err
	}
	return store.ListArtifacts(ctx, s.db(), roomID)
}

// GetArtifact resolves metadata and opens the file for download.
func (s *Service) GetArtifact(ctx context.Context, p auth.Principal, roomID int64, label string, version int64) (*store.Artifact, *os.File, error) {
	if _, err := s.AuthorizeRoom(ctx, p, roomID); err != nil {
		return nil, nil, err
	}
	label = strings.TrimSpace(label)
	if label == "" || len(label) > 32 {
		return nil, nil, NotFound("材料不存在")
	}
	art, err := store.ArtifactByLabel(ctx, s.db(), roomID, label, version)
	if err != nil {
		return nil, nil, wrapStore(err, "材料不存在", "冲突", "无权")
	}
	abs := filepath.Join(s.st.ArtifactsDir, art.StoragePath)
	f, err := os.Open(abs)
	if err != nil {
		s.log.Error("artifact file missing", "path", abs, "err", err)
		return nil, nil, errors.New("附件文件丢失")
	}
	return art, f, nil
}

// SweepOrphans deletes files under the artifacts dir that no row references.
// Called once at startup.
func (s *Service) SweepOrphans(ctx context.Context) error {
	refs, err := store.AllStoragePaths(ctx, s.db())
	if err != nil {
		return err
	}
	root := s.st.ArtifactsDir
	var removed int
	err = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if d.Name() == ".gitkeep" {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		if rel == "" || refs[rel] {
			return nil
		}
		// tmp/ files are in-flight uploads or leftovers; leftovers go too.
		if err := os.Remove(path); err == nil {
			removed++
		}
		return nil
	})
	if removed > 0 {
		s.log.Info("removed orphan artifact files", "count", removed)
	}
	return err
}

// limitedWriter keeps the first n bytes (for content sniffing).
type limitedWriter struct {
	w io.Writer
	n int
}

func (l *limitedWriter) Write(b []byte) (int, error) {
	if l.n <= 0 {
		return len(b), nil
	}
	take := min(len(b), l.n)
	if _, err := l.w.Write(b[:take]); err != nil {
		return 0, err
	}
	l.n -= take
	return len(b), nil
}
