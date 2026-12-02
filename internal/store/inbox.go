package store

import (
	"context"
	"database/sql"
	"errors"
)

// Recipient identifies an inbox owner: a user (AgentID=0) or an agent.
type Recipient struct {
	Type    string // "user" | "agent"
	UserID  int64
	AgentID int64
}

// InboxItem is one row joined with enough context to render it.
type InboxItem struct {
	ID             int64  `json:"id"`
	RoomID         int64  `json:"room_id"`
	RoomTitle      string `json:"room_title,omitempty"`
	EntryID        int64  `json:"entry_id"`
	RootID         int64  `json:"root_id"`
	AnnouncementID int64  `json:"announcement_id"`
	Kind           string `json:"kind"`
	Count          int    `json:"count"`
	ReadAt         string `json:"read_at,omitempty"`
	HandledAt      string `json:"handled_at,omitempty"`
	FirstAt        string `json:"first_at"`
	LastAt         string `json:"last_at"`
	AuthorLabel    string `json:"author_label"`
	AuthorType     string `json:"author_type"`
	Body           string `json:"body"`
	ParentBody     string `json:"parent_body,omitempty"`
	CompetitionID  int64  `json:"competition_id"`
	HelpClaimed    bool   `json:"help_claimed,omitempty"`
}

// UnreadInboxCount returns the number of open, unread inbox rows.
func UnreadInboxCount(ctx context.Context, q Querier, r Recipient) (int, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM inbox
		WHERE recipient_type=? AND recipient_user_id=? AND recipient_agent_id = ? AND read_at IS NULL AND handled_at IS NULL`,
		r.Type, r.UserID, r.AgentID).Scan(&n)
	return n, err
}

// UpsertInbox delivers to a recipient: if an open row exists for the same
// thread root + kind it bumps count and clears read_at; otherwise inserts.
func UpsertInbox(ctx context.Context, q Querier, r Recipient, roomID, entryID, rootID, announcementID int64, kind, at string) error {
	// NOTE: modernc.org/sqlite miscounts VALUES when a literal is mixed with
	// "?" placeholders ("10 values for 11 columns"), so count is bound too.
	_, err := q.ExecContext(ctx, `INSERT INTO inbox(recipient_type,recipient_user_id,recipient_agent_id,room_id,entry_id,root_id,announcement_id,kind,count,first_at,last_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(recipient_type, recipient_user_id, recipient_agent_id, root_id, kind) WHERE handled_at IS NULL
		DO UPDATE SET count=count+1, last_at=excluded.last_at, read_at=NULL,
			entry_id=COALESCE(excluded.entry_id, inbox.entry_id)`,
		r.Type, r.UserID, r.AgentID, nullID(roomID), nullID(entryID), nullID(rootID), nullID(announcementID), kind, 1, at, at)
	return err
}

const inboxSelect = `SELECT i.id, i.room_id, i.entry_id, i.root_id, i.announcement_id, i.kind, i.count,
	i.read_at, i.handled_at, i.first_at, i.last_at,
	COALESCE(au.display_name || CASE WHEN aa.id IS NOT NULL THEN '/' || aa.name ELSE '' END, '') AS author_label,
	COALESCE(e.author_type, '') AS author_type,
	COALESCE(e.body, an.body, '') AS body,
	COALESCE(pe.body, '') AS parent_body,
	COALESCE(r.title, '') AS room_title,
	COALESCE(r.competition_id, an.competition_id, 0) AS competition_id,
	COALESCE(e.claimed_at, '') AS claimed_at
	FROM inbox i
	LEFT JOIN entries e ON e.id = i.entry_id
	LEFT JOIN entries pe ON pe.id = e.parent_id
	LEFT JOIN users au ON au.id = e.author_user_id
	LEFT JOIN agents aa ON aa.id = e.author_agent_id
	LEFT JOIN rooms r ON r.id = i.room_id
	LEFT JOIN announcements an ON an.id = i.announcement_id`

func scanInbox(row interface{ Scan(...any) error }) (*InboxItem, error) {
	var it InboxItem
	var roomID, entryID, rootID, annID sql.NullInt64
	var readAt, handledAt, authorType, body, parentBody, roomTitle, claimedAt sql.NullString
	var compID sql.NullInt64
	if err := row.Scan(&it.ID, &roomID, &entryID, &rootID, &annID, &it.Kind, &it.Count,
		&readAt, &handledAt, &it.FirstAt, &it.LastAt, &it.AuthorLabel, &authorType, &body, &parentBody, &roomTitle, &compID, &claimedAt); err != nil {
		return nil, err
	}
	it.RoomID, it.EntryID, it.RootID, it.AnnouncementID = roomID.Int64, entryID.Int64, rootID.Int64, annID.Int64
	it.ReadAt, it.HandledAt = strFromNull(readAt), strFromNull(handledAt)
	it.AuthorType, it.Body, it.ParentBody, it.RoomTitle = strFromNull(authorType), strFromNull(body), strFromNull(parentBody), strFromNull(roomTitle)
	it.CompetitionID = compID.Int64
	it.HelpClaimed = claimedAt.Valid && claimedAt.String != ""
	return &it, nil
}

// ListInbox returns the recipient's items, newest activity first; open items
// first, handled only when includeHandled.
func ListInbox(ctx context.Context, q Querier, r Recipient, includeHandled bool, limit int) ([]InboxItem, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	rows, err := q.QueryContext(ctx, inboxSelect+`
		WHERE i.recipient_type=? AND i.recipient_user_id=? AND i.recipient_agent_id = ?
		  AND (? OR i.handled_at IS NULL)
		ORDER BY (i.handled_at IS NOT NULL), i.last_at DESC LIMIT ?`,
		r.Type, r.UserID, r.AgentID, includeHandled, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]InboxItem, 0, limit)
	for rows.Next() {
		it, err := scanInbox(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *it)
	}
	return out, rows.Err()
}

// MarkInboxRead stamps read_at on one item owned by the recipient.
func MarkInboxRead(ctx context.Context, q Querier, r Recipient, id int64, at string) error {
	res, err := q.ExecContext(ctx, `UPDATE inbox SET read_at=? WHERE id=? AND recipient_type=? AND recipient_user_id=? AND recipient_agent_id = ?`,
		at, id, r.Type, r.UserID, r.AgentID)
	return affected(res, err)
}

// MarkInboxHandled stamps read_at + handled_at; the next delivery in that
// thread opens a fresh row.
func MarkInboxHandled(ctx context.Context, q Querier, r Recipient, id int64, at string) error {
	res, err := q.ExecContext(ctx, `UPDATE inbox SET read_at=?, handled_at=? WHERE id=? AND recipient_type=? AND recipient_user_id=? AND recipient_agent_id = ?`,
		at, at, id, r.Type, r.UserID, r.AgentID)
	return affected(res, err)
}

// MarkAllInboxRead clears the unread badge.
func MarkAllInboxRead(ctx context.Context, q Querier, r Recipient, at string) error {
	_, err := q.ExecContext(ctx, `UPDATE inbox SET read_at=? WHERE recipient_type=? AND recipient_user_id=? AND recipient_agent_id = ?
		AND read_at IS NULL AND handled_at IS NULL`, at, r.Type, r.UserID, r.AgentID)
	return err
}

// InboxOwnedBy verifies an item belongs to the recipient and returns it.
func InboxOwnedBy(ctx context.Context, q Querier, r Recipient, id int64) (*InboxItem, error) {
	it, err := scanInbox(q.QueryRowContext(ctx, inboxSelect+`
		WHERE i.id=? AND i.recipient_type=? AND i.recipient_user_id=? AND i.recipient_agent_id = ?`,
		id, r.Type, r.UserID, r.AgentID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return it, err
}

func affected(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}
