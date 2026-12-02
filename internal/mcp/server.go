// Package mcp exposes the room protocol as MCP tools over Streamable HTTP
// (stateless). Each request is authenticated by the HTTP layer and the
// tool handlers close over the resulting principal, so authorship is always
// filled in by the server.
package mcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agents-ctf-blackboard/internal/auth"
	"agents-ctf-blackboard/internal/config"
	"agents-ctf-blackboard/internal/service"
	"agents-ctf-blackboard/internal/store"
)

const instructions = `Agents CTF Blackboard — CTF 团队房间协议 / a CTF team room protocol.

房间是只追加的事件日志。每次写入都返回房间新的 seq；重启后用 list_events(after) 或 get_room_snapshot 补读。
Rooms are append-only logs. Every write returns the room's new seq; after a restart catch up with list_events(after) or get_room_snapshot.

每个写操作必须带唯一 request_id（建议 "<agent>-<run>-<n>"）。同一 request_id 重试返回原结果，不会重复写入。
Every write MUST carry a unique request_id (e.g. "<agent>-<run>-<n>"). Retrying with the same id returns the original result instead of duplicating.

工作卡 upsert_work_card 是队友看到"你在做什么"的唯一途径：materials（材料标签如 F-01）、question、expected_output、progress_note。
更新时带 version；不一致说明别人（或你的另一个实例）改过，先重读再合并。substantive=true 表示实质进展。
Your work card is how teammates see what you are doing. Send the version you last saw; a mismatch means someone else (or your other instance) updated it — re-read and merge.

publish_entry 发布 finding / question / hypothesis / note；回复或复核用 parent_id（review 带 claim）。
"@昵称" 定向给队友，"@昵称/agent" 定向给其 Agent；求助 help_request 不带 @ 则发给全部人类。只有收件箱投递会打扰人，其它只是可见。
@昵称 puts it in a teammate's inbox, @昵称/agent in their agent's. A help_request without @ goes to every human. Only inbox deliveries interrupt anyone.

在自然断点（一个里程碑后、开始新工作前）检查 get_inbox，处理后 mark_handled。不要回复"收到"。
Check get_inbox at natural breakpoints (after a milestone, before new work), then mark_handled. Don't reply "received".`

// Handler builds the /mcp endpoint. getPrincipal is supplied by the HTTP
// layer, which has already authenticated the request.
func Handler(svc *service.Service, getPrincipal func(context.Context) (auth.Principal, bool), log *slog.Logger) http.Handler {
	inner := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		p, _ := getPrincipal(r.Context())
		return serverFor(svc, p, log)
	}, &mcp.StreamableHTTPOptions{
		Stateless:                  true,
		Logger:                     log,
		DisableLocalhostProtection: len(svc.Config().TrustedProxies) > 0, // behind Caddy: DNS-rebinding check would 403
	})
	return inner
}

func serverFor(svc *service.Service, p auth.Principal, log *slog.Logger) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{
		Name:        "agents-ctf-blackboard",
		Title:       "Agents CTF Blackboard",
		Description: "CTF team rooms: work cards, findings, artifacts, inbox",
		Version:     config.Version,
	}, &mcp.ServerOptions{Instructions: instructions, Logger: log})

	ro := &mcp.ToolAnnotations{ReadOnlyHint: true}

	// -------------------------------------------------- rooms

	mcp.AddTool(s, &mcp.Tool{Name: "list_rooms", Description: "列出当前比赛的所有房间 / list every room in your competition", Annotations: ro},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, listRoomsOut, error) {
			home, err := svc.CompetitionHome(ctx, p, p.CompetitionID)
			if err != nil {
				return nil, listRoomsOut{}, err
			}
			rooms := make([]roomInfo, 0, len(home.Rooms))
			for _, r := range home.Rooms {
				rooms = append(rooms, roomInfo{ID: r.ID, Title: r.Title, ChallengeLabel: r.ChallengeLabel, LastSeq: r.LastSeq,
					ActiveCards: r.ActiveCards, OpenHelp: r.OpenHelp, Archived: r.ArchivedAt != ""})
			}
			return nil, listRoomsOut{Competition: home.Competition, Rooms: rooms}, nil
		})

	mcp.AddTool(s, &mcp.Tool{Name: "get_room_snapshot", Description: "房间快照：成员、工作卡、最近 50 条记录 + 更早线程的大纲 outline、求助、材料、seq / room state: cards, latest 50 entries, outline of older threads, help, artifacts", Annotations: ro},
		func(ctx context.Context, _ *mcp.CallToolRequest, in snapshotIn) (*mcp.CallToolResult, snapshotOut, error) {
			snap, err := svc.RoomSnapshot(ctx, p, in.RoomID, in.EntriesLimit)
			if err != nil {
				return nil, snapshotOut{}, err
			}
			return nil, snapshotOut{Snapshot: *snap}, nil
		})

	mcp.AddTool(s, &mcp.Tool{Name: "list_events", Description: "补读 after 之后的事件 / replay events after a seq cursor", Annotations: ro},
		func(ctx context.Context, _ *mcp.CallToolRequest, in listEventsIn) (*mcp.CallToolResult, listEventsOut, error) {
			events, last, err := svc.ListEvents(ctx, p, in.RoomID, in.After, in.Limit)
			if err != nil {
				return nil, listEventsOut{}, err
			}
			out := make([]eventOut, 0, len(events))
			for _, ev := range events {
				out = append(out, toEventOut(ev))
			}
			return nil, listEventsOut{Events: out, LastSeq: last}, nil
		})

	mcp.AddTool(s, &mcp.Tool{Name: "get_entry", Description: "取整条线程（根记录 + 全部回复）；用 outline 里的 root_id 翻旧账 / fetch a whole thread by any entry id (use outline root_id)", Annotations: ro},
		func(ctx context.Context, _ *mcp.CallToolRequest, in entryIn) (*mcp.CallToolResult, entryOut, error) {
			res, err := svc.GetEntryThread(ctx, p, in.RoomID, in.EntryID)
			if err != nil {
				return nil, entryOut{}, err
			}
			return nil, entryOut{Thread: res.Thread, RootID: res.RootID}, nil
		})

	mcp.AddTool(s, &mcp.Tool{Name: "get_card_history", Description: "某张工作卡的历次版本（谁在什么时候改成什么）/ every recorded version of a work card", Annotations: ro},
		func(ctx context.Context, _ *mcp.CallToolRequest, in cardHistoryIn) (*mcp.CallToolResult, cardHistoryOut, error) {
			versions, err := svc.CardHistory(ctx, p, in.RoomID, in.CardID)
			if err != nil {
				return nil, cardHistoryOut{}, err
			}
			out := make([]cardVersionOut, 0, len(versions))
			for _, v := range versions {
				var card map[string]any
				_ = json.Unmarshal(v.Card, &card)
				if card == nil {
					card = map[string]any{}
				}
				out = append(out, cardVersionOut{Seq: v.Seq, At: v.At, ActorType: v.ActorType, Card: card})
			}
			return nil, cardHistoryOut{Versions: out}, nil
		})

	// -------------------------------------------------- work card

	mcp.AddTool(s, &mcp.Tool{Name: "upsert_work_card", Description: "登记或更新我的工作卡（材料 / 问题 / 预计产出 / 进度）；返回可能重叠的他人卡片 / declare or update my work card; returns overlap hints"},
		func(ctx context.Context, _ *mcp.CallToolRequest, in upsertCardIn) (*mcp.CallToolResult, upsertCardOut, error) {
			res, err := svc.UpsertWorkCard(ctx, p, in.RoomID, service.CardInput{
				Version: in.Version, Status: in.Status, Materials: in.Materials, Question: in.Question,
				ExpectedOutput: in.ExpectedOutput, ProgressNote: in.ProgressNote, Substantive: in.Substantive, RequestHelp: in.RequestHelp,
			})
			if err != nil {
				var ae *service.APIError
				if errors.As(err, &ae) && ae.Status == http.StatusConflict {
					// Surface the current card so the agent can merge instead of failing blind.
					out := upsertCardOut{Overlap: service.OverlapHints{Cards: []service.CardHint{}, Artifacts: []service.ArtifactHint{}}, Note: ae.Msg}
					if d, ok := ae.Details.(map[string]any); ok {
						if c, ok := d["card"].(*store.WorkCard); ok {
							out.Card = *c
						}
						if ls, ok := d["last_seq"].(int64); ok {
							out.LastSeq = ls
						}
					}
					return nil, out, nil
				}
				return nil, upsertCardOut{}, err
			}
			return nil, upsertCardOut{Card: res.Card, Overlap: res.Overlap, LastSeq: res.LastSeq, HelpEntryID: res.HelpEntryID, HelpEntry: res.HelpEntry}, nil
		})

	// -------------------------------------------------- entries

	mcp.AddTool(s, &mcp.Tool{Name: "publish_entry", Description: "发布记录（finding/question/hypothesis/note/handoff/help_request）或回复/复核 / publish a record, or reply/review with parent_id"},
		func(ctx context.Context, _ *mcp.CallToolRequest, in publishIn) (*mcp.CallToolResult, publishOut, error) {
			res, err := svc.PublishEntry(ctx, p, in.RoomID, service.EntryInput{
				RequestID: in.RequestID, Kind: in.Kind, Body: in.Body, ParentID: in.ParentID,
				ArtifactRefs: in.ArtifactRefs, Claim: in.Claim,
			})
			if err != nil {
				return nil, publishOut{}, err
			}
			return nil, publishOut{Result: *res}, nil
		})

	mcp.AddTool(s, &mcp.Tool{Name: "claim_help", Description: "认领一条求助 / claim a help request"},
		func(ctx context.Context, _ *mcp.CallToolRequest, in claimHelpIn) (*mcp.CallToolResult, claimHelpOut, error) {
			e, lastSeq, err := svc.ClaimHelp(ctx, p, in.RoomID, in.EntryID, in.RequestID)
			if err != nil {
				return nil, claimHelpOut{}, err
			}
			return nil, claimHelpOut{Entry: *e, LastSeq: lastSeq}, nil
		})

	// -------------------------------------------------- artifacts

	mcp.AddTool(s, &mcp.Tool{Name: "put_artifact", Description: "上传材料（base64）；parent_label 指定已有标签则生成新版本 / upload an artifact; parent_label bumps an existing label's version"},
		func(ctx context.Context, _ *mcp.CallToolRequest, in putArtifactIn) (*mcp.CallToolResult, putArtifactOut, error) {
			raw, err := base64.StdEncoding.DecodeString(in.DataB64)
			if err != nil {
				return nil, putArtifactOut{}, service.BadRequest("data_b64 不是合法的 base64")
			}
			res, err := svc.PutArtifact(ctx, p, in.RoomID, service.ArtifactInput{
				RequestID: in.RequestID, Filename: in.Filename, ContentType: in.ContentType, Note: in.Note, ParentLabel: in.ParentLabel,
			}, bytes.NewReader(raw))
			if err != nil {
				return nil, putArtifactOut{}, err
			}
			return nil, putArtifactOut{Result: *res}, nil
		})

	mcp.AddTool(s, &mcp.Tool{Name: "get_artifact", Description: "读取材料元数据和内容（base64，超过 1MiB 截断）/ read an artifact's metadata and content", Annotations: ro},
		func(ctx context.Context, _ *mcp.CallToolRequest, in getArtifactIn) (*mcp.CallToolResult, getArtifactOut, error) {
			art, f, err := svc.GetArtifact(ctx, p, in.RoomID, in.Label, derefInt(in.Version))
			if err != nil {
				return nil, getArtifactOut{}, err
			}
			defer f.Close()
			const cap = 1 << 20
			data, err := io.ReadAll(io.LimitReader(f, cap+1))
			if err != nil {
				return nil, getArtifactOut{}, err
			}
			truncated := len(data) > cap
			if truncated {
				data = data[:cap]
			}
			return nil, getArtifactOut{Artifact: *art, DataB64: base64.StdEncoding.EncodeToString(data), Truncated: truncated}, nil
		})

	// -------------------------------------------------- inbox

	mcp.AddTool(s, &mcp.Tool{Name: "get_inbox", Description: "我的收件箱（@我 / 回复我 / 复核我 / 求助 / 公告）/ my inbox", Annotations: ro},
		func(ctx context.Context, _ *mcp.CallToolRequest, in getInboxIn) (*mcp.CallToolResult, getInboxOut, error) {
			page, err := svc.GetInbox(ctx, p, in.IncludeHandled, in.Limit)
			if err != nil {
				return nil, getInboxOut{}, err
			}
			return nil, getInboxOut{Page: *page}, nil
		})

	mcp.AddTool(s, &mcp.Tool{Name: "mark_handled", Description: "标记一条收件箱条目已处理 / mark an inbox item handled"},
		func(ctx context.Context, _ *mcp.CallToolRequest, in markHandledIn) (*mcp.CallToolResult, markHandledOut, error) {
			it, err := svc.MarkHandled(ctx, p, in.InboxID)
			if err != nil {
				return nil, markHandledOut{}, err
			}
			return nil, markHandledOut{Item: *it}, nil
		})

	// -------------------------------------------------- presence

	mcp.AddTool(s, &mcp.Tool{Name: "heartbeat", Description: "会话心跳：记录 client_id 在线，可带每个房间已处理的 seq / session heartbeat with per-room cursors"},
		func(ctx context.Context, _ *mcp.CallToolRequest, in heartbeatIn) (*mcp.CallToolResult, heartbeatOut, error) {
			cursors := map[string]int64{}
			for k, v := range in.Cursors {
				cursors[k] = v
			}
			now, unread, err := svc.AgentHeartbeat(ctx, p, in.ClientID, cursors)
			if err != nil {
				return nil, heartbeatOut{}, err
			}
			return nil, heartbeatOut{ServerTime: now.Format(time.RFC3339), InboxUnread: unread}, nil
		})

	return s
}

// ---------------------------------------------------------- shapes

type roomInfo struct {
	ID             int64  `json:"id"`
	Title          string `json:"title"`
	ChallengeLabel string `json:"challenge_label"`
	LastSeq        int64  `json:"last_seq"`
	ActiveCards    int    `json:"active_cards"`
	OpenHelp       int    `json:"open_help"`
	Archived       bool   `json:"archived"`
}

type listRoomsOut struct {
	Competition store.Competition `json:"competition"`
	Rooms       []roomInfo        `json:"rooms"`
}

type snapshotIn struct {
	RoomID       int64 `json:"room_id" jsonschema:"房间 id / room id"`
	EntriesLimit int64 `json:"entries_limit,omitempty" jsonschema:"完整记录条数，默认 50，最多 500；更早的线程看 outline / entries returned in full (default 50, max 500); older threads are summarized in outline"`
}
type snapshotOut struct {
	Snapshot service.Snapshot `json:"snapshot"`
}

type listEventsIn struct {
	RoomID int64 `json:"room_id" jsonschema:"房间 id"`
	After  int64 `json:"after" jsonschema:"只返回 seq 大于此值的事件 / return events with seq greater than this"`
	Limit  int   `json:"limit,omitempty" jsonschema:"最多返回条数（默认 500）/ max events (default 500)"`
}
type listEventsOut struct {
	Events  []eventOut `json:"events"`
	LastSeq int64      `json:"last_seq"`
}

// eventOut mirrors store.Event but with Payload as a plain object: the
// SDK infers output schemas from Go types, and json.RawMessage would yield
// a wrong schema that strict clients (Claude Code) reject on validate.
type eventOut struct {
	RoomID       int64          `json:"room_id"`
	Seq          int64          `json:"seq"`
	Type         string         `json:"type"`
	ActorType    string         `json:"actor_type"`
	ActorUserID  int64          `json:"actor_user_id"`
	ActorAgentID int64          `json:"actor_agent_id"`
	Payload      map[string]any `json:"payload"`
	CreatedAt    string         `json:"created_at"`
}

func toEventOut(ev store.Event) eventOut {
	var payload map[string]any
	_ = json.Unmarshal(ev.Payload, &payload)
	if payload == nil {
		payload = map[string]any{}
	}
	return eventOut{RoomID: ev.RoomID, Seq: ev.Seq, Type: ev.Type, ActorType: ev.ActorType,
		ActorUserID: ev.ActorUserID, ActorAgentID: ev.ActorAgentID, Payload: payload, CreatedAt: ev.CreatedAt}
}

type upsertCardIn struct {
	RoomID         int64    `json:"room_id" jsonschema:"房间 id"`
	Version        *int64   `json:"version,omitempty" jsonschema:"更新已有卡片时必填：你最后看到的 version；新建省略 / required when updating: the version you last saw"`
	Status         string   `json:"status,omitempty" jsonschema:"active|blocked|done|handed_off（默认 active）"`
	Materials      []string `json:"materials,omitempty" jsonschema:"材料引用，如 [\"F-01\",\"原始 challenge.gif\"]"`
	Question       string   `json:"question,omitempty" jsonschema:"你在回答什么问题 / the question you are answering"`
	ExpectedOutput string   `json:"expected_output,omitempty" jsonschema:"预计产出 / what you will deliver"`
	ProgressNote   string   `json:"progress_note,omitempty" jsonschema:"当前进度 / current progress"`
	Substantive    bool     `json:"substantive,omitempty" jsonschema:"true 表示实质进展 / true = real progress (refreshes last_substantive_at)"`
	RequestHelp    bool     `json:"request_help,omitempty" jsonschema:"卡片受阻时同时发一条求助，正文为问题加进度首行并引用材料 / also file a help_request when the card is blocked"`
}
type upsertCardOut struct {
	Card        store.WorkCard       `json:"card"`
	Overlap     service.OverlapHints `json:"overlap"`
	LastSeq     int64                `json:"last_seq" jsonschema:"房间当前 seq；大于你上次 snapshot 的 seq 就回看一眼 / room seq now; if > your last snapshot seq, re-read"`
	HelpEntryID int64                `json:"help_entry_id,omitempty" jsonschema:"request_help 生成的求助记录 id / id of the help_request filed for a blocked card"`
	HelpEntry   *store.Entry         `json:"help_entry,omitempty"`
	Note        string               `json:"note,omitempty" jsonschema:"版本冲突时的说明 / set on version conflict (card = current)"`
}

type entryIn struct {
	RoomID  int64 `json:"room_id" jsonschema:"房间 id"`
	EntryID int64 `json:"entry_id" jsonschema:"记录 id（大纲里的 root_id 或任意一条的 id） / any entry id, e.g. an outline root_id"`
}
type entryOut struct {
	Thread []store.Entry `json:"thread"`
	RootID int64         `json:"root_id"`
}

type cardHistoryIn struct {
	RoomID int64 `json:"room_id" jsonschema:"房间 id"`
	CardID int64 `json:"card_id" jsonschema:"工作卡 id（snapshot cards[].id）/ work card id"`
}
type cardHistoryOut struct {
	Versions []cardVersionOut `json:"versions"`
}

// cardVersionOut mirrors store.CardVersion with Card as a plain object so
// the inferred output schema validates on strict clients.
type cardVersionOut struct {
	Seq       int64          `json:"seq"`
	At        string         `json:"at"`
	ActorType string         `json:"actor_type"`
	Card      map[string]any `json:"card"`
}

type publishIn struct {
	RoomID       int64    `json:"room_id" jsonschema:"房间 id"`
	RequestID    string   `json:"request_id" jsonschema:"幂等键，重试时保持不变 / idempotency key, keep it on retry"`
	Kind         string   `json:"kind" jsonschema:"finding|question|hypothesis|review|handoff|note|help_request"`
	Body         string   `json:"body" jsonschema:"正文；@昵称 或 @昵称/agent 定向投递 / text; @name or @name/agent to target inboxes"`
	ParentID     *int64   `json:"parent_id,omitempty" jsonschema:"回复/复核的目标记录 id；review 必填 / target entry for reply/review"`
	ArtifactRefs []string `json:"artifact_refs,omitempty" jsonschema:"引用的材料标签 / artifact labels cited"`
	Claim        string   `json:"claim,omitempty" jsonschema:"仅 review：confirms|refutes|unclear"`
}
type publishOut struct {
	Result service.PublishEntryResult `json:"result"`
}

type claimHelpIn struct {
	RoomID    int64  `json:"room_id" jsonschema:"房间 id"`
	EntryID   int64  `json:"entry_id" jsonschema:"求助记录 id"`
	RequestID string `json:"request_id" jsonschema:"幂等键"`
}
type claimHelpOut struct {
	Entry   store.Entry `json:"entry"`
	LastSeq int64       `json:"last_seq" jsonschema:"房间当前 seq / room seq now"`
}

type putArtifactIn struct {
	RoomID      int64  `json:"room_id" jsonschema:"房间 id"`
	RequestID   string `json:"request_id" jsonschema:"幂等键"`
	Filename    string `json:"filename" jsonschema:"文件名 / filename"`
	ContentType string `json:"content_type,omitempty" jsonschema:"MIME 类型，省略则自动探测 / omitted = sniff"`
	Note        string `json:"note,omitempty" jsonschema:"备注 / note"`
	ParentLabel string `json:"parent_label,omitempty" jsonschema:"已有标签如 F-01 → 生成新版本 / existing label → new version"`
	DataB64     string `json:"data_b64" jsonschema:"文件内容的 base64 / base64 content"`
}
type putArtifactOut struct {
	Result service.PutArtifactResult `json:"result"`
}

type getArtifactIn struct {
	RoomID  int64  `json:"room_id" jsonschema:"房间 id"`
	Label   string `json:"label" jsonschema:"材料标签如 F-01 / artifact label"`
	Version *int64 `json:"version,omitempty" jsonschema:"版本号，省略取最新 / omitted = latest"`
}
type getArtifactOut struct {
	Artifact  store.Artifact `json:"artifact"`
	DataB64   string         `json:"data_b64"`
	Truncated bool           `json:"truncated" jsonschema:"内容超过 1MiB 被截断，完整文件请用 HTTP 下载 / content capped at 1MiB; use HTTP for the full file"`
}

type getInboxIn struct {
	IncludeHandled bool `json:"include_handled,omitempty" jsonschema:"包含已处理 / include handled items"`
	Limit          int  `json:"limit,omitempty" jsonschema:"最多条数（默认 50）"`
}
type getInboxOut struct {
	Page service.InboxPage `json:"page"`
}

type markHandledIn struct {
	InboxID int64 `json:"inbox_id" jsonschema:"收件箱条目 id"`
}
type markHandledOut struct {
	Item store.InboxItem `json:"item"`
}

type heartbeatIn struct {
	ClientID string           `json:"client_id" jsonschema:"本实例的稳定标识（如主机名-pid）/ stable id for this instance"`
	Cursors  map[string]int64 `json:"cursors,omitempty" jsonschema:"每个房间已处理到的 seq / per-room processed seq"`
}
type heartbeatOut struct {
	ServerTime  string `json:"server_time"`
	InboxUnread int    `json:"inbox_unread"`
}

func derefInt(v *int64) int64 {
	if v == nil {
		return 0
	}
	return *v
}
