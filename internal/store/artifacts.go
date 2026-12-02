package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// Artifact is a versioned file in a room. Label (F-01) is stable across
// versions; each upload of the same label gets version+1 and points at the
// previous one so discussions can cite "F-09 v2".
type Artifact struct {
	ID                int64  `json:"id"`
	RoomID            int64  `json:"room_id"`
	Label             string `json:"label"`
	Filename          string `json:"filename"`
	ContentType       string `json:"content_type"`
	Size              int64  `json:"size"`
	StoragePath       string `json:"-"`
	Version           int64  `json:"version"`
	ParentID          int64  `json:"parent_id"`
	Note              string `json:"note"`
	UploadedByType    string `json:"uploaded_by_type"`
	UploadedByUserID  int64  `json:"uploaded_by_user_id"`
	UploadedByAgentID int64  `json:"uploaded_by_agent_id"`
	RequestID         string `json:"-"`
	CreatedAt         string `json:"created_at"`
	// Joined for display.
	UploaderLabel string `json:"uploader_label"`
}

const artifactCols = `a.id, a.room_id, a.label, a.filename, a.content_type, a.size, a.storage_path, a.version, a.parent_id, a.note,
	a.uploaded_by_type, a.uploaded_by_user_id, a.uploaded_by_agent_id, a.request_id, a.created_at,
	COALESCE(uu.display_name || CASE WHEN a.uploaded_by_agent_id IS NOT NULL THEN '/' || ua.name ELSE '' END, '') AS uploader_label`

const artifactJoins = ` FROM artifacts a
	LEFT JOIN users uu ON uu.id = a.uploaded_by_user_id
	LEFT JOIN agents ua ON ua.id = a.uploaded_by_agent_id`

func scanArtifact(row interface{ Scan(...any) error }) (*Artifact, error) {
	var a Artifact
	var parentID, aid sql.NullInt64
	var upLabel sql.NullString
	if err := row.Scan(&a.ID, &a.RoomID, &a.Label, &a.Filename, &a.ContentType, &a.Size, &a.StoragePath, &a.Version, &parentID, &a.Note,
		&a.UploadedByType, &a.UploadedByUserID, &aid, &a.RequestID, &a.CreatedAt, &upLabel); err != nil {
		return nil, err
	}
	a.ParentID, a.UploadedByAgentID = idFromNull(parentID), idFromNull(aid)
	a.UploaderLabel = strFromNull(upLabel)
	return &a, nil
}

// InsertArtifact records metadata; the caller has already written the bytes
// to storagePath (or will rename into place right after commit).
func InsertArtifact(ctx context.Context, q Querier, a *Artifact) error {
	var aid any
	if a.UploadedByAgentID != 0 {
		aid = a.UploadedByAgentID
	}
	var parentID any
	if a.ParentID != 0 {
		parentID = a.ParentID
	}
	a.CreatedAt = Now()
	res, err := q.ExecContext(ctx, `INSERT INTO artifacts(room_id,label,filename,content_type,size,storage_path,version,parent_id,note,uploaded_by_type,uploaded_by_user_id,uploaded_by_agent_id,request_id,created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		a.RoomID, a.Label, a.Filename, a.ContentType, a.Size, a.StoragePath, a.Version, parentID, a.Note,
		a.UploadedByType, a.UploadedByUserID, aid, a.RequestID, a.CreatedAt)
	if err != nil {
		if isUniqueViolation(err) {
			return ErrConflict
		}
		return err
	}
	a.ID, _ = res.LastInsertId()
	return nil
}

// ArtifactByLabel returns a specific version (0 = latest) of a label.
func ArtifactByLabel(ctx context.Context, q Querier, roomID int64, label string, version int64) (*Artifact, error) {
	var row interface{ Scan(...any) error }
	if version > 0 {
		row = q.QueryRowContext(ctx, "SELECT "+artifactCols+artifactJoins+" WHERE a.room_id=? AND a.label=? AND a.version=?", roomID, label, version)
	} else {
		row = q.QueryRowContext(ctx, "SELECT "+artifactCols+artifactJoins+" WHERE a.room_id=? AND a.label=? ORDER BY a.version DESC LIMIT 1", roomID, label)
	}
	a, err := scanArtifact(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return a, err
}

// ListArtifacts returns every version in a room, grouped by label then version desc.
func ListArtifacts(ctx context.Context, q Querier, roomID int64) ([]Artifact, error) {
	rows, err := q.QueryContext(ctx, "SELECT "+artifactCols+artifactJoins+
		" WHERE a.room_id=? ORDER BY a.label, a.version DESC", roomID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Artifact, 0, 8)
	for rows.Next() {
		a, err := scanArtifact(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *a)
	}
	return out, rows.Err()
}

// NextArtifactLabel allocates the next "F-NN" label in a room.
func NextArtifactLabel(ctx context.Context, q Querier, roomID int64) (string, error) {
	var maxNum sql.NullInt64
	if err := q.QueryRowContext(ctx, `SELECT MAX(CAST(substr(label,3) AS INTEGER)) FROM artifacts
		WHERE room_id=? AND label LIKE 'F-%'`, roomID).Scan(&maxNum); err != nil {
		return "", err
	}
	return fmt.Sprintf("F-%02d", maxNum.Int64+1), nil
}

// LatestArtifactVersion returns the newest version number of a label (0 if none).
func LatestArtifactVersion(ctx context.Context, q Querier, roomID int64, label string) (int64, error) {
	var v sql.NullInt64
	err := q.QueryRowContext(ctx, "SELECT MAX(version) FROM artifacts WHERE room_id=? AND label=?", roomID, label).Scan(&v)
	return v.Int64, err
}

// ArtifactByRequestID finds a prior upload with the same idempotency key.
func ArtifactByRequestID(ctx context.Context, q Querier, roomID int64, a Actor, requestID string) (*Artifact, error) {
	art, err := scanArtifact(q.QueryRowContext(ctx, "SELECT "+artifactCols+artifactJoins+
		" WHERE a.room_id=? AND a.uploaded_by_user_id=? AND a.uploaded_by_agent_id IS ? AND a.request_id=?",
		roomID, a.UserID, nullID(a.AgentID), requestID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return art, err
}

// ArtifactByID fetches one artifact row (used for downloads).
func ArtifactByID(ctx context.Context, q Querier, id int64) (*Artifact, error) {
	a, err := scanArtifact(q.QueryRowContext(ctx, "SELECT "+artifactCols+artifactJoins+" WHERE a.id=?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return a, err
}

// AllStoragePaths lists every referenced storage path (orphan sweep).
func AllStoragePaths(ctx context.Context, q Querier) (map[string]bool, error) {
	rows, err := q.QueryContext(ctx, "SELECT storage_path FROM artifacts")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out[p] = true
	}
	return out, rows.Err()
}
