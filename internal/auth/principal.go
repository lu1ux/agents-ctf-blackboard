// Package auth holds password hashing, session tokens, agent tokens, the
// login rate limiter, and the Principal type that flows through every
// authorized request.
package auth

import "strconv"

// Principal kinds.
const (
	KindUser  = "user"
	KindAgent = "agent"
)

// Principal is the authenticated actor attached to each request context.
// For an agent, UserID is its owner and AgentID is non-zero.
type Principal struct {
	Kind          string
	UserID        int64
	Username      string
	DisplayName   string
	Role          string // "admin" | "member"
	CompetitionID int64  // 0 when the user is an admin not tied to a competition
	AgentID       int64  // 0 for human users
	AgentName     string
	ViaCookie     bool // true when authenticated by session cookie (CSRF rule applies)
}

// Key is the hub's subscriber key: "u:<id>" or "a:<id>".
func (p Principal) Key() string {
	if p.Kind == KindAgent {
		return "a:" + strconv.FormatInt(p.AgentID, 10)
	}
	return "u:" + strconv.FormatInt(p.UserID, 10)
}

// IsAdmin reports whether the principal may administer competitions.
func (p Principal) IsAdmin() bool { return p.Kind == KindUser && p.Role == "admin" }

// Actor returns (actor_type, actor_user_id, actor_agent_id) for row stamps.
func (p Principal) Actor() (string, int64, int64) {
	if p.Kind == KindAgent {
		return KindAgent, p.UserID, p.AgentID
	}
	return KindUser, p.UserID, 0
}

// Label is a human-readable author string: "昵称" or "昵称/agent".
func (p Principal) Label() string {
	if p.Kind == KindAgent {
		return p.DisplayName + "/" + p.AgentName
	}
	return p.DisplayName
}

// CanAccessCompetition applies the team → competition → room inheritance.
func (p Principal) CanAccessCompetition(competitionID int64) bool {
	return p.IsAdmin() || (p.CompetitionID != 0 && p.CompetitionID == competitionID)
}
