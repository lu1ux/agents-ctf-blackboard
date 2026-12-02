package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// Event is one row of a room's append-only log. Seq is monotonic per room
// and is assigned inside the same transaction as the business write.
type Event struct {
	RoomID       int64           `json:"room_id"`
	Seq          int64           `json:"seq"`
	Type         string          `json:"type"`
	ActorType    string          `json:"actor_type"`
	ActorUserID  int64           `json:"actor_user_id"`
	ActorAgentID int64           `json:"actor_agent_id"`
	Payload      json.RawMessage `json:"payload"`
	CreatedAt    string          `json:"created_at"`
}

// Actor stamps the author columns from the principal.
type Actor struct {
	Type    string
	UserID  int64
	AgentID int64
}

// AppendEvent bumps the room sequence and inserts the event. Must run inside
// the caller's transaction so business write + event commit atomically.
func AppendEvent(ctx context.Context, q Querier, roomID int64, typ string, actor Actor, payload any) (*Event, error) {
	seq, err := BumpRoomSeq(ctx, q, roomID)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	now := Now()
	ev := &Event{RoomID: roomID, Seq: seq, Type: typ, ActorType: actor.Type, ActorUserID: actor.UserID, ActorAgentID: actor.AgentID, Payload: raw, CreatedAt: now}
	_, err = q.ExecContext(ctx, `INSERT INTO events(room_id,seq,type,actor_type,actor_user_id,actor_agent_id,payload,created_at) VALUES(?,?,?,?,?,?,?,?)`,
		roomID, seq, typ, actor.Type, actor.UserID, actor.AgentID, string(raw), now)
	if err != nil {
		return nil, err
	}
	return ev, nil
}

// ListEvents returns events after seq (ascending), at most limit, plus the
// room's current last_seq so clients know when they are caught up.
func ListEvents(ctx context.Context, q Querier, roomID, after int64, limit int) ([]Event, int64, error) {
	if limit <= 0 || limit > 1000 {
		limit = 500
	}
	rows, err := q.QueryContext(ctx, `SELECT room_id,seq,type,actor_type,actor_user_id,actor_agent_id,payload,created_at
		FROM events WHERE room_id=? AND seq>? ORDER BY seq LIMIT ?`, roomID, after, limit)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := make([]Event, 0, limit)
	for rows.Next() {
		var e Event
		var payload string
		var uid, aid sql.NullInt64
		if err := rows.Scan(&e.RoomID, &e.Seq, &e.Type, &e.ActorType, &uid, &aid, &payload, &e.CreatedAt); err != nil {
			return nil, 0, err
		}
		e.ActorUserID, e.ActorAgentID = idFromNull(uid), idFromNull(aid)
		e.Payload = json.RawMessage(payload)
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	var last int64
	err = q.QueryRowContext(ctx, "SELECT last_seq FROM rooms WHERE id=?", roomID).Scan(&last)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, ErrNotFound
	}
	return out, last, err
}

// RoomLastSeq reads a room's current sequence.
func RoomLastSeq(ctx context.Context, q Querier, roomID int64) (int64, error) {
	var last int64
	err := q.QueryRowContext(ctx, "SELECT last_seq FROM rooms WHERE id=?", roomID).Scan(&last)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	return last, err
}

// TrimEvents removes events older than keep in every room — optional
// housekeeping; v1 keeps everything (rooms are short-lived).
func TrimEvents(ctx context.Context, q Querier, roomID, keep int64) error {
	_, err := q.ExecContext(ctx, "DELETE FROM events WHERE room_id=? AND seq<=?", roomID, keep)
	return err
}

// EventAge is a helper for tests/logs.
func EventAge(createdAt string) time.Duration {
	t := ParseTime(createdAt)
	if t.IsZero() {
		return 0
	}
	return time.Since(t)
}

// CardVersion is one recorded state of a work card, read back from the
// room's event log (every card.upsert carries the full card).
type CardVersion struct {
	Seq       int64           `json:"seq"`
	At        string          `json:"at"`
	ActorType string          `json:"actor_type"`
	Card      json.RawMessage `json:"card"`
}

// CardHistory returns every recorded version of one card, oldest first.
func CardHistory(ctx context.Context, q Querier, roomID, cardID int64) ([]CardVersion, error) {
	rows, err := q.QueryContext(ctx, `SELECT seq, created_at, actor_type, json_extract(payload, '$.card') FROM events
		WHERE room_id=? AND type='card.upsert' AND json_extract(payload, '$.card.id')=?
		ORDER BY seq`, roomID, cardID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]CardVersion, 0, 8)
	for rows.Next() {
		var v CardVersion
		var payload string
		if err := rows.Scan(&v.Seq, &v.At, &v.ActorType, &payload); err != nil {
			return nil, err
		}
		v.Card = json.RawMessage(payload)
		out = append(out, v)
	}
	return out, rows.Err()
}
