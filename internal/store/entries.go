package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

// Entry is one record in a room: finding / question / hypothesis / review /
// handoff / note / help_request. Replies and reviews point at a parent and
// share the thread's root_id. Entries are append-only.
type Entry struct {
	ID               int64    `json:"id"`
	RoomID           int64    `json:"room_id"`
	AuthorType       string   `json:"author_type"`
	AuthorUserID     int64    `json:"author_user_id"`
	AuthorAgentID    int64    `json:"author_agent_id"`
	Kind             string   `json:"kind"`
	ParentID         int64    `json:"parent_id"`
	RootID           int64    `json:"root_id"`
	Body             string   `json:"body"`
	ArtifactRefs     []string `json:"artifact_refs"`
	Claim            string   `json:"claim,omitempty"`
	ClaimedByType    string   `json:"claimed_by_type,omitempty"`
	ClaimedByUserID  int64    `json:"claimed_by_user_id"`
	ClaimedByAgentID int64    `json:"claimed_by_agent_id"`
	ClaimedAt        string   `json:"claimed_at,omitempty"`
	RequestID        string   `json:"-"`
	CreatedAt        string   `json:"created_at"`
	// Joined for display.
	AuthorLabel       string `json:"author_label"`
	ClaimedByLabel    string `json:"claimed_by_label,omitempty"`
	ParentAuthorLabel string `json:"parent_author_label,omitempty"`
	ParentBody        string `json:"parent_body,omitempty"`
}

const entryCols = `e.id, e.room_id, e.author_type, e.author_user_id, e.author_agent_id, e.kind, e.parent_id, e.root_id,
	e.body, e.artifact_refs, e.claim, e.claimed_by_type, e.claimed_by_user_id, e.claimed_by_agent_id, e.claimed_at, e.request_id, e.created_at,
	COALESCE(au.display_name || CASE WHEN e.author_agent_id IS NOT NULL THEN '/' || aa.name ELSE '' END, '') AS author_label,
	COALESCE(cu.display_name || CASE WHEN e.claimed_by_agent_id IS NOT NULL THEN '/' || ca.name ELSE '' END, '') AS claimed_by_label,
	COALESCE(pu.display_name || CASE WHEN pe.author_agent_id IS NOT NULL THEN '/' || pa.name ELSE '' END, '') AS parent_author_label,
	COALESCE(pe.body, '') AS parent_body`

const entryJoins = ` FROM entries e
	LEFT JOIN users au ON au.id = e.author_user_id
	LEFT JOIN agents aa ON aa.id = e.author_agent_id
	LEFT JOIN users cu ON cu.id = e.claimed_by_user_id
	LEFT JOIN agents ca ON ca.id = e.claimed_by_agent_id
	LEFT JOIN entries pe ON pe.id = e.parent_id
	LEFT JOIN users pu ON pu.id = pe.author_user_id
	LEFT JOIN agents pa ON pa.id = pe.author_agent_id`

func scanEntry(row interface{ Scan(...any) error }) (*Entry, error) {
	var e Entry
	var parentID, rootID, aid, cuid, caid sql.NullInt64
	var refs, claim, claimedType, claimedAt, authorLabel, claimedLabel, parentAuthorLabel, parentBody sql.NullString
	if err := row.Scan(&e.ID, &e.RoomID, &e.AuthorType, &e.AuthorUserID, &aid, &e.Kind, &parentID, &rootID,
		&e.Body, &refs, &claim, &claimedType, &cuid, &caid, &claimedAt, &e.RequestID, &e.CreatedAt,
		&authorLabel, &claimedLabel, &parentAuthorLabel, &parentBody); err != nil {
		return nil, err
	}
	e.AuthorAgentID, e.ParentID, e.RootID = idFromNull(aid), idFromNull(parentID), idFromNull(rootID)
	e.ClaimedByUserID, e.ClaimedByAgentID = idFromNull(cuid), idFromNull(caid)
	e.Claim, e.ClaimedByType, e.ClaimedAt = strFromNull(claim), strFromNull(claimedType), strFromNull(claimedAt)
	e.AuthorLabel, e.ClaimedByLabel = strFromNull(authorLabel), strFromNull(claimedLabel)
	e.ParentAuthorLabel, e.ParentBody = strFromNull(parentAuthorLabel), strFromNull(parentBody)
	e.ArtifactRefs = decodeRefs(strFromNull(refs))
	return &e, nil
}

func decodeRefs(raw string) []string {
	var out []string
	if raw == "" {
		return out
	}
	_ = json.Unmarshal([]byte(raw), &out)
	return out
}

func encodeRefs(refs []string) string {
	if len(refs) == 0 {
		return "[]"
	}
	b, _ := json.Marshal(refs)
	return string(b)
}

// InsertEntry inserts an entry inside the caller's transaction. For roots,
// the id is pre-allocated so root_id can equal id (NOT NULL + FK).
func InsertEntry(ctx context.Context, q Querier, e *Entry) error {
	var next int64
	if err := q.QueryRowContext(ctx, "SELECT COALESCE(MAX(id),0)+1 FROM entries").Scan(&next); err != nil {
		return err
	}
	e.ID = next
	e.RootID = next
	if e.ParentID != 0 {
		parent, err := EntryByID(ctx, q, e.ParentID)
		if err != nil {
			return err
		}
		if parent.RoomID != e.RoomID {
			return ErrInvalid
		}
		e.RootID = parent.RootID
	}
	var aid any
	if e.AuthorAgentID != 0 {
		aid = e.AuthorAgentID
	}
	var parentID any
	if e.ParentID != 0 {
		parentID = e.ParentID
	}
	var claim any
	if e.Claim != "" {
		claim = e.Claim
	}
	e.CreatedAt = Now()
	_, err := q.ExecContext(ctx, `INSERT INTO entries(id,room_id,author_type,author_user_id,author_agent_id,kind,parent_id,root_id,body,artifact_refs,claim,request_id,created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		e.ID, e.RoomID, e.AuthorType, e.AuthorUserID, aid, e.Kind, parentID, e.RootID, e.Body, encodeRefs(e.ArtifactRefs), claim, e.RequestID, e.CreatedAt)
	if err != nil {
		if isUniqueViolation(err) {
			return ErrDuplicateRequest
		}
		return err
	}
	return nil
}

// EntryByID fetches one entry with display joins.
func EntryByID(ctx context.Context, q Querier, id int64) (*Entry, error) {
	e, err := scanEntry(q.QueryRowContext(ctx, "SELECT "+entryCols+entryJoins+" WHERE e.id=?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return e, err
}

// EntryByRequestID finds a prior write with the same idempotency key.
func EntryByRequestID(ctx context.Context, q Querier, roomID int64, a Actor, requestID string) (*Entry, error) {
	e, err := scanEntry(q.QueryRowContext(ctx, "SELECT "+entryCols+entryJoins+
		" WHERE e.room_id=? AND e.author_type=? AND e.author_user_id=? AND e.author_agent_id IS ? AND e.request_id=?",
		roomID, a.Type, a.UserID, nullID(a.AgentID), requestID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return e, err
}

// ListEntries returns the newest limit entries of a room ordered by id.
func ListEntries(ctx context.Context, q Querier, roomID int64, limit int) ([]Entry, error) {
	if limit <= 0 || limit > 2000 {
		limit = 500
	}
	rows, err := q.QueryContext(ctx, "SELECT "+entryCols+entryJoins+
		" WHERE e.room_id=? ORDER BY e.id DESC LIMIT ?", roomID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Entry, 0, limit)
	for rows.Next() {
		e, err := scanEntry(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *e)
	}
	// Return ascending (oldest first) for rendering.
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, rows.Err()
}

// CountEntries is the total number of entries in a room.
func CountEntries(ctx context.Context, q Querier, roomID int64) (int, error) {
	var n int
	err := q.QueryRowContext(ctx, "SELECT COUNT(*) FROM entries WHERE room_id=?", roomID).Scan(&n)
	return n, err
}

// ListOpenHelp returns unclaimed help requests.
func ListOpenHelp(ctx context.Context, q Querier, roomID int64) ([]Entry, error) {
	rows, err := q.QueryContext(ctx, "SELECT "+entryCols+entryJoins+
		" WHERE e.room_id=? AND e.kind='help_request' AND e.claimed_at IS NULL ORDER BY e.id", roomID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Entry, 0, 4)
	for rows.Next() {
		e, err := scanEntry(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *e)
	}
	return out, rows.Err()
}

// ClaimHelp marks a help request claimed by the actor; returns ErrConflict
// if already claimed.
func ClaimHelp(ctx context.Context, q Querier, entryID int64, a Actor) error {
	var aid any
	if a.AgentID != 0 {
		aid = a.AgentID
	}
	res, err := q.ExecContext(ctx, `UPDATE entries SET claimed_by_type=?, claimed_by_user_id=?, claimed_by_agent_id=?, claimed_at=?
		WHERE id=? AND kind='help_request' AND claimed_at IS NULL`, a.Type, a.UserID, aid, Now(), entryID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrConflict
	}
	return nil
}

// ThreadOutline summarizes a thread whose root lies before the snapshot
// window, so a client can decide which old thread to fetch in full.
type ThreadOutline struct {
	RootID       int64    `json:"root_id"`
	Kind         string   `json:"kind"`
	AuthorLabel  string   `json:"author_label"`
	AuthorType   string   `json:"author_type"`
	CreatedAt    string   `json:"created_at"`
	Snippet      string   `json:"snippet"`
	ArtifactRefs []string `json:"artifact_refs"`
	Replies      int      `json:"replies"`
	Participants []string `json:"participants"`
	LastReplyAt  string   `json:"last_reply_at,omitempty"`
}

// ListEntryOutlines returns root threads with id < beforeID, oldest first,
// with reply counts / participants / last reply time. Returns the full set
// (callers cap and mark truncation).
func ListEntryOutlines(ctx context.Context, q Querier, roomID, beforeID int64) ([]ThreadOutline, error) {
	if beforeID <= 0 {
		return []ThreadOutline{}, nil
	}
	rows, err := q.QueryContext(ctx, "SELECT "+entryCols+entryJoins+
		" WHERE e.room_id=? AND e.id<? AND e.parent_id IS NULL ORDER BY e.id", roomID, beforeID)
	if err != nil {
		return nil, err
	}
	out := []ThreadOutline{}
	idx := map[int64]int{}
	for rows.Next() {
		e, err := scanEntry(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		idx[e.ID] = len(out)
		out = append(out, ThreadOutline{RootID: e.ID, Kind: e.Kind, AuthorLabel: e.AuthorLabel, AuthorType: e.AuthorType,
			CreatedAt: e.CreatedAt, Snippet: snippet(e.Body, 120), ArtifactRefs: e.ArtifactRefs, Replies: 0, Participants: []string{}})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Reply aggregates for exactly these roots.
	rrows, err := q.QueryContext(ctx, `SELECT r.root_id, SUM(CASE WHEN r.id = r.root_id THEN 0 ELSE 1 END), MAX(CASE WHEN r.id = r.root_id THEN NULL ELSE r.created_at END),
		GROUP_CONCAT(DISTINCT COALESCE(pu.display_name || CASE WHEN r.author_agent_id IS NOT NULL THEN '/' || pa.name ELSE '' END, ''))
		FROM entries r LEFT JOIN users pu ON pu.id = r.author_user_id LEFT JOIN agents pa ON pa.id = r.author_agent_id
		WHERE r.room_id=? AND r.root_id IN (SELECT id FROM entries WHERE room_id=? AND id<? AND parent_id IS NULL)
		GROUP BY r.root_id`, roomID, roomID, beforeID)
	if err != nil {
		return nil, err
	}
	defer rrows.Close()
	for rrows.Next() {
		var rootID int64
		var n int
		var last, people sql.NullString
		if err := rrows.Scan(&rootID, &n, &last, &people); err != nil {
			return nil, err
		}
		if i, ok := idx[rootID]; ok {
			out[i].Replies = n
			out[i].LastReplyAt = strFromNull(last)
			if p := strFromNull(people); p != "" {
				out[i].Participants = strings.Split(p, ",")
			}
		}
	}
	return out, rrows.Err()
}

// EntryThread returns the root entry and every reply in its thread, in id order.
func EntryThread(ctx context.Context, q Querier, roomID, rootID int64) ([]Entry, error) {
	rows, err := q.QueryContext(ctx, "SELECT "+entryCols+entryJoins+
		" WHERE e.room_id=? AND (e.id=? OR e.root_id=?) ORDER BY e.id", roomID, rootID, rootID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Entry, 0, 8)
	for rows.Next() {
		e, err := scanEntry(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *e)
	}
	if len(out) == 0 {
		return nil, ErrNotFound
	}
	return out, rows.Err()
}

func snippet(body string, n int) string {
	body = strings.NewReplacer("\n", " ", "\r", "").Replace(body)
	r := []rune(body)
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return body
}
