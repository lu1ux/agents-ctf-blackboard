package service

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"agents-ctf-blackboard/internal/auth"
	"agents-ctf-blackboard/internal/hub"
	"agents-ctf-blackboard/internal/store"
	"agents-ctf-blackboard/internal/validate"
)

// CompInput creates a competition.
type CompInput struct {
	Name        string `json:"name"`
	Slug        string `json:"slug"`
	Description string `json:"description"`
	Capacity    int    `json:"capacity"`
}

// CompPatch edits a competition; Archived is tri-state (nil = keep).
type CompPatch struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Archived    *bool  `json:"archived"`
}

// RoomInput creates a room.
type RoomInput struct {
	Title          string `json:"title"`
	ChallengeLabel string `json:"challenge_label"`
	Description    string `json:"description"`
}

// RoomPatch edits a room; Archived is tri-state.
type RoomPatch struct {
	Title          string `json:"title"`
	ChallengeLabel string `json:"challenge_label"`
	Description    string `json:"description"`
	Archived       *bool  `json:"archived"`
}

// AccountCred is returned once when accounts are generated or reset.
type AccountCred struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
	Password string `json:"password"`
}

// AccountInfo is an account row for the admin table (no secrets).
// HasPassword tells the UI whether the password can be revealed (accounts
// created before the revealable copy existed have none until reset).
type AccountInfo struct {
	store.User
	AgentCount  int  `json:"agents_count"`
	HasPassword bool `json:"has_password"`
}

// MemberInfo is a member row for the competition home.
type MemberInfo struct {
	ID          int64  `json:"id"`
	DisplayName string `json:"display_name"`
	Online      bool   `json:"online"`
}

// CompHome is the member's landing view.
type CompHome struct {
	Competition   store.Competition    `json:"competition"`
	Rooms         []store.RoomSummary  `json:"rooms"`
	Members       []MemberInfo         `json:"members"`
	Agents        []store.Agent        `json:"agents"`
	Announcements []store.Announcement `json:"announcements"`
}

func requireAdmin(p auth.Principal) error {
	if !p.IsAdmin() {
		return Forbidden("需要管理员权限")
	}
	return nil
}

// ---------------------------------------------------------- competitions

// CreateCompetition creates a team space. Slug defaults to "c<id>".
func (s *Service) CreateCompetition(ctx context.Context, p auth.Principal, in CompInput) (*store.Competition, error) {
	if err := requireAdmin(p); err != nil {
		return nil, err
	}
	name, err := validate.CompetitionName(in.Name)
	if err != nil {
		return nil, BadRequest(err.Error())
	}
	desc, _ := validate.Description(in.Description)
	if err := validate.Capacity(in.Capacity); err != nil {
		return nil, BadRequest(err.Error())
	}
	slug := strings.TrimSpace(in.Slug)
	if slug != "" {
		if slug, err = validate.Slug(slug); err != nil {
			return nil, BadRequest(err.Error())
		}
		if exists, _ := store.SlugExists(ctx, s.db(), slug, 0); exists {
			return nil, Conflict("slug 已被使用")
		}
	}
	tx, err := s.st.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	c := &store.Competition{Name: name, Slug: slug, Description: desc, Capacity: in.Capacity, CreatedBy: p.UserID}
	if slug == "" {
		// Reserve with a unique placeholder, then rename to the stable "c<id>".
		c.Slug = "tmp-" + store.NewID()
	}
	if err := store.CreateCompetition(ctx, tx, c); err != nil {
		return nil, wrapStore(err, "比赛不存在", "slug 已被使用", "无权")
	}
	if slug == "" {
		c.Slug = "c" + strconv.FormatInt(c.ID, 10)
		if _, err := tx.ExecContext(ctx, "UPDATE competitions SET slug=? WHERE id=?", c.Slug, c.ID); err != nil {
			return nil, err
		}
	}
	return c, tx.Commit()
}

// UpdateCompetition edits name/description/archive flag.
func (s *Service) UpdateCompetition(ctx context.Context, p auth.Principal, id int64, patch CompPatch) (*store.Competition, error) {
	if err := requireAdmin(p); err != nil {
		return nil, err
	}
	tx, err := s.st.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	c, err := store.CompetitionByID(ctx, tx, id)
	if err != nil {
		return nil, wrapStore(err, "比赛不存在", "冲突", "无权")
	}
	if patch.Name != "" {
		if c.Name, err = validate.CompetitionName(patch.Name); err != nil {
			return nil, BadRequest(err.Error())
		}
	}
	if patch.Description != "" {
		if c.Description, err = validate.Description(patch.Description); err != nil {
			return nil, BadRequest(err.Error())
		}
	}
	if patch.Archived != nil {
		if *patch.Archived {
			c.ArchivedAt = store.Now()
		} else {
			c.ArchivedAt = ""
		}
	}
	if err := store.UpdateCompetition(ctx, tx, c); err != nil {
		return nil, err
	}
	return c, tx.Commit()
}

// ListCompetitions is the admin's index.
func (s *Service) ListCompetitions(ctx context.Context, p auth.Principal) ([]store.CompetitionWithCount, error) {
	if err := requireAdmin(p); err != nil {
		return nil, err
	}
	out, err := store.ListCompetitions(ctx, s.db())
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = []store.CompetitionWithCount{}
	}
	return out, nil
}

// CompetitionHome assembles rooms, members, agents and announcements for a
// member (or the admin) of the competition.
func (s *Service) CompetitionHome(ctx context.Context, p auth.Principal, id int64) (*CompHome, error) {
	c, err := store.CompetitionByID(ctx, s.db(), id)
	if err != nil {
		return nil, wrapStore(err, "比赛不存在", "冲突", "无权")
	}
	if !p.CanAccessCompetition(c.ID) {
		return nil, Forbidden("你不在这个比赛里")
	}
	rooms, err := store.ListRooms(ctx, s.db(), c.ID)
	if err != nil {
		return nil, err
	}
	members, err := store.ListHumanMembers(ctx, s.db(), c.ID)
	if err != nil {
		return nil, err
	}
	agents, err := store.ListActiveAgents(ctx, s.db(), c.ID)
	if err != nil {
		return nil, err
	}
	anns, err := store.ListAnnouncements(ctx, s.db(), c.ID, 20)
	if err != nil {
		return nil, err
	}
	online := s.hub.OnlinePrincipals()
	home := &CompHome{Competition: *c, Rooms: rooms, Agents: agents, Announcements: anns, Members: []MemberInfo{}}
	for _, u := range members {
		home.Members = append(home.Members, MemberInfo{ID: u.ID, DisplayName: u.DisplayName, Online: online["u:"+strconv.FormatInt(u.ID, 10)]})
	}
	return home, nil
}

// ---------------------------------------------------------- accounts

// GenerateAccounts mints n member accounts ("<slug>-NN" / random password),
// bounded by the competition's capacity. Passwords are returned exactly once.
func (s *Service) GenerateAccounts(ctx context.Context, p auth.Principal, compID int64, n int) ([]AccountCred, error) {
	if err := requireAdmin(p); err != nil {
		return nil, err
	}
	if err := validate.AccountCount(n); err != nil {
		return nil, BadRequest(err.Error())
	}
	c, err := store.CompetitionByID(ctx, s.db(), compID)
	if err != nil {
		return nil, wrapStore(err, "比赛不存在", "冲突", "无权")
	}
	if c.ArchivedAt != "" {
		return nil, BadRequest("比赛已归档，不能生成账号")
	}

	// bcrypt is CPU-bound: hash all passwords in parallel before taking the
	// write lock so the transaction stays short.
	pwds := make([]string, n)
	hashes := make([]string, n)
	encs := make([]string, n)
	errs := make([]error, n)
	sem := make(chan struct{}, runtime.GOMAXPROCS(0))
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			pw, err := auth.RandomPassword(16)
			if err != nil {
				errs[i] = err
				return
			}
			h, err := auth.HashPassword(pw)
			if err != nil {
				errs[i] = err
				return
			}
			pwds[i], hashes[i], encs[i] = pw, h, s.seal(pw)
		}(i)
	}
	wg.Wait()
	for _, e := range errs {
		if e != nil {
			return nil, e
		}
	}

	tx, err := s.st.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	existing, err := store.ListUsersByCompetition(ctx, tx, compID)
	if err != nil {
		return nil, err
	}
	if len(existing)+n > c.Capacity {
		return nil, BadRequest(fmt.Sprintf("超出容量：已有 %d 个账号，容量 %d，最多还能生成 %d 个",
			len(existing), c.Capacity, maxInt(0, c.Capacity-len(existing))))
	}
	next := nextAccountSeq(existing, c.Slug)
	out := make([]AccountCred, 0, n)
	for i := 0; i < n; i++ {
		u := &store.User{
			Username:      fmt.Sprintf("%s-%02d", c.Slug, next+i),
			PasswordHash:  hashes[i],
			PasswordEnc:   encs[i],
			Role:          "member",
			CompetitionID: c.ID,
			DisplayName:   fmt.Sprintf("%s-%02d", c.Slug, next+i),
		}
		if err := store.CreateUser(ctx, tx, u); err != nil {
			return nil, wrapStore(err, "账号不存在", "用户名冲突，请重试", "无权")
		}
		out = append(out, AccountCred{ID: u.ID, Username: u.Username, Password: pwds[i]})
	}
	return out, tx.Commit()
}

func nextAccountSeq(users []store.User, slug string) int {
	next := 1
	prefix := slug + "-"
	for _, u := range users {
		if !strings.HasPrefix(u.Username, prefix) {
			continue
		}
		if n, err := strconv.Atoi(strings.TrimPrefix(u.Username, prefix)); err == nil && n >= next {
			next = n + 1
		}
	}
	return next
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// ListAccounts returns every account of a competition with agent counts.
func (s *Service) ListAccounts(ctx context.Context, p auth.Principal, compID int64) ([]AccountInfo, error) {
	if err := requireAdmin(p); err != nil {
		return nil, err
	}
	if _, err := store.CompetitionByID(ctx, s.db(), compID); err != nil {
		return nil, wrapStore(err, "比赛不存在", "冲突", "无权")
	}
	users, err := store.ListUsersByCompetition(ctx, s.db(), compID)
	if err != nil {
		return nil, err
	}
	out := make([]AccountInfo, 0, len(users))
	for _, u := range users {
		agents, err := store.ListAgentsByOwner(ctx, s.db(), u.ID)
		if err != nil {
			return nil, err
		}
		out = append(out, AccountInfo{User: u, AgentCount: len(agents), HasPassword: u.PasswordEnc != ""})
	}
	return out, nil
}

// ResetPassword issues a new random password for a member account.
func (s *Service) ResetPassword(ctx context.Context, p auth.Principal, userID int64) (*AccountCred, error) {
	if err := requireAdmin(p); err != nil {
		return nil, err
	}
	u, err := store.UserByID(ctx, s.db(), userID)
	if err != nil {
		return nil, wrapStore(err, "账号不存在", "冲突", "无权")
	}
	if u.Role == "admin" {
		return nil, Forbidden("不能在这里重置管理员密码")
	}
	pw, err := auth.RandomPassword(16)
	if err != nil {
		return nil, err
	}
	hash, enc, err := s.hashAndSeal(pw)
	if err != nil {
		return nil, err
	}
	if err := store.UpdateUserPassword(ctx, s.db(), u.ID, hash, enc); err != nil {
		return nil, err
	}
	s.log.Warn("admin reset account password", "admin", p.Username, "target", u.Username)
	return &AccountCred{ID: u.ID, Username: u.Username, Password: pw}, nil
}

// SetPassword lets the admin choose a specific password for a member account.
func (s *Service) SetPassword(ctx context.Context, p auth.Principal, userID int64, raw string) (*AccountCred, error) {
	if err := requireAdmin(p); err != nil {
		return nil, err
	}
	pw, err := validate.Password(raw)
	if err != nil {
		return nil, BadRequest(err.Error())
	}
	u, err := store.UserByID(ctx, s.db(), userID)
	if err != nil {
		return nil, wrapStore(err, "账号不存在", "冲突", "无权")
	}
	if u.Role == "admin" {
		return nil, Forbidden("不能在这里修改管理员密码")
	}
	hash, enc, err := s.hashAndSeal(pw)
	if err != nil {
		return nil, err
	}
	if err := store.UpdateUserPassword(ctx, s.db(), u.ID, hash, enc); err != nil {
		return nil, err
	}
	s.log.Warn("admin set account password", "admin", p.Username, "target", u.Username)
	return &AccountCred{ID: u.ID, Username: u.Username, Password: pw}, nil
}

// RevealPassword returns a member account's current password to the admin.
// Every reveal is logged. Accounts without a revealable copy (created before
// this feature) return has_password=false instead of an error.
func (s *Service) RevealPassword(ctx context.Context, p auth.Principal, userID int64) (*AccountCred, error) {
	if err := requireAdmin(p); err != nil {
		return nil, err
	}
	u, err := store.UserByID(ctx, s.db(), userID)
	if err != nil {
		return nil, wrapStore(err, "账号不存在", "冲突", "无权")
	}
	if u.Role == "admin" {
		return nil, Forbidden("不能查看管理员密码")
	}
	if u.PasswordEnc == "" {
		return &AccountCred{ID: u.ID, Username: u.Username}, nil
	}
	pw, err := s.box.Open(u.PasswordEnc)
	if err != nil {
		s.log.Error("password reveal failed (key mismatch?)", "target", u.Username)
		return nil, Conflict("密码副本无法解密（密钥文件可能已更换），请重置密码")
	}
	s.log.Warn("admin revealed account password", "admin", p.Username, "target", u.Username)
	return &AccountCred{ID: u.ID, Username: u.Username, Password: pw}, nil
}

// SetDisabled enables or disables a member account; disabling also kills
// its sessions and every agent it owns stops working (owner disabled).
func (s *Service) SetDisabled(ctx context.Context, p auth.Principal, userID int64, disabled bool) (*store.User, error) {
	if err := requireAdmin(p); err != nil {
		return nil, err
	}
	if p.UserID == userID {
		return nil, BadRequest("不能停用自己的管理员账号")
	}
	u, err := store.UserByID(ctx, s.db(), userID)
	if err != nil {
		return nil, wrapStore(err, "账号不存在", "冲突", "无权")
	}
	if u.Role == "admin" {
		return nil, Forbidden("不能停用管理员")
	}
	at := ""
	if disabled {
		at = store.Now()
	}
	if err := store.SetUserDisabled(ctx, s.db(), u.ID, at); err != nil {
		return nil, err
	}
	u.DisabledAt = at
	return u, nil
}

// ---------------------------------------------------------- rooms

// CreateRoom adds a challenge room (admin only).
func (s *Service) CreateRoom(ctx context.Context, p auth.Principal, compID int64, in RoomInput) (*store.Room, error) {
	if err := requireAdmin(p); err != nil {
		return nil, err
	}
	c, err := store.CompetitionByID(ctx, s.db(), compID)
	if err != nil {
		return nil, wrapStore(err, "比赛不存在", "冲突", "无权")
	}
	if c.ArchivedAt != "" {
		return nil, BadRequest("比赛已归档，不能新建房间")
	}
	title, err := validate.RoomTitle(in.Title)
	if err != nil {
		return nil, BadRequest(err.Error())
	}
	label, _ := validate.ChallengeLabel(in.ChallengeLabel)
	desc, _ := validate.Description(in.Description)
	r := &store.Room{CompetitionID: c.ID, Title: title, ChallengeLabel: label, Description: desc, CreatedBy: p.UserID}
	if err := store.CreateRoom(ctx, s.db(), r); err != nil {
		return nil, err
	}
	return r, nil
}

// UpdateRoom edits a room.
func (s *Service) UpdateRoom(ctx context.Context, p auth.Principal, roomID int64, patch RoomPatch) (*store.Room, error) {
	if err := requireAdmin(p); err != nil {
		return nil, err
	}
	tx, err := s.st.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	r, err := store.RoomByID(ctx, tx, roomID)
	if err != nil {
		return nil, wrapStore(err, "房间不存在", "冲突", "无权")
	}
	if patch.Title != "" {
		if r.Title, err = validate.RoomTitle(patch.Title); err != nil {
			return nil, BadRequest(err.Error())
		}
	}
	if patch.ChallengeLabel != "" {
		if r.ChallengeLabel, err = validate.ChallengeLabel(patch.ChallengeLabel); err != nil {
			return nil, BadRequest(err.Error())
		}
	}
	if patch.Description != "" {
		if r.Description, err = validate.Description(patch.Description); err != nil {
			return nil, BadRequest(err.Error())
		}
	}
	if patch.Archived != nil {
		if *patch.Archived {
			r.ArchivedAt = store.Now()
		} else {
			r.ArchivedAt = ""
		}
	}
	if err := store.UpdateRoom(ctx, tx, r, patch.Archived); err != nil {
		return nil, err
	}
	return r, tx.Commit()
}

// ---------------------------------------------------------- announcements

// PostAnnouncement publishes a competition-wide notice: one inbox row per
// human member, then a personal wake to each online member.
func (s *Service) PostAnnouncement(ctx context.Context, p auth.Principal, compID int64, raw string) (*store.Announcement, error) {
	if err := requireAdmin(p); err != nil {
		return nil, err
	}
	body, err := validate.Announcement(raw)
	if err != nil {
		return nil, BadRequest(err.Error())
	}
	tx, err := s.st.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := store.CompetitionByID(ctx, tx, compID); err != nil {
		return nil, wrapStore(err, "比赛不存在", "冲突", "无权")
	}
	a := &store.Announcement{CompetitionID: compID, AuthorID: p.UserID, Body: body}
	if err := store.CreateAnnouncement(ctx, tx, a); err != nil {
		return nil, err
	}
	members, err := store.ListHumanMembers(ctx, tx, compID)
	if err != nil {
		return nil, err
	}
	now := store.Now()
	for _, u := range members {
		if err := store.UpsertInbox(ctx, tx, store.Recipient{Type: auth.KindUser, UserID: u.ID}, 0, 0, 0, a.ID, "announcement", now); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	data, _ := json.Marshal(map[string]any{"announcement": a})
	for _, u := range members {
		s.hub.PublishPrincipal("u:"+strconv.FormatInt(u.ID, 10), hub.Event{Type: "announcement", Data: data})
	}
	return a, nil
}
