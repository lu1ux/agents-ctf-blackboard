package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// WorkCard is "who is doing what" for one owner in one room. One card per
// (room, owner); updates carry a version for optimistic concurrency.
type WorkCard struct {
	ID                int64    `json:"id"`
	RoomID            int64    `json:"room_id"`
	OwnerType         string   `json:"owner_type"`
	OwnerUserID       int64    `json:"owner_user_id"`
	OwnerAgentID      int64    `json:"owner_agent_id"`
	Status            string   `json:"status"`
	Materials         []string `json:"materials"`
	Question          string   `json:"question"`
	ExpectedOutput    string   `json:"expected_output"`
	ProgressNote      string   `json:"progress_note"`
	Version           int64    `json:"version"`
	LastSubstantiveAt string   `json:"last_substantive_at"`
	LastHeartbeatAt   string   `json:"last_heartbeat_at"`
	CreatedAt         string   `json:"created_at"`
	UpdatedAt         string   `json:"updated_at"`
	// Joined for display.
	OwnerLabel string `json:"owner_label"`
}

const cardCols = `w.id, w.room_id, w.owner_type, w.owner_user_id, w.owner_agent_id, w.status, w.materials, w.question, w.expected_output,
	w.progress_note, w.version, w.last_substantive_at, w.last_heartbeat_at, w.created_at, w.updated_at,
	COALESCE(ou.display_name || CASE WHEN w.owner_agent_id IS NOT NULL THEN '/' || oa.name ELSE '' END, '') AS owner_label`

const cardJoins = ` FROM work_cards w
	LEFT JOIN users ou ON ou.id = w.owner_user_id
	LEFT JOIN agents oa ON oa.id = w.owner_agent_id`

func scanCard(row interface{ Scan(...any) error }) (*WorkCard, error) {
	var c WorkCard
	var aid sql.NullInt64
	var materials, ownerLabel sql.NullString
	if err := row.Scan(&c.ID, &c.RoomID, &c.OwnerType, &c.OwnerUserID, &aid, &c.Status, &materials, &c.Question, &c.ExpectedOutput,
		&c.ProgressNote, &c.Version, &c.LastSubstantiveAt, &c.LastHeartbeatAt, &c.CreatedAt, &c.UpdatedAt, &ownerLabel); err != nil {
		return nil, err
	}
	c.OwnerAgentID = idFromNull(aid)
	c.Materials = decodeRefs(strFromNull(materials))
	c.OwnerLabel = strFromNull(ownerLabel)
	return &c, nil
}

// CardByOwner fetches the caller's card in a room.
func CardByOwner(ctx context.Context, q Querier, roomID int64, a Actor) (*WorkCard, error) {
	c, err := scanCard(q.QueryRowContext(ctx, "SELECT "+cardCols+cardJoins+
		" WHERE w.room_id=? AND w.owner_type=? AND w.owner_user_id=? AND w.owner_agent_id IS ?", roomID, a.Type, a.UserID, nullID(a.AgentID)))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return c, err
}

// ListCards returns every card in a room, active first.
func ListCards(ctx context.Context, q Querier, roomID int64) ([]WorkCard, error) {
	rows, err := q.QueryContext(ctx, "SELECT "+cardCols+cardJoins+
		" WHERE w.room_id=? ORDER BY (w.status IN ('active','blocked')) DESC, w.updated_at DESC", roomID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]WorkCard, 0, 8)
	for rows.Next() {
		c, err := scanCard(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *c)
	}
	return out, rows.Err()
}

// InsertCard creates a card (version 1).
func InsertCard(ctx context.Context, q Querier, c *WorkCard) error {
	var aid any
	if c.OwnerAgentID != 0 {
		aid = c.OwnerAgentID
	}
	now := Now()
	res, err := q.ExecContext(ctx, `INSERT INTO work_cards(room_id,owner_type,owner_user_id,owner_agent_id,status,materials,question,expected_output,progress_note,version,last_substantive_at,last_heartbeat_at,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		c.RoomID, c.OwnerType, c.OwnerUserID, aid, c.Status, encodeRefs(c.Materials), c.Question, c.ExpectedOutput, c.ProgressNote, 1, now, now, now, now)
	if err != nil {
		if isUniqueViolation(err) {
			return ErrConflict
		}
		return err
	}
	c.ID, _ = res.LastInsertId()
	c.Version = 1
	c.CreatedAt, c.UpdatedAt, c.LastSubstantiveAt, c.LastHeartbeatAt = now, now, now, now
	return nil
}

// UpdateCard writes a card if its version still matches; zero rows means
// someone else updated it first → ErrVersionConflict.
func UpdateCard(ctx context.Context, q Querier, c *WorkCard, expectedVersion int64) error {
	now := Now()
	c.UpdatedAt = now
	c.LastHeartbeatAt = now
	if c.LastSubstantiveAt == "" {
		c.LastSubstantiveAt = now
	}
	c.Version = expectedVersion + 1
	res, err := q.ExecContext(ctx, `UPDATE work_cards SET status=?, materials=?, question=?, expected_output=?, progress_note=?,
		version=?, last_substantive_at=?, last_heartbeat_at=?, updated_at=?
		WHERE id=? AND version=?`,
		c.Status, encodeRefs(c.Materials), c.Question, c.ExpectedOutput, c.ProgressNote,
		c.Version, c.LastSubstantiveAt, c.LastHeartbeatAt, now, c.ID, expectedVersion)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrVersionConflict
	}
	return nil
}

// HeartbeatCard touches last_heartbeat_at (and optionally progress_note) —
// no version bump, no event, no seq.
func HeartbeatCard(ctx context.Context, q Querier, cardID int64, note *string) error {
	now := Now()
	if note != nil {
		_, err := q.ExecContext(ctx, "UPDATE work_cards SET last_heartbeat_at=?, progress_note=?, updated_at=? WHERE id=?", now, *note, now, cardID)
		return err
	}
	_, err := q.ExecContext(ctx, "UPDATE work_cards SET last_heartbeat_at=? WHERE id=?", now, cardID)
	return err
}

// ActiveCardsForOverlap loads other active/blocked cards for hinting.
func ActiveCardsForOverlap(ctx context.Context, q Querier, roomID int64, excludeID int64) ([]WorkCard, error) {
	rows, err := q.QueryContext(ctx, "SELECT "+cardCols+cardJoins+
		" WHERE w.room_id=? AND w.status IN ('active','blocked') AND w.id<>?", roomID, excludeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]WorkCard, 0, 8)
	for rows.Next() {
		c, err := scanCard(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *c)
	}
	return out, rows.Err()
}

// CardJSON is a small helper for tests.
func CardJSON(c WorkCard) json.RawMessage {
	b, _ := json.Marshal(c)
	return b
}
