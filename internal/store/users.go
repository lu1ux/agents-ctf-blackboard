package store

import (
	"context"
	"database/sql"
	"errors"
)

// User is a member or the admin.
type User struct {
	ID            int64  `json:"id"`
	Username      string `json:"username"`
	PasswordHash  string `json:"-"`
	PasswordEnc   string `json:"-"` // sealed copy for admin reveal; never serialized
	Role          string `json:"role"`
	CompetitionID int64  `json:"competition_id"`
	DisplayName   string `json:"display_name"`
	DisabledAt    string `json:"disabled_at,omitempty"`
	CreatedAt     string `json:"created_at"`
}

const userCols = "id, username, password_hash, password_enc, role, competition_id, display_name, disabled_at, created_at"

func scanUser(row interface{ Scan(...any) error }) (*User, error) {
	var u User
	var comp sql.NullInt64
	var disabled sql.NullString
	if err := row.Scan(&u.ID, &u.Username, &u.PasswordHash, &u.PasswordEnc, &u.Role, &comp, &u.DisplayName, &disabled, &u.CreatedAt); err != nil {
		return nil, err
	}
	u.CompetitionID = idFromNull(comp)
	u.DisabledAt = strFromNull(disabled)
	return &u, nil
}

// CreateUser inserts a user; ID is filled back.
func CreateUser(ctx context.Context, q Querier, u *User) error {
	res, err := q.ExecContext(ctx, `INSERT INTO users(username,password_hash,password_enc,role,competition_id,display_name,created_at)
		VALUES(?,?,?,?,?,?,?)`, u.Username, u.PasswordHash, u.PasswordEnc, u.Role, nullID(u.CompetitionID), u.DisplayName, Now())
	if err != nil {
		if isUniqueViolation(err) {
			return ErrConflict
		}
		return err
	}
	u.ID, _ = res.LastInsertId()
	u.CreatedAt = Now()
	return nil
}

// UserByUsername looks a user up for login.
func UserByUsername(ctx context.Context, q Querier, username string) (*User, error) {
	u, err := scanUser(q.QueryRowContext(ctx, "SELECT "+userCols+" FROM users WHERE username=?", username))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return u, err
}

// UserByID fetches a user.
func UserByID(ctx context.Context, q Querier, id int64) (*User, error) {
	u, err := scanUser(q.QueryRowContext(ctx, "SELECT "+userCols+" FROM users WHERE id=?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return u, err
}

// CountUsers returns the total number of users (bootstrap check).
func CountUsers(ctx context.Context, q Querier) (int, error) {
	var n int
	err := q.QueryRowContext(ctx, "SELECT COUNT(*) FROM users").Scan(&n)
	return n, err
}

// UsernameExists reports whether the username is taken.
func UsernameExists(ctx context.Context, q Querier, username string) (bool, error) {
	var n int
	err := q.QueryRowContext(ctx, "SELECT COUNT(*) FROM users WHERE username=?", username).Scan(&n)
	return n > 0, err
}

// DisplayNameTaken reports whether another user in the competition already
// uses this display name (case-insensitive) — @mentions rely on uniqueness.
func DisplayNameTaken(ctx context.Context, q Querier, competitionID int64, name string, excludeUserID int64) (bool, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM users
		WHERE competition_id=? AND id<>? AND LOWER(display_name)=LOWER(?)`, competitionID, excludeUserID, name).Scan(&n)
	return n > 0, err
}

// CreateSession stores a session token hash.
func CreateSession(ctx context.Context, q Querier, tokenHash string, userID int64, expiresAt string) error {
	_, err := q.ExecContext(ctx, `INSERT INTO sessions(token_hash,user_id,created_at,expires_at,last_seen_at) VALUES(?,?,?,?,?)`,
		tokenHash, userID, Now(), expiresAt, Now())
	return err
}

// SessionUser resolves a session token to a live, enabled user, sliding the
// expiry forward on success.
func SessionUser(ctx context.Context, q Querier, tokenHash, newExpiry string) (*User, error) {
	var (
		sessID int64
		userID int64
	)
	err := q.QueryRowContext(ctx, "SELECT id,user_id FROM sessions WHERE token_hash=?", tokenHash).Scan(&sessID, &userID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	// Sliding expiry: only if not already expired.
	res, err := q.ExecContext(ctx, "UPDATE sessions SET expires_at=?, last_seen_at=? WHERE id=? AND expires_at>?", newExpiry, Now(), sessID, Now())
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		_, _ = q.ExecContext(ctx, "DELETE FROM sessions WHERE id=?", sessID)
		return nil, ErrNotFound
	}
	u, err := UserByID(ctx, q, userID)
	if err != nil {
		return nil, err
	}
	if u.DisabledAt != "" {
		return nil, ErrForbidden
	}
	return u, nil
}

// DeleteSession logs a session out.
func DeleteSession(ctx context.Context, q Querier, tokenHash string) error {
	_, err := q.ExecContext(ctx, "DELETE FROM sessions WHERE token_hash=?", tokenHash)
	return err
}

// UpdateUserPassword sets a new bcrypt hash and the sealed copy (may be "").
func UpdateUserPassword(ctx context.Context, q Querier, userID int64, hash, enc string) error {
	_, err := q.ExecContext(ctx, "UPDATE users SET password_hash=?, password_enc=? WHERE id=?", hash, enc, userID)
	return err
}

// SetUserDisabled enables/disables a user; disabled users cannot log in and
// lose all active sessions.
func SetUserDisabled(ctx context.Context, q Querier, userID int64, at string) error {
	if _, err := q.ExecContext(ctx, "UPDATE users SET disabled_at=? WHERE id=?", nullString(at), userID); err != nil {
		return err
	}
	if at != "" {
		_, _ = q.ExecContext(ctx, "DELETE FROM sessions WHERE user_id=?", userID)
	}
	return nil
}

// UpdateUserDisplayName changes the display name (uniqueness checked by caller).
func UpdateUserDisplayName(ctx context.Context, q Querier, userID int64, name string) error {
	_, err := q.ExecContext(ctx, "UPDATE users SET display_name=? WHERE id=?", name, userID)
	return err
}

// CountActiveUsers is the number of enabled members in a competition.
func CountActiveUsers(ctx context.Context, q Querier, competitionID int64) (int, error) {
	var n int
	err := q.QueryRowContext(ctx, "SELECT COUNT(*) FROM users WHERE competition_id=? AND disabled_at IS NULL", competitionID).Scan(&n)
	return n, err
}

// ListUsersByCompetition returns every account of a competition (incl. disabled), newest last.
func ListUsersByCompetition(ctx context.Context, q Querier, competitionID int64) ([]User, error) {
	rows, err := q.QueryContext(ctx, "SELECT "+userCols+" FROM users WHERE competition_id=? ORDER BY id", competitionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]User, 0, 8)
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *u)
	}
	return out, rows.Err()
}

// ListHumanMembers returns enabled member users of a competition (for
// help-request broadcasts and announcements).
func ListHumanMembers(ctx context.Context, q Querier, competitionID int64) ([]User, error) {
	rows, err := q.QueryContext(ctx, "SELECT "+userCols+" FROM users WHERE competition_id=? AND disabled_at IS NULL AND role='member' ORDER BY id", competitionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]User, 0, 8)
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *u)
	}
	return out, rows.Err()
}

func nullString(s string) any {
	if s == "" {
		return nil
	}
	return s
}
