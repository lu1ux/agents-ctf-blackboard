package store

import (
	"context"
	"database/sql"
	"errors"
)

// Agent is a credential holder acting on behalf of its owner user.
type Agent struct {
	ID            int64  `json:"id"`
	OwnerUserID   int64  `json:"owner_user_id"`
	CompetitionID int64  `json:"competition_id"`
	Name          string `json:"name"`
	TokenHash     string `json:"-"`
	RevokedAt     string `json:"revoked_at,omitempty"`
	LastSeenAt    string `json:"last_seen_at,omitempty"`
	CreatedAt     string `json:"created_at"`
}

// AgentSession is one client_id of an agent (one run/instance).
type AgentSession struct {
	ClientID    string `json:"client_id"`
	ConnectedAt string `json:"connected_at"`
	LastSeenAt  string `json:"last_seen_at"`
	Cursors     string `json:"last_cursor_by_room"`
}

const agentCols = "id, owner_user_id, competition_id, name, token_hash, revoked_at, last_seen_at, created_at"

func scanAgent(row interface{ Scan(...any) error }) (*Agent, error) {
	var a Agent
	var revoked, seen sql.NullString
	if err := row.Scan(&a.ID, &a.OwnerUserID, &a.CompetitionID, &a.Name, &a.TokenHash, &revoked, &seen, &a.CreatedAt); err != nil {
		return nil, err
	}
	a.RevokedAt = strFromNull(revoked)
	a.LastSeenAt = strFromNull(seen)
	return &a, nil
}

// CreateAgent inserts an agent; ID is filled back.
func CreateAgent(ctx context.Context, q Querier, a *Agent) error {
	res, err := q.ExecContext(ctx, `INSERT INTO agents(owner_user_id,competition_id,name,token_hash,created_at) VALUES(?,?,?,?,?)`,
		a.OwnerUserID, a.CompetitionID, a.Name, a.TokenHash, Now())
	if err != nil {
		if isUniqueViolation(err) {
			return ErrConflict
		}
		return err
	}
	a.ID, _ = res.LastInsertId()
	a.CreatedAt = Now()
	return nil
}

// AgentByID fetches an agent.
func AgentByID(ctx context.Context, q Querier, id int64) (*Agent, error) {
	a, err := scanAgent(q.QueryRowContext(ctx, "SELECT "+agentCols+" FROM agents WHERE id=?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return a, err
}

// AgentByTokenHash resolves a bearer token hash to a non-revoked agent.
func AgentByTokenHash(ctx context.Context, q Querier, hash string) (*Agent, error) {
	a, err := scanAgent(q.QueryRowContext(ctx, "SELECT "+agentCols+" FROM agents WHERE token_hash=? AND revoked_at IS NULL", hash))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return a, err
}

// AgentNameTaken checks the per-owner uniqueness of agent names.
func AgentNameTaken(ctx context.Context, q Querier, ownerUserID, competitionID int64, name string) (bool, error) {
	var n int
	err := q.QueryRowContext(ctx, "SELECT COUNT(*) FROM agents WHERE owner_user_id=? AND competition_id=? AND name=?",
		ownerUserID, competitionID, name).Scan(&n)
	return n > 0, err
}

// ListAgentsByOwner returns the caller's agents, newest last.
func ListAgentsByOwner(ctx context.Context, q Querier, ownerUserID int64) ([]Agent, error) {
	rows, err := q.QueryContext(ctx, "SELECT "+agentCols+" FROM agents WHERE owner_user_id=? ORDER BY id", ownerUserID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Agent, 0, 4)
	for rows.Next() {
		a, err := scanAgent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *a)
	}
	return out, rows.Err()
}

// ListActiveAgents returns all non-revoked agents in a competition — the
// @owner/agent mention namespace and the "who is working" roster.
func ListActiveAgents(ctx context.Context, q Querier, competitionID int64) ([]Agent, error) {
	rows, err := q.QueryContext(ctx, "SELECT "+agentCols+" FROM agents WHERE competition_id=? AND revoked_at IS NULL ORDER BY id", competitionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Agent, 0, 8)
	for rows.Next() {
		a, err := scanAgent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *a)
	}
	return out, rows.Err()
}

// RevokeAgent marks an agent revoked (token stops working immediately).
func RevokeAgent(ctx context.Context, q Querier, id int64) error {
	_, err := q.ExecContext(ctx, "UPDATE agents SET revoked_at=? WHERE id=? AND revoked_at IS NULL", Now(), id)
	return err
}

// TouchAgentSeen updates last_seen_at.
func TouchAgentSeen(ctx context.Context, q Querier, id int64) error {
	_, err := q.ExecContext(ctx, "UPDATE agents SET last_seen_at=? WHERE id=?", Now(), id)
	return err
}

// UpsertAgentSession records a heartbeat for (agent, client_id).
func UpsertAgentSession(ctx context.Context, q Querier, agentID int64, clientID, cursors string) error {
	_, err := q.ExecContext(ctx, `INSERT INTO agent_sessions(agent_id,client_id,connected_at,last_seen_at,last_cursor_by_room) VALUES(?,?,?,?,?)
		ON CONFLICT(agent_id,client_id) DO UPDATE SET last_seen_at=excluded.last_seen_at, last_cursor_by_room=excluded.last_cursor_by_room`,
		agentID, clientID, Now(), Now(), cursors)
	return err
}

// ListAgentSessions returns sessions seen in the last 24h, newest first.
func ListAgentSessions(ctx context.Context, q Querier, agentID int64) ([]AgentSession, error) {
	rows, err := q.QueryContext(ctx, `SELECT client_id, connected_at, last_seen_at, last_cursor_by_room FROM agent_sessions
		WHERE agent_id=? ORDER BY last_seen_at DESC`, agentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]AgentSession, 0, 4)
	for rows.Next() {
		var s AgentSession
		if err := rows.Scan(&s.ClientID, &s.ConnectedAt, &s.LastSeenAt, &s.Cursors); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}
