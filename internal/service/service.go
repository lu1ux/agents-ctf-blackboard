// Package service implements every business operation on top of the store.
// Both the HTTP handlers and the MCP tools call into this layer, so the
// transaction recipe (membership check → write → event → inbox → commit →
// fan-out) lives in exactly one place.
package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"agents-ctf-blackboard/internal/auth"
	"agents-ctf-blackboard/internal/config"
	"agents-ctf-blackboard/internal/hub"
	"agents-ctf-blackboard/internal/store"
	"agents-ctf-blackboard/internal/validate"
)

// APIError is a user-facing failure with an HTTP status and machine code.
type APIError struct {
	Status  int    `json:"-"`
	Code    string `json:"code"`
	Msg     string `json:"error"`
	Details any    `json:"details,omitempty"`
}

func (e *APIError) Error() string { return e.Msg }

// Constructors for the common statuses.
func BadRequest(msg string) *APIError {
	return &APIError{Status: 400, Code: "invalid_request", Msg: msg}
}
func Unauthorized(msg string) *APIError {
	return &APIError{Status: 401, Code: "unauthorized", Msg: msg}
}
func Forbidden(msg string) *APIError   { return &APIError{Status: 403, Code: "forbidden", Msg: msg} }
func NotFound(msg string) *APIError    { return &APIError{Status: 404, Code: "not_found", Msg: msg} }
func Conflict(msg string) *APIError    { return &APIError{Status: 409, Code: "conflict", Msg: msg} }
func TooLarge(msg string) *APIError    { return &APIError{Status: 413, Code: "too_large", Msg: msg} }
func RateLimited(msg string) *APIError { return &APIError{Status: 429, Code: "rate_limited", Msg: msg} }

// wrapStore maps store sentinels to API errors with Chinese text.
func wrapStore(err error, notFound, conflict, forbidden string) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, store.ErrNotFound):
		return NotFound(notFound)
	case errors.Is(err, store.ErrConflict), errors.Is(err, store.ErrDuplicateRequest):
		return Conflict(conflict)
	case errors.Is(err, store.ErrForbidden):
		return Forbidden(forbidden)
	case errors.Is(err, store.ErrVersionConflict):
		return Conflict(conflict)
	case errors.Is(err, store.ErrInvalid):
		return BadRequest("参数无效")
	}
	var ae *APIError
	if errors.As(err, &ae) {
		return ae
	}
	return err
}

// Service wires store, hub, config and logger together.
type Service struct {
	st  *store.Store
	hub *hub.Hub
	cfg config.Config
	log *slog.Logger
	box *auth.SecretBox // seals the admin-revealable password copy
}

// New builds a Service and wires presence transitions into room streams.
func New(st *store.Store, h *hub.Hub, cfg config.Config, log *slog.Logger) (*Service, error) {
	if log == nil {
		log = slog.Default()
	}
	box, err := loadSecretBox(cfg, log)
	if err != nil {
		return nil, err
	}
	s := &Service{st: st, hub: h, cfg: cfg, log: log, box: box}
	h.SetPresenceHook(s.onPresence)
	return s, nil
}

// loadSecretBox picks the AES-GCM key for the password-reveal copy:
// ACTFBB_SECRET_KEY (base64 32 bytes) if set, else <dir of db>/secret.key,
// generated on first use with 0600. Losing the key only loses the ability
// to reveal existing passwords — login (bcrypt) and resets keep working.
func loadSecretBox(cfg config.Config, log *slog.Logger) (*auth.SecretBox, error) {
	if cfg.SecretKey != "" {
		k, err := auth.DecodeKey(cfg.SecretKey)
		if err != nil {
			return nil, errors.New("ACTFBB_SECRET_KEY 必须是 base64 编码的 32 字节密钥")
		}
		return auth.NewSecretBox(k)
	}
	path := filepath.Join(filepath.Dir(cfg.DBPath), "secret.key")
	if raw, err := os.ReadFile(path); err == nil {
		k, err := auth.DecodeKey(strings.TrimSpace(string(raw)))
		if err != nil {
			return nil, fmt.Errorf("%s 不是合法的 base64 密钥文件", path)
		}
		return auth.NewSecretBox(k)
	}
	k, err := auth.GenerateKey()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, []byte(auth.EncodeKey(k)+"\n"), 0o600); err != nil {
		return nil, fmt.Errorf("写入密钥文件失败: %w", err)
	}
	log.Info("generated password-reveal key", "file", path)
	return auth.NewSecretBox(k)
}

// seal stores the revealable copy; "" plain → "".
func (s *Service) seal(plain string) string { return s.box.Seal(plain) }

// Bootstrap password: keep a revealable copy too.
func (s *Service) hashAndSeal(plain string) (hash, enc string, err error) {
	hash, err = auth.HashPassword(plain)
	if err != nil {
		return "", "", err
	}
	return hash, s.seal(plain), nil
}

// onPresence fans an online/offline transition out to every room of the
// principal's competition as a non-sequenced "presence" event.
func (s *Service) onPresence(key string, online bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var (
		compID int64
		label  string
	)
	if strings.HasPrefix(key, "a:") {
		id, _ := strconv.ParseInt(strings.TrimPrefix(key, "a:"), 10, 64)
		if a, err := store.AgentByID(ctx, s.db(), id); err == nil {
			compID = a.CompetitionID
			if u, err := store.UserByID(ctx, s.db(), a.OwnerUserID); err == nil {
				label = u.DisplayName + "/" + a.Name
			}
		}
	} else if strings.HasPrefix(key, "u:") {
		id, _ := strconv.ParseInt(strings.TrimPrefix(key, "u:"), 10, 64)
		if u, err := store.UserByID(ctx, s.db(), id); err == nil {
			compID = u.CompetitionID
			label = u.DisplayName
		}
	}
	if compID == 0 {
		return
	}
	rooms, err := store.ListRooms(ctx, s.db(), compID)
	if err != nil {
		return
	}
	data, _ := json.Marshal(map[string]any{"key": key, "online": online, "label": label})
	for _, r := range rooms {
		s.hub.PublishRoom(r.ID, hub.Event{RoomID: r.ID, Type: "presence", Data: data})
	}
}

// Store exposes the store for handlers that only read.
func (s *Service) Store() *store.Store { return s.st }

// Hub exposes the hub for SSE handlers.
func (s *Service) Hub() *hub.Hub { return s.hub }

// Config exposes the normalized config.
func (s *Service) Config() config.Config { return s.cfg }

func (s *Service) db() *sql.DB { return s.st.DB() }

// Bootstrap creates the first admin from config when the users table is
// empty. Without ACTFBB_ADMIN_USER the server starts with no way to log in and
// says so loudly.
func (s *Service) Bootstrap(ctx context.Context) error {
	n, err := store.CountUsers(ctx, s.db())
	if err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	if s.cfg.AdminUser == "" {
		s.log.Warn("users table is empty and ACTFBB_ADMIN_USER is not set — nobody can log in until you configure it")
		return nil
	}
	username, err := validate.Username(s.cfg.AdminUser)
	if err != nil {
		return fmt.Errorf("管理员用户名无效: %w", err)
	}
	if s.cfg.AdminPassword == "" {
		return errors.New("ACTFBB_ADMIN_PASSWORD 未设置")
	}
	hash, enc, err := s.hashAndSeal(s.cfg.AdminPassword)
	if err != nil {
		return err
	}
	u := &store.User{Username: username, PasswordHash: hash, PasswordEnc: enc, Role: "admin", DisplayName: "admin"}
	if err := store.CreateUser(ctx, s.db(), u); err != nil {
		return fmt.Errorf("创建管理员失败: %w", err)
	}
	s.log.Info("bootstrap admin created", "username", username)
	return nil
}

// ---------------------------------------------------------------- auth

// LoginResult is returned on successful login; Token is the raw cookie value.
type LoginResult struct {
	User  store.User `json:"user"`
	Token string     `json:"-"`
}

// ErrBadCredentials is the uniform "wrong user or password" answer.
var ErrBadCredentials = Unauthorized("用户名或密码错误")

// dummyHash keeps login timing flat when the username does not exist.
var dummyHash, _ = auth.HashPassword("timing-equalizer-password")

// Login verifies credentials and opens a session.
func (s *Service) Login(ctx context.Context, username, password string) (*LoginResult, error) {
	username = strings.TrimSpace(username)
	u, err := store.UserByUsername(ctx, s.db(), username)
	if errors.Is(err, store.ErrNotFound) {
		_ = auth.CheckPassword(dummyHash, password)
		return nil, ErrBadCredentials
	}
	if err != nil {
		return nil, err
	}
	if !auth.CheckPassword(u.PasswordHash, password) {
		return nil, ErrBadCredentials
	}
	if u.DisabledAt != "" {
		return nil, Forbidden("账号已停用")
	}
	tok, err := auth.NewSessionToken()
	if err != nil {
		return nil, err
	}
	expires := time.Now().Add(s.cfg.SessionTTL).UTC().Format(time.RFC3339)
	if err := store.CreateSession(ctx, s.db(), auth.HashToken(tok), u.ID, expires); err != nil {
		return nil, err
	}
	return &LoginResult{User: *u, Token: tok}, nil
}

// Logout deletes the session behind rawToken.
func (s *Service) Logout(ctx context.Context, rawToken string) error {
	return store.DeleteSession(ctx, s.db(), auth.HashToken(rawToken))
}

// SessionExpiry is the sliding expiry written on every authenticated hit.
func (s *Service) SessionExpiry() string {
	return time.Now().Add(s.cfg.SessionTTL).UTC().Format(time.RFC3339)
}

// PrincipalFromSession resolves a cookie token to a principal.
func (s *Service) PrincipalFromSession(ctx context.Context, rawToken string) (*auth.Principal, error) {
	u, err := store.SessionUser(ctx, s.db(), auth.HashToken(rawToken), s.SessionExpiry())
	if err != nil {
		return nil, wrapStore(err, "会话已失效", "会话冲突", "账号已停用")
	}
	return &auth.Principal{
		Kind: auth.KindUser, UserID: u.ID, Username: u.Username, DisplayName: u.DisplayName,
		Role: u.Role, CompetitionID: u.CompetitionID, ViaCookie: true,
	}, nil
}

// PrincipalFromBearer resolves an agent token to a principal.
func (s *Service) PrincipalFromBearer(ctx context.Context, rawToken string) (*auth.Principal, error) {
	a, err := store.AgentByTokenHash(ctx, s.db(), auth.HashAgentToken(rawToken))
	if err != nil {
		// Unknown or revoked token is an auth failure, never a 404: clients
		// act on 401 (drop credentials) but would retry a 404.
		return nil, Unauthorized("Agent 令牌无效或已撤销")
	}
	owner, err := store.UserByID(ctx, s.db(), a.OwnerUserID)
	if err != nil {
		return nil, Unauthorized("Agent 所属账号不存在")
	}
	if owner.DisabledAt != "" {
		return nil, Forbidden("Agent 所属账号已停用")
	}
	_ = store.TouchAgentSeen(ctx, s.db(), a.ID)
	return &auth.Principal{
		Kind: auth.KindAgent, UserID: owner.ID, Username: owner.Username, DisplayName: owner.DisplayName,
		Role: owner.Role, CompetitionID: a.CompetitionID, AgentID: a.ID, AgentName: a.Name,
	}, nil
}

// AgentInfo is an agent plus its recent sessions and unread inbox count.
type AgentInfo struct {
	store.Agent
	Sessions []store.AgentSession `json:"sessions"`
	Unread   int                  `json:"unread"`
}

func agentInfo(ctx context.Context, q store.Querier, a store.Agent) (AgentInfo, error) {
	sess, err := store.ListAgentSessions(ctx, q, a.ID)
	if err != nil {
		return AgentInfo{}, err
	}
	n, err := store.UnreadInboxCount(ctx, q, store.Recipient{Type: auth.KindAgent, UserID: a.OwnerUserID, AgentID: a.ID})
	if err != nil {
		return AgentInfo{}, err
	}
	return AgentInfo{Agent: a, Sessions: sess, Unread: n}, nil
}

// AgentInbox lets an agent's owner (or an admin) peek at what the agent was
// sent — strictly read-only, so a human can never clear the agent's unread
// state behind its back.
func (s *Service) AgentInbox(ctx context.Context, p auth.Principal, agentID int64, includeHandled bool, limit int) (*InboxPage, error) {
	if p.Kind != auth.KindUser {
		return nil, Forbidden("只有队员账号能查看 Agent 收件箱")
	}
	a, err := store.AgentByID(ctx, s.db(), agentID)
	if err != nil {
		return nil, wrapStore(err, "Agent 不存在", "冲突", "无权")
	}
	if a.OwnerUserID != p.UserID && !p.IsAdmin() {
		return nil, Forbidden("只能看自己的 Agent")
	}
	r := store.Recipient{Type: auth.KindAgent, UserID: a.OwnerUserID, AgentID: a.ID}
	items, err := store.ListInbox(ctx, s.db(), r, includeHandled, limit)
	if err != nil {
		return nil, err
	}
	unread, err := store.UnreadInboxCount(ctx, s.db(), r)
	if err != nil {
		return nil, err
	}
	return &InboxPage{Items: items, Unread: unread}, nil
}

// Me is the "who am I" payload for the web shell.
type Me struct {
	User        store.User         `json:"user"`
	Competition *store.Competition `json:"competition"`
	Agents      []AgentInfo        `json:"agents"`
	Unread      int                `json:"unread"`
}

// Me assembles the caller's identity, competition, agents and unread count.
func (s *Service) Me(ctx context.Context, p auth.Principal) (*Me, error) {
	u, err := store.UserByID(ctx, s.db(), p.UserID)
	if err != nil {
		return nil, wrapStore(err, "账号不存在", "冲突", "账号不存在")
	}
	m := &Me{User: *u, Agents: []AgentInfo{}}
	if u.CompetitionID != 0 {
		c, err := store.CompetitionByID(ctx, s.db(), u.CompetitionID)
		if err != nil {
			return nil, wrapStore(err, "比赛不存在", "冲突", "比赛不存在")
		}
		m.Competition = c
	}
	agents, err := store.ListAgentsByOwner(ctx, s.db(), u.ID)
	if err != nil {
		return nil, err
	}
	for _, a := range agents {
		info, err := agentInfo(ctx, s.db(), a)
		if err != nil {
			return nil, err
		}
		m.Agents = append(m.Agents, info)
	}
	m.Unread, err = store.UnreadInboxCount(ctx, s.db(), recipientOf(p))
	return m, err
}

// UpdateDisplayName changes the member's display name (unique per competition).
func (s *Service) UpdateDisplayName(ctx context.Context, p auth.Principal, raw string) (*store.User, error) {
	if p.Kind != auth.KindUser {
		return nil, Forbidden("Agent 不能修改昵称")
	}
	name, err := validate.DisplayName(raw)
	if err != nil {
		return nil, BadRequest(err.Error())
	}
	tx, err := s.st.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	u, err := store.UserByID(ctx, tx, p.UserID)
	if err != nil {
		return nil, wrapStore(err, "账号不存在", "冲突", "账号不存在")
	}
	taken, err := store.DisplayNameTaken(ctx, tx, u.CompetitionID, name, u.ID)
	if err != nil {
		return nil, err
	}
	if taken {
		return nil, Conflict("这个昵称已被队友使用")
	}
	if err := store.UpdateUserDisplayName(ctx, tx, u.ID, name); err != nil {
		return nil, err
	}
	u.DisplayName = name
	return u, tx.Commit()
}

// ChangePassword replaces the caller's password after verifying the current one.
func (s *Service) ChangePassword(ctx context.Context, p auth.Principal, current, next string) error {
	if p.Kind != auth.KindUser {
		return Forbidden("Agent 不能改密码")
	}
	next, err := validate.Password(next)
	if err != nil {
		return BadRequest(err.Error())
	}
	u, err := store.UserByID(ctx, s.db(), p.UserID)
	if err != nil {
		return wrapStore(err, "账号不存在", "冲突", "账号不存在")
	}
	if !auth.CheckPassword(u.PasswordHash, current) {
		return Forbidden("当前密码不正确")
	}
	hash, enc, err := s.hashAndSeal(next)
	if err != nil {
		return err
	}
	return store.UpdateUserPassword(ctx, s.db(), u.ID, hash, enc)
}

// ---------------------------------------------------------------- agents

// CreateAgent mints an agent for the caller; the raw token is returned once.
func (s *Service) CreateAgent(ctx context.Context, p auth.Principal, rawName string) (*store.Agent, string, error) {
	if p.Kind != auth.KindUser {
		return nil, "", Forbidden("只有队员账号能创建 Agent")
	}
	if p.CompetitionID == 0 {
		return nil, "", Forbidden("管理员不属于任何比赛，不能创建 Agent")
	}
	name, err := validate.AgentName(rawName)
	if err != nil {
		return nil, "", BadRequest(err.Error())
	}
	raw, hash, err := auth.NewAgentToken()
	if err != nil {
		return nil, "", err
	}
	a := &store.Agent{OwnerUserID: p.UserID, CompetitionID: p.CompetitionID, Name: name, TokenHash: hash}
	if err := store.CreateAgent(ctx, s.db(), a); err != nil {
		return nil, "", wrapStore(err, "Agent 不存在", "这个名字已有 Agent 在用", "无权")
	}
	return a, raw, nil
}

// ListMyAgents returns the caller's agents with their recent sessions.
func (s *Service) ListMyAgents(ctx context.Context, p auth.Principal) ([]AgentInfo, error) {
	if p.Kind != auth.KindUser {
		return nil, Forbidden("只有队员账号能查看 Agent 列表")
	}
	agents, err := store.ListAgentsByOwner(ctx, s.db(), p.UserID)
	if err != nil {
		return nil, err
	}
	out := make([]AgentInfo, 0, len(agents))
	for _, a := range agents {
		info, err := agentInfo(ctx, s.db(), a)
		if err != nil {
			return nil, err
		}
		out = append(out, info)
	}
	return out, nil
}

// RevokeAgent revokes an agent owned by the caller (admins may revoke any).
func (s *Service) RevokeAgent(ctx context.Context, p auth.Principal, agentID int64) error {
	if p.Kind != auth.KindUser {
		return Forbidden("Agent 不能撤销 Agent")
	}
	a, err := store.AgentByID(ctx, s.db(), agentID)
	if err != nil {
		return wrapStore(err, "Agent 不存在", "冲突", "Agent 不存在")
	}
	if a.OwnerUserID != p.UserID && !p.IsAdmin() {
		return Forbidden("只能撤销自己的 Agent")
	}
	return store.RevokeAgent(ctx, s.db(), agentID)
}

// AgentHeartbeat records a session heartbeat and returns server time and
// the agent's unread inbox count.
func (s *Service) AgentHeartbeat(ctx context.Context, p auth.Principal, clientID string, cursors map[string]int64) (time.Time, int, error) {
	if p.Kind != auth.KindAgent {
		return time.Time{}, 0, Forbidden("需要 Agent 令牌")
	}
	clientID, err := validate.ClientID(clientID)
	if err != nil {
		return time.Time{}, 0, BadRequest(err.Error())
	}
	if cursors == nil {
		cursors = map[string]int64{}
	}
	raw, _ := json.Marshal(cursors)
	tx, err := s.st.Begin(ctx)
	if err != nil {
		return time.Time{}, 0, err
	}
	defer tx.Rollback()
	if err := store.UpsertAgentSession(ctx, tx, p.AgentID, clientID, string(raw)); err != nil {
		return time.Time{}, 0, err
	}
	if err := store.TouchAgentSeen(ctx, tx, p.AgentID); err != nil {
		return time.Time{}, 0, err
	}
	n, err := store.UnreadInboxCount(ctx, tx, recipientOf(p))
	if err != nil {
		return time.Time{}, 0, err
	}
	return time.Now().UTC(), n, tx.Commit()
}

// recipientOf maps a principal to its inbox owner.
func recipientOf(p auth.Principal) store.Recipient {
	return store.Recipient{Type: p.Kind, UserID: p.UserID, AgentID: p.AgentID}
}
