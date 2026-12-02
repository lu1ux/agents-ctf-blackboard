package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// Competition is the team space: capacity-bounded accounts + rooms.
type Competition struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Slug        string `json:"slug"`
	Description string `json:"description"`
	Capacity    int    `json:"capacity"`
	CreatedBy   int64  `json:"created_by"`
	ArchivedAt  string `json:"archived_at,omitempty"`
	CreatedAt   string `json:"created_at"`
}

// CompetitionWithCount adds live member/room counts for listings.
type CompetitionWithCount struct {
	Competition
	MemberCount int `json:"member_count"`
	RoomCount   int `json:"room_count"`
}

const compCols = "id, name, slug, description, capacity, created_by, archived_at, created_at"

func scanCompetition(row interface{ Scan(...any) error }) (*Competition, error) {
	var c Competition
	var archived sql.NullString
	if err := row.Scan(&c.ID, &c.Name, &c.Slug, &c.Description, &c.Capacity, &c.CreatedBy, &archived, &c.CreatedAt); err != nil {
		return nil, err
	}
	c.ArchivedAt = strFromNull(archived)
	return &c, nil
}

// isUniqueViolation reports whether err is a SQLite UNIQUE constraint failure.
func isUniqueViolation(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

// CreateCompetition inserts a competition; ID is filled back.
func CreateCompetition(ctx context.Context, q Querier, c *Competition) error {
	res, err := q.ExecContext(ctx, `INSERT INTO competitions(name,slug,description,capacity,created_by,created_at) VALUES(?,?,?,?,?,?)`,
		c.Name, c.Slug, c.Description, c.Capacity, c.CreatedBy, Now())
	if err != nil {
		if isUniqueViolation(err) {
			return ErrConflict
		}
		return err
	}
	c.ID, _ = res.LastInsertId()
	c.CreatedAt = Now()
	return nil
}

// CompetitionByID fetches one competition.
func CompetitionByID(ctx context.Context, q Querier, id int64) (*Competition, error) {
	c, err := scanCompetition(q.QueryRowContext(ctx, "SELECT "+compCols+" FROM competitions WHERE id=?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return c, err
}

// SlugExists checks slug uniqueness.
func SlugExists(ctx context.Context, q Querier, slug string, excludeID int64) (bool, error) {
	var n int
	err := q.QueryRowContext(ctx, "SELECT COUNT(*) FROM competitions WHERE slug=? AND id<>?", slug, excludeID).Scan(&n)
	return n > 0, err
}

// UpdateCompetition applies a partial update: empty Name/Description keep
// the current value; ArchivedAt is set verbatim ("" = unarchive).
func UpdateCompetition(ctx context.Context, q Querier, c *Competition) error {
	_, err := q.ExecContext(ctx, `UPDATE competitions SET
		name=COALESCE(NULLIF(?,''),name),
		description=COALESCE(NULLIF(?,''),description),
		archived_at=?
		WHERE id=?`, c.Name, c.Description, nullString(c.ArchivedAt), c.ID)
	return err
}

// ListCompetitions returns all competitions newest-first with counts.
func ListCompetitions(ctx context.Context, q Querier) ([]CompetitionWithCount, error) {
	rows, err := q.QueryContext(ctx, `SELECT c.id,c.name,c.slug,c.description,c.capacity,c.created_by,c.archived_at,c.created_at,
		(SELECT COUNT(*) FROM users u WHERE u.competition_id=c.id AND u.disabled_at IS NULL),
		(SELECT COUNT(*) FROM rooms r WHERE r.competition_id=c.id AND r.archived_at IS NULL)
		FROM competitions c ORDER BY c.id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CompetitionWithCount
	for rows.Next() {
		var cc CompetitionWithCount
		var archived sql.NullString
		if err := rows.Scan(&cc.ID, &cc.Name, &cc.Slug, &cc.Description, &cc.Capacity, &cc.CreatedBy, &archived, &cc.CreatedAt,
			&cc.MemberCount, &cc.RoomCount); err != nil {
			return nil, err
		}
		cc.ArchivedAt = strFromNull(archived)
		out = append(out, cc)
	}
	return out, rows.Err()
}

// Announcement is a competition-wide notice from the admin.
type Announcement struct {
	ID            int64  `json:"id"`
	CompetitionID int64  `json:"competition_id"`
	AuthorID      int64  `json:"author_id"`
	Body          string `json:"body"`
	CreatedAt     string `json:"created_at"`
}

// CreateAnnouncement inserts an announcement; ID is filled back.
func CreateAnnouncement(ctx context.Context, q Querier, a *Announcement) error {
	res, err := q.ExecContext(ctx, `INSERT INTO announcements(competition_id,author_id,body,created_at) VALUES(?,?,?,?)`,
		a.CompetitionID, a.AuthorID, a.Body, Now())
	if err != nil {
		return err
	}
	a.ID, _ = res.LastInsertId()
	a.CreatedAt = Now()
	return nil
}

// ListAnnouncements returns the newest limit announcements of a competition.
func ListAnnouncements(ctx context.Context, q Querier, competitionID int64, limit int) ([]Announcement, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, competition_id, author_id, body, created_at FROM announcements
		WHERE competition_id=? ORDER BY id DESC LIMIT ?`, competitionID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Announcement, 0, limit)
	for rows.Next() {
		var a Announcement
		if err := rows.Scan(&a.ID, &a.CompetitionID, &a.AuthorID, &a.Body, &a.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
