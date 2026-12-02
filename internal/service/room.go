package service

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"

	"agents-ctf-blackboard/internal/auth"
	"agents-ctf-blackboard/internal/store"
	"agents-ctf-blackboard/internal/validate"
)

// ---------------------------------------------------------- reads

// Participant is a member or agent visible in a room.
type Participant struct {
	Type            string `json:"type"`
	ID              int64  `json:"id"`
	Key             string `json:"key"`
	Label           string `json:"label"`
	Online          bool   `json:"online"`
	LastSeenAt      string `json:"last_seen_at,omitempty"`
	LastHeartbeatAt string `json:"last_heartbeat_at,omitempty"`
	LastSubstantive string `json:"last_substantive_at,omitempty"`
	HasCard         bool   `json:"has_card"`
	Status          string `json:"status,omitempty"`
}

// Snapshot is the full room state at one seq. Clients replay events after
// Seq to stay current.
type Snapshot struct {
	Room             store.Room            `json:"room"`
	Seq              int64                 `json:"seq"`
	Entries          []store.Entry         `json:"entries"`
	EntriesLimit     int                   `json:"entries_limit"`
	EntriesTotal     int                   `json:"entries_total"`
	Outline          []store.ThreadOutline `json:"outline"`
	OutlineTotal     int                   `json:"outline_total"`
	OutlineTruncated bool                  `json:"outline_truncated"`
	Cards            []store.WorkCard      `json:"cards"`
	Help             []store.Entry         `json:"help"`
	Artifacts        []store.Artifact      `json:"artifacts"`
	Participants     []Participant         `json:"participants"`
	Announcements    []store.Announcement  `json:"announcements"`
	You              PrincipalView         `json:"you"`
	ServerTime       string                `json:"server_time"`
}

// PrincipalView is the safe subset of the principal for the frontend.
type PrincipalView struct {
	Kind        string `json:"kind"`
	UserID      int64  `json:"user_id"`
	DisplayName string `json:"display_name"`
	AgentID     int64  `json:"agent_id"`
	AgentName   string `json:"agent_name"`
	Label       string `json:"label"`
	IsAdmin     bool   `json:"is_admin"`
}

func viewOf(p auth.Principal) PrincipalView {
	return PrincipalView{Kind: p.Kind, UserID: p.UserID, DisplayName: p.DisplayName, AgentID: p.AgentID,
		AgentName: p.AgentName, Label: p.Label(), IsAdmin: p.IsAdmin()}
}

// DefaultSnapshotEntries is how many recent entries a snapshot carries; older
// threads are summarized in Outline so a client can fetch selectively.
const DefaultSnapshotEntries = 50
const MaxSnapshotEntries = 500
const maxOutline = 200

// RoomSnapshot assembles everything a client needs to render a room. The
// newest entriesLimit entries are returned in full; threads older than that
// window are summarized in Outline (fetch with GetEntryThread).
func (s *Service) RoomSnapshot(ctx context.Context, p auth.Principal, roomID, entriesLimit int64) (*Snapshot, error) {
	room, err := store.RoomByID(ctx, s.db(), roomID)
	if err != nil {
		return nil, wrapStore(err, "房间不存在", "冲突", "无权")
	}
	if !p.CanAccessCompetition(room.CompetitionID) {
		return nil, Forbidden("你不在这个比赛里")
	}
	if entriesLimit <= 0 {
		entriesLimit = DefaultSnapshotEntries
	}
	if entriesLimit > MaxSnapshotEntries {
		entriesLimit = MaxSnapshotEntries
	}
	entries, err := store.ListEntries(ctx, s.db(), roomID, int(entriesLimit))
	if err != nil {
		return nil, err
	}
	total, err := store.CountEntries(ctx, s.db(), roomID)
	if err != nil {
		return nil, err
	}
	outline := []store.ThreadOutline{}
	outlineTotal, truncated := 0, false
	if int64(len(entries)) == entriesLimit && len(entries) > 0 {
		beforeID := entries[0].ID
		// Roots strictly older than the window; replies to them that fall
		// inside the window are counted but the thread itself is "old".
		all, err := store.ListEntryOutlines(ctx, s.db(), roomID, beforeID)
		if err != nil {
			return nil, err
		}
		outlineTotal = len(all)
		if len(all) > maxOutline {
			// Keep the newest threads in the outline; the rest are reachable
			// only with a larger entries_limit.
			all = all[len(all)-maxOutline:]
			truncated = true
		}
		outline = all
	}
	cards, err := store.ListCards(ctx, s.db(), roomID)
	if err != nil {
		return nil, err
	}
	help, err := store.ListOpenHelp(ctx, s.db(), roomID)
	if err != nil {
		return nil, err
	}
	arts, err := store.ListArtifacts(ctx, s.db(), roomID)
	if err != nil {
		return nil, err
	}
	anns, err := store.ListAnnouncements(ctx, s.db(), room.CompetitionID, 10)
	if err != nil {
		return nil, err
	}
	members, err := store.ListHumanMembers(ctx, s.db(), room.CompetitionID)
	if err != nil {
		return nil, err
	}
	agents, err := store.ListActiveAgents(ctx, s.db(), room.CompetitionID)
	if err != nil {
		return nil, err
	}
	online := s.hub.OnlinePrincipals()

	cardByKey := map[string]*store.WorkCard{}
	for i := range cards {
		c := &cards[i]
		cardByKey[participantKey(c.OwnerType, c.OwnerUserID, c.OwnerAgentID)] = c
	}
	parts := make([]Participant, 0, len(members)+len(agents))
	for _, u := range members {
		parts = append(parts, participantRow("user", u.ID, u.ID, u.DisplayName, "u:"+strconv.FormatInt(u.ID, 10), online, cardByKey))
	}
	for _, a := range agents {
		owner, _ := store.UserByID(ctx, s.db(), a.OwnerUserID)
		label := owner.DisplayName + "/" + a.Name
		pr := participantRow("agent", a.ID, a.OwnerUserID, label, "a:"+strconv.FormatInt(a.ID, 10), online, cardByKey)
		pr.LastSeenAt = a.LastSeenAt
		parts = append(parts, pr)
	}
	return &Snapshot{
		Room: *room, Seq: room.LastSeq, Entries: entries, EntriesLimit: int(entriesLimit), EntriesTotal: total,
		Outline: outline, OutlineTotal: outlineTotal, OutlineTruncated: truncated,
		Cards: cards, Help: help, Artifacts: arts,
		Participants: parts, Announcements: anns, You: viewOf(p), ServerTime: store.Now(),
	}, nil
}

// EntryThreadResult is one thread: the root entry plus every reply.
type EntryThreadResult struct {
	Thread []store.Entry `json:"thread"`
	RootID int64         `json:"root_id"`
}

// GetEntryThread returns the whole thread containing entryID.
func (s *Service) GetEntryThread(ctx context.Context, p auth.Principal, roomID, entryID int64) (*EntryThreadResult, error) {
	if _, err := s.AuthorizeRoom(ctx, p, roomID); err != nil {
		return nil, err
	}
	e, err := store.EntryByID(ctx, s.db(), entryID)
	if err != nil || e.RoomID != roomID {
		return nil, NotFound("记录不存在")
	}
	thread, err := store.EntryThread(ctx, s.db(), roomID, e.RootID)
	if err != nil {
		return nil, wrapStore(err, "记录不存在", "冲突", "无权")
	}
	return &EntryThreadResult{Thread: thread, RootID: e.RootID}, nil
}

// CardHistory lists every recorded version of a work card, oldest first.
func (s *Service) CardHistory(ctx context.Context, p auth.Principal, roomID, cardID int64) ([]store.CardVersion, error) {
	if _, err := s.AuthorizeRoom(ctx, p, roomID); err != nil {
		return nil, err
	}
	versions, err := store.CardHistory(ctx, s.db(), roomID, cardID)
	if err != nil {
		return nil, err
	}
	if len(versions) == 0 {
		return nil, NotFound("没有这个卡片的记录")
	}
	return versions, nil
}

func participantKey(t string, uid, aid int64) string {
	return t + ":" + strconv.FormatInt(uid, 10) + ":" + strconv.FormatInt(aid, 10)
}

func participantRow(t string, id, ownerUserID int64, label, onlineKey string, online map[string]bool, cards map[string]*store.WorkCard) Participant {
	pr := Participant{Type: t, ID: id, Key: onlineKey, Label: label, Online: online[onlineKey]}
	key := participantKey("user", id, 0)
	if t == "agent" {
		key = participantKey("agent", ownerUserID, id)
	}
	if c, ok := cards[key]; ok {
		pr.HasCard, pr.Status = true, c.Status
		pr.LastHeartbeatAt, pr.LastSubstantive = c.LastHeartbeatAt, c.LastSubstantiveAt
	}
	return pr
}

// ListEvents returns events after a cursor.
func (s *Service) ListEvents(ctx context.Context, p auth.Principal, roomID, after int64, limit int) ([]store.Event, int64, error) {
	room, err := store.RoomByID(ctx, s.db(), roomID)
	if err != nil {
		return nil, 0, wrapStore(err, "房间不存在", "冲突", "无权")
	}
	if !p.CanAccessCompetition(room.CompetitionID) {
		return nil, 0, Forbidden("你不在这个比赛里")
	}
	if after < 0 {
		after = 0
	}
	return store.ListEvents(ctx, s.db(), roomID, after, limit)
}

// ---------------------------------------------------------- work cards

// CardInput upserts the caller's work card.
type CardInput struct {
	Version        *int64   `json:"version"`
	Status         string   `json:"status"`
	Materials      []string `json:"materials"`
	Question       string   `json:"question"`
	ExpectedOutput string   `json:"expected_output"`
	ProgressNote   string   `json:"progress_note"`
	Substantive    bool     `json:"substantive"`
	// RequestHelp: when status is blocked, also file a help_request in the
	// same transaction (body = question + first line of progress_note,
	// artifact_refs = materials) so "I'm stuck" is one call, not two.
	RequestHelp bool `json:"request_help"`
}

// OverlapHints are advisory: other cards sharing materials or a similar
// question, plus artifacts the card seems to reference. Phase 5 fills them.
type OverlapHints struct {
	Cards     []CardHint     `json:"cards"`
	Artifacts []ArtifactHint `json:"artifacts"`
}

// CardHint points at a possibly overlapping card.
type CardHint struct {
	Card   store.WorkCard `json:"card"`
	Reason string         `json:"reason"`
	Score  float64        `json:"score,omitempty"`
	Shared []string       `json:"shared,omitempty"`
}

// ArtifactHint points at an artifact the card may want to reuse.
type ArtifactHint struct {
	Artifact store.Artifact `json:"artifact"`
	Reason   string         `json:"reason"`
}

func conflictWith(msg string, details any) *APIError {
	e := Conflict(msg)
	e.Details = details
	return e
}

// CardResult is the upsert response. LastSeq lets an agent that has been
// heads-down notice that the room moved on without it (compare with the
// seq of the last snapshot it read).
type CardResult struct {
	Card        store.WorkCard `json:"card"`
	Overlap     OverlapHints   `json:"overlap"`
	LastSeq     int64          `json:"last_seq"`
	HelpEntryID int64          `json:"help_entry_id,omitempty"`
	HelpEntry   *store.Entry   `json:"help_entry,omitempty"`
	helpDels    []Delivery
}

// UpsertWorkCard creates or updates the caller's card. On update the request
// must carry the version the client last saw; a stale version returns 409
// with the current card so the client can merge.
func (s *Service) UpsertWorkCard(ctx context.Context, p auth.Principal, roomID int64, in CardInput) (*CardResult, error) {
	status := in.Status
	if status == "" {
		status = "active"
	}
	var err error
	if status, err = validate.CardStatus(status); err != nil {
		return nil, BadRequest(err.Error())
	}
	materials, err := validate.Materials(in.Materials)
	if err != nil {
		return nil, BadRequest(err.Error())
	}
	question, err := validate.CardQuestion(in.Question)
	if err != nil {
		return nil, BadRequest(err.Error())
	}
	expected, err := validate.CardExpectedOutput(in.ExpectedOutput)
	if err != nil {
		return nil, BadRequest(err.Error())
	}
	progress, err := validate.CardProgressNote(in.ProgressNote)
	if err != nil {
		return nil, BadRequest(err.Error())
	}
	if question == "" && expected == "" && len(materials) == 0 && progress == "" {
		return nil, BadRequest("工作卡至少要有材料、问题、预计产出或进度中的一项")
	}

	a := actorOf(p)
	tx, room, err := s.beginRoomTx(ctx, p, roomID)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	existing, err := store.CardByOwner(ctx, tx, roomID, a)
	creating := errors.Is(err, store.ErrNotFound)
	if err != nil && !creating {
		return nil, err
	}
	var card *store.WorkCard
	if creating {
		card = &store.WorkCard{RoomID: roomID, OwnerType: a.Type, OwnerUserID: a.UserID, OwnerAgentID: a.AgentID,
			Status: status, Materials: materials, Question: question, ExpectedOutput: expected, ProgressNote: progress}
		if err := store.InsertCard(ctx, tx, card); err != nil {
			return nil, wrapStore(err, "工作卡不存在", "工作卡冲突", "无权")
		}
	} else {
		if in.Version == nil {
			return nil, conflictWith("工作卡已存在，更新时必须带 version", map[string]any{"card": existing, "last_seq": room.LastSeq})
		}
		if *in.Version != existing.Version {
			return nil, conflictWith("工作卡已被更新，请基于当前版本重试", map[string]any{"card": existing, "last_seq": room.LastSeq})
		}
		existing.Status, existing.Materials, existing.Question, existing.ExpectedOutput, existing.ProgressNote = status, materials, question, expected, progress
		if in.Substantive {
			existing.LastSubstantiveAt = store.Now()
		}
		if err := store.UpdateCard(ctx, tx, existing, *in.Version); err != nil {
			if errors.Is(err, store.ErrVersionConflict) {
				cur, _ := store.CardByOwner(ctx, tx, roomID, a)
				return nil, conflictWith("工作卡已被更新，请基于当前版本重试", map[string]any{"card": cur, "last_seq": room.LastSeq})
			}
			return nil, err
		}
		card = existing
	}
	card, err = store.CardByOwner(ctx, tx, roomID, a)
	if err != nil {
		return nil, err
	}
	ev, err := emit(ctx, tx, roomID, "card.upsert", a, map[string]any{"card": card})
	if err != nil {
		return nil, err
	}
	result := &CardResult{Card: *card, LastSeq: ev.Seq}

	// Optional one-call help request for blocked cards.
	if in.RequestHelp && status == "blocked" {
		self := store.Recipient{Type: a.Type, UserID: a.UserID, AgentID: a.AgentID}
		help, dels, err := s.fileHelpLocked(ctx, tx, room, a, card, self)
		if err != nil {
			return nil, err
		}
		result.HelpEntryID, result.HelpEntry = help.ID, help
		result.helpDels = dels
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	s.fanoutRoom(ev)
	for _, d := range result.helpDels {
		s.wake(d.R, roomID, ev.Seq, d.Kind, result.HelpEntryID)
	}
	hints := s.overlapHints(ctx, roomID, card)
	result.Overlap = *hints
	return result, nil
}

// fileHelpLocked inserts a help_request derived from a blocked card. Must
// run inside the card's transaction; returns the entry and its deliveries
// so the caller can wake recipients after commit.
func (s *Service) fileHelpLocked(ctx context.Context, tx *sql.Tx, room *store.Room, a store.Actor, card *store.WorkCard, self store.Recipient) (*store.Entry, []Delivery, error) {
	body := "【受阻】" + card.Question
	if first := strings.SplitN(card.ProgressNote, "\n", 2)[0]; first != "" {
		body += "\n" + first
	}
	body += "\n（来自 " + card.OwnerLabel + " 的工作卡）"
	help := &store.Entry{RoomID: card.RoomID, AuthorType: a.Type, AuthorUserID: a.UserID, AuthorAgentID: a.AgentID,
		Kind: "help_request", Body: body, ArtifactRefs: card.Materials, RequestID: "help-" + store.NewID()}
	if err := store.InsertEntry(ctx, tx, help); err != nil {
		return nil, nil, err
	}
	help, err := store.EntryByID(ctx, tx, help.ID)
	if err != nil {
		return nil, nil, err
	}
	dels := []Delivery{}
	for _, r := range s.helpAudience(ctx, tx, room, dels, self) {
		dels = addDelivery(dels, r, "help_request", self)
	}
	now := store.Now()
	for _, d := range dels {
		if err := store.UpsertInbox(ctx, tx, d.R, card.RoomID, help.ID, help.RootID, 0, d.Kind, now); err != nil {
			return nil, nil, err
		}
	}
	if _, err := emit(ctx, tx, card.RoomID, "entry", a, map[string]any{"entry": help}); err != nil {
		return nil, nil, err
	}
	return help, dels, nil
}

// HeartbeatCard touches the caller's card without producing an event.
func (s *Service) HeartbeatCard(ctx context.Context, p auth.Principal, roomID int64, note *string) (*store.WorkCard, error) {
	var np *string
	if note != nil {
		v, err := validate.CardProgressNote(*note)
		if err != nil {
			return nil, BadRequest(err.Error())
		}
		np = &v
	}
	a := actorOf(p)
	tx, _, err := s.beginRoomTx(ctx, p, roomID)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	card, err := store.CardByOwner(ctx, tx, roomID, a)
	if err != nil {
		return nil, wrapStore(err, "还没有工作卡，先登记一张", "冲突", "无权")
	}
	if err := store.HeartbeatCard(ctx, tx, card.ID, np); err != nil {
		return nil, err
	}
	card, err = store.CardByOwner(ctx, tx, roomID, a)
	if err != nil {
		return nil, err
	}
	return card, tx.Commit()
}

// ---------------------------------------------------------- entries

// EntryInput publishes a record to the room.
type EntryInput struct {
	RequestID    string   `json:"request_id"`
	Kind         string   `json:"kind"`
	Body         string   `json:"body"`
	ParentID     *int64   `json:"parent_id"`
	ArtifactRefs []string `json:"artifact_refs"`
	Claim        string   `json:"claim"`
}

// PublishEntryResult reports what happened, including who was notified.
type PublishEntryResult struct {
	Entry              store.Entry    `json:"entry"`
	DeliveredTo        []DeliveryInfo `json:"delivered_to"`
	UnresolvedMentions []string       `json:"unresolved_mentions"`
	Replayed           bool           `json:"replayed"`
	LastSeq            int64          `json:"last_seq"`
}

// PublishEntry appends an entry (idempotent on request_id), delivers inbox
// items per the rules, appends the room event, and wakes recipients.
func (s *Service) PublishEntry(ctx context.Context, p auth.Principal, roomID int64, in EntryInput) (*PublishEntryResult, error) {
	requestID, err := validate.RequestID(in.RequestID)
	if err != nil {
		return nil, BadRequest(err.Error())
	}
	kind, err := validate.EntryKind(in.Kind)
	if err != nil {
		return nil, BadRequest(err.Error())
	}
	body, err := validate.EntryBody(in.Body)
	if err != nil {
		return nil, BadRequest(err.Error())
	}
	refs, err := validate.ArtifactRefs(in.ArtifactRefs)
	if err != nil {
		return nil, BadRequest(err.Error())
	}
	claim, err := validate.Claim(in.Claim)
	if err != nil {
		return nil, BadRequest(err.Error())
	}
	if kind == "review" && in.ParentID == nil {
		return nil, BadRequest("复核必须针对某条记录（需要 parent_id）")
	}
	if claim != "" && kind != "review" {
		return nil, BadRequest("只有复核可以带 claim")
	}

	a := actorOf(p)
	tx, room, err := s.beginRoomTx(ctx, p, roomID)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	if prior, err := store.EntryByRequestID(ctx, tx, roomID, a, requestID); err == nil {
		return &PublishEntryResult{Entry: *prior, DeliveredTo: []DeliveryInfo{}, UnresolvedMentions: []string{}, Replayed: true, LastSeq: room.LastSeq}, tx.Commit()
	} else if !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}

	var parent *store.Entry
	if in.ParentID != nil {
		parent, err = store.EntryByID(ctx, tx, *in.ParentID)
		if err != nil || parent.RoomID != roomID {
			return nil, NotFound("回复的记录不存在")
		}
	}

	e := &store.Entry{RoomID: roomID, AuthorType: a.Type, AuthorUserID: a.UserID, AuthorAgentID: a.AgentID,
		Kind: kind, ParentID: deref(in.ParentID), Body: body, ArtifactRefs: refs, Claim: claim, RequestID: requestID}
	if err := store.InsertEntry(ctx, tx, e); err != nil {
		if errors.Is(err, store.ErrDuplicateRequest) {
			prior, _ := store.EntryByRequestID(ctx, tx, roomID, a, requestID)
			return &PublishEntryResult{Entry: *prior, DeliveredTo: []DeliveryInfo{}, UnresolvedMentions: []string{}, Replayed: true, LastSeq: room.LastSeq}, tx.Commit()
		}
		return nil, err
	}
	e, err = store.EntryByID(ctx, tx, e.ID)
	if err != nil {
		return nil, err
	}

	self := authorRecipient(e)
	dels := deliveriesForEntry(e, parent, self)
	unresolved := []string{}
	mentions := s.resolveMentions(ctx, tx, room, e.Body)
	for _, r := range mentions.Recipients {
		dels = addDelivery(dels, r, "mention", self)
	}
	if len(mentions.Unresolved) > 0 {
		unresolved = mentions.Unresolved
	}
	if kind == "help_request" {
		for _, r := range s.helpAudience(ctx, tx, room, dels, self) {
			dels = addDelivery(dels, r, "help_request", self)
		}
	}

	now := store.Now()
	for _, d := range dels {
		if err := store.UpsertInbox(ctx, tx, d.R, roomID, e.ID, e.RootID, 0, d.Kind, now); err != nil {
			return nil, err
		}
	}
	ev, err := emit(ctx, tx, roomID, "entry", a, map[string]any{"entry": e})
	if err != nil {
		return nil, err
	}
	infos := describe(ctx, tx, dels)
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	s.fanoutRoom(ev)
	for _, d := range dels {
		s.wake(d.R, roomID, ev.Seq, d.Kind, e.ID)
	}
	if len(unresolved) == 0 {
		unresolved = []string{}
	}
	return &PublishEntryResult{Entry: *e, DeliveredTo: infos, UnresolvedMentions: unresolved, LastSeq: ev.Seq}, nil
}

// ClaimHelp marks a help request as handled by the caller.
func (s *Service) ClaimHelp(ctx context.Context, p auth.Principal, roomID, entryID int64, requestID string) (*store.Entry, int64, error) {
	if _, err := validate.RequestID(requestID); err != nil {
		return nil, 0, BadRequest(err.Error())
	}
	a := actorOf(p)
	tx, room, err := s.beginRoomTx(ctx, p, roomID)
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback()
	e, err := store.EntryByID(ctx, tx, entryID)
	if err != nil || e.RoomID != roomID {
		return nil, 0, NotFound("求助不存在")
	}
	if e.Kind != "help_request" {
		return nil, 0, BadRequest("只能认领求助")
	}
	if e.ClaimedAt != "" {
		if e.ClaimedByType == a.Type && e.ClaimedByUserID == a.UserID && e.ClaimedByAgentID == a.AgentID {
			return e, room.LastSeq, tx.Commit() // idempotent re-claim by the same actor
		}
		return nil, 0, Conflict("这个求助已被认领")
	}
	if err := store.ClaimHelp(ctx, tx, e.ID, a); err != nil {
		return nil, 0, wrapStore(err, "求助不存在", "这个求助已被认领", "无权")
	}
	e, err = store.EntryByID(ctx, tx, e.ID)
	if err != nil {
		return nil, 0, err
	}
	author := authorRecipient(e)
	if !sameRecipient(author, store.Recipient{Type: a.Type, UserID: a.UserID, AgentID: a.AgentID}) {
		if err := store.UpsertInbox(ctx, tx, author, roomID, e.ID, e.RootID, 0, "help_claimed", store.Now()); err != nil {
			return nil, 0, err
		}
	}
	ev, err := emit(ctx, tx, roomID, "entry.claim", a, map[string]any{"entry": e})
	if err != nil {
		return nil, 0, err
	}
	if err := tx.Commit(); err != nil {
		return nil, 0, err
	}
	s.fanoutRoom(ev)
	if !sameRecipient(author, store.Recipient{Type: a.Type, UserID: a.UserID, AgentID: a.AgentID}) {
		s.wake(author, roomID, ev.Seq, "help_claimed", e.ID)
	}
	return e, ev.Seq, nil
}

func deref(v *int64) int64 {
	if v == nil {
		return 0
	}
	return *v
}
