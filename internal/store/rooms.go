package store

import (
	"context"
	"database/sql"
	"errors"
)

// Room is one challenge's workspace inside a competition.
type Room struct {
	ID             int64  `json:"id"`
	CompetitionID  int64  `json:"competition_id"`
	Title          string `json:"title"`
	ChallengeLabel string `json:"challenge_label"`
	Description    string `json:"description"`
	CreatedBy      int64  `json:"created_by"`
	LastSeq        int64  `json:"last_seq"`
	ArchivedAt     string `json:"archived_at,omitempty"`
	CreatedAt      string `json:"created_at"`
}

// RoomSummary adds live counters for the competition home.
type RoomSummary struct {
	Room
	ActiveCards int `json:"active_cards"`
	OpenHelp    int `json:"open_help"`
}

const roomCols = "id, competition_id, title, challenge_label, description, created_by, last_seq, archived_at, created_at"

func scanRoom(row interface{ Scan(...any) error }) (*Room, error) {
	var r Room
	var archived sql.NullString
	if err := row.Scan(&r.ID, &r.CompetitionID, &r.Title, &r.ChallengeLabel, &r.Description, &r.CreatedBy, &r.LastSeq, &archived, &r.CreatedAt); err != nil {
		return nil, err
	}
	r.ArchivedAt = strFromNull(archived)
	return &r, nil
}

// CreateRoom inserts a room; ID is filled back.
func CreateRoom(ctx context.Context, q Querier, r *Room) error {
	res, err := q.ExecContext(ctx, `INSERT INTO rooms(competition_id,title,challenge_label,description,created_by,created_at) VALUES(?,?,?,?,?,?)`,
		r.CompetitionID, r.Title, r.ChallengeLabel, r.Description, r.CreatedBy, Now())
	if err != nil {
		return err
	}
	r.ID, _ = res.LastInsertId()
	r.CreatedAt = Now()
	return nil
}

// RoomByID fetches one room.
func RoomByID(ctx context.Context, q Querier, id int64) (*Room, error) {
	r, err := scanRoom(q.QueryRowContext(ctx, "SELECT "+roomCols+" FROM rooms WHERE id=?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return r, err
}

// ListRooms returns a competition's rooms with live counters.
func ListRooms(ctx context.Context, q Querier, competitionID int64) ([]RoomSummary, error) {
	rows, err := q.QueryContext(ctx, `SELECT r.id, r.competition_id, r.title, r.challenge_label, r.description, r.created_by, r.last_seq, r.archived_at, r.created_at,
		(SELECT COUNT(*) FROM work_cards w WHERE w.room_id=r.id AND w.status IN ('active','blocked')),
		(SELECT COUNT(*) FROM entries e WHERE e.room_id=r.id AND e.kind='help_request' AND e.claimed_at IS NULL)
		FROM rooms r WHERE r.competition_id=? ORDER BY r.archived_at IS NOT NULL, r.id`, competitionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]RoomSummary, 0, 8)
	for rows.Next() {
		var rs RoomSummary
		var archived sql.NullString
		if err := rows.Scan(&rs.ID, &rs.CompetitionID, &rs.Title, &rs.ChallengeLabel, &rs.Description, &rs.CreatedBy, &rs.LastSeq, &archived, &rs.CreatedAt,
			&rs.ActiveCards, &rs.OpenHelp); err != nil {
			return nil, err
		}
		rs.ArchivedAt = strFromNull(archived)
		out = append(out, rs)
	}
	return out, rows.Err()
}

// UpdateRoom applies a partial update: empty fields keep current values;
// Archived is a tri-state: nil = keep, false = unarchive, true = archive.
func UpdateRoom(ctx context.Context, q Querier, r *Room, archived *bool) error {
	var arch any
	if archived != nil {
		if *archived {
			arch = Now()
		} else {
			arch = sql.NullString{} // explicitly clear
		}
	} else {
		// keep: use a no-op self-assignment via COALESCE trick below
		arch = nil
	}
	if archived == nil {
		_, err := q.ExecContext(ctx, `UPDATE rooms SET title=COALESCE(NULLIF(?,''),title),
			challenge_label=COALESCE(NULLIF(?,''),challenge_label),
			description=COALESCE(NULLIF(?,''),description) WHERE id=?`, r.Title, r.ChallengeLabel, r.Description, r.ID)
		return err
	}
	_, err := q.ExecContext(ctx, `UPDATE rooms SET title=COALESCE(NULLIF(?,''),title),
		challenge_label=COALESCE(NULLIF(?,''),challenge_label),
		description=COALESCE(NULLIF(?,''),description), archived_at=? WHERE id=?`,
		r.Title, r.ChallengeLabel, r.Description, arch, r.ID)
	return err
}

// BumpRoomSeq increments the room's event sequence inside the caller's
// transaction and returns the new value.
func BumpRoomSeq(ctx context.Context, q Querier, roomID int64) (int64, error) {
	var seq int64
	err := q.QueryRowContext(ctx, "UPDATE rooms SET last_seq=last_seq+1 WHERE id=? RETURNING last_seq", roomID).Scan(&seq)
	return seq, err
}
