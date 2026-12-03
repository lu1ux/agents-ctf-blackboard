package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agents-ctf-blackboard/internal/auth"
	"agents-ctf-blackboard/internal/config"
	"agents-ctf-blackboard/internal/hub"
	"agents-ctf-blackboard/internal/service"
	"agents-ctf-blackboard/internal/store"
)

// testEnv is a fully seeded in-process deployment: admin, one competition,
// two members (m1, m2), one other-competition member (mx), one room, and an
// agent token owned by m1.
type testEnv struct {
	t      *testing.T
	ts     *httptest.Server
	st     *store.Store
	svc    *service.Service
	admin  string // cookie
	m1     string
	m2     string
	mx     string
	agent  string // bearer token
	compID int64
	roomID int64
}

func newEnv(t *testing.T) *testEnv {
	t.Helper()
	st, err := store.OpenTemp("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	// Keep the db (and the secret.key the service writes next to it) inside a
	// temp dir so test runs never litter the package directory.
	tmp := t.TempDir()
	cfg := config.Config{DBPath: filepath.Join(tmp, "test.db"), ArtifactsDir: filepath.Join(tmp, "art"), MaxArtifactMB: 32, SessionTTL: 24 * time.Hour}
	if err := cfg.Normalize(); err != nil {
		t.Fatal(err)
	}
	cfg.CookieSecure = false
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	h := hub.New()
	svc, err := service.New(st, h, cfg, log)
	if err != nil {
		t.Fatal(err)
	}
	handler := NewHandler(cfg, svc, log)
	ts := httptest.NewServer(handler)
	t.Cleanup(ts.Close)

	ctx := context.Background()
	hash, _ := auth.HashPassword("admin-password-123")
	admin := &store.User{Username: "admin", PasswordHash: hash, Role: "admin", DisplayName: "admin"}
	if err := store.CreateUser(ctx, st.DB(), admin); err != nil {
		t.Fatal(err)
	}
	comp := &store.Competition{Name: "T", Slug: "t", Capacity: 10, CreatedBy: admin.ID}
	if err := store.CreateCompetition(ctx, st.DB(), comp); err != nil {
		t.Fatal(err)
	}
	other := &store.Competition{Name: "O", Slug: "o", Capacity: 10, CreatedBy: admin.ID}
	if err := store.CreateCompetition(ctx, st.DB(), other); err != nil {
		t.Fatal(err)
	}
	mk := func(name string, compID int64) *store.User {
		h, _ := auth.HashPassword("pw-" + name)
		u := &store.User{Username: name, PasswordHash: h, Role: "member", CompetitionID: compID, DisplayName: name}
		if err := store.CreateUser(ctx, st.DB(), u); err != nil {
			t.Fatal(err)
		}
		return u
	}
	u1 := mk("m1", comp.ID)
	u2 := mk("m2", comp.ID)
	ux := mk("mx", other.ID)
	room := &store.Room{CompetitionID: comp.ID, Title: "room", CreatedBy: admin.ID}
	if err := store.CreateRoom(ctx, st.DB(), room); err != nil {
		t.Fatal(err)
	}
	raw, th, _ := auth.NewAgentToken()
	if _, err := st.DB().ExecContext(ctx, `INSERT INTO agents(owner_user_id,competition_id,name,token_hash,created_at) VALUES(?,?,?,?,?)`,
		u1.ID, comp.ID, "recon", th, store.Now()); err != nil {
		t.Fatal(err)
	}

	env := &testEnv{t: t, ts: ts, st: st, svc: svc, admin: login(t, ts.URL, "admin", "admin-password-123"),
		m1: login(t, ts.URL, "m1", "pw-m1"), m2: login(t, ts.URL, "m2", "pw-m2"), mx: login(t, ts.URL, "mx", "pw-mx"),
		agent: raw, compID: comp.ID, roomID: room.ID}
	_ = u2
	_ = ux
	return env
}

func login(t *testing.T, base, user, pass string) string {
	t.Helper()
	res, err := http.Post(base+"/api/auth/login", "application/json", strings.NewReader(fmt.Sprintf(`{"username":%q,"password":%q}`, user, pass)))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		b, _ := io.ReadAll(res.Body)
		t.Fatalf("login %s: %d %s", user, res.StatusCode, b)
	}
	for _, c := range res.Cookies() {
		if c.Name == auth.CookieName {
			return c.Name + "=" + c.Value
		}
	}
	t.Fatal("no session cookie")
	return ""
}

type resp struct {
	status int
	body   map[string]any
	raw    []byte
}

func (e *testEnv) do(method, path, authz string, body any) resp {
	e.t.Helper()
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		rd = strings.NewReader(b)
	default:
		buf, _ := json.Marshal(b)
		rd = bytes.NewReader(buf)
	}
	req, _ := http.NewRequest(method, e.ts.URL+path, rd)
	if strings.HasPrefix(authz, "Bearer ") {
		req.Header.Set("Authorization", authz)
	} else if authz != "" {
		req.Header.Set("Cookie", authz)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	return resp{status: res.StatusCode, body: m, raw: raw}
}

func (r resp) entry() map[string]any {
	if e, ok := r.body["entry"].(map[string]any); ok {
		return e
	}
	return nil
}

func TestSyncSemantics(t *testing.T) {
	env := newEnv(t)
	room := fmt.Sprintf("/api/rooms/%d", env.roomID)

	t.Run("membership: outsider 403, admin 200, agent 200", func(t *testing.T) {
		if r := env.do("GET", room+"/snapshot", env.mx, nil); r.status != 403 {
			t.Fatalf("outsider: %d", r.status)
		}
		if r := env.do("GET", room+"/snapshot", env.admin, nil); r.status != 200 {
			t.Fatalf("admin: %d", r.status)
		}
		if r := env.do("GET", room+"/snapshot", "Bearer "+env.agent, nil); r.status != 200 {
			t.Fatalf("agent: %d %s", r.status, r.raw)
		}
	})

	t.Run("work card: create v1, stale update 409 with current, correct update v2", func(t *testing.T) {
		r := env.do("PUT", room+"/work-card", env.m1, map[string]any{"materials": []string{"F-01"}, "question": "哪些帧时长异常", "expected_output": "CSV"})
		if r.status != 200 {
			t.Fatalf("create: %d %s", r.status, r.raw)
		}
		card := r.body["card"].(map[string]any)
		if card["version"].(float64) != 1 {
			t.Fatalf("version = %v", card["version"])
		}
		// Stale: client sends a version that doesn't match.
		r = env.do("PUT", room+"/work-card", env.m1, map[string]any{"version": 7, "progress_note": "x"})
		if r.status != 409 {
			t.Fatalf("stale: %d %s", r.status, r.raw)
		}
		if cur := r.body["details"].(map[string]any)["card"].(map[string]any); cur["version"].(float64) != 1 {
			t.Fatalf("409 should carry current card v1, got %v", cur["version"])
		}
		// Missing version on an existing card is also a 409.
		if r := env.do("PUT", room+"/work-card", env.m1, map[string]any{"progress_note": "y"}); r.status != 409 {
			t.Fatalf("missing version: %d", r.status)
		}
		r = env.do("PUT", room+"/work-card", env.m1, map[string]any{"version": 1, "progress_note": "前 80 帧已整理", "substantive": true})
		if r.status != 200 {
			t.Fatalf("update: %d %s", r.status, r.raw)
		}
		if v := r.body["card"].(map[string]any)["version"].(float64); v != 2 {
			t.Fatalf("version after update = %v", v)
		}
		// Heartbeat must not bump version or seq.
		before := env.do("GET", room+"/snapshot", env.m1, nil).body["seq"].(float64)
		hr := env.do("POST", room+"/work-card/heartbeat", env.m1, map[string]any{"progress_note": "hb"})
		if hr.status != 200 {
			t.Fatalf("heartbeat: %d %s", hr.status, hr.raw)
		}
		if v := hr.body["card"].(map[string]any)["version"].(float64); v != 2 {
			t.Fatalf("heartbeat bumped version to %v", v)
		}
		after := env.do("GET", room+"/snapshot", env.m1, nil).body["seq"].(float64)
		if before != after {
			t.Fatalf("heartbeat bumped seq %v → %v", before, after)
		}
	})

	t.Run("entries: idempotent replay, seq monotonic, events replay after cursor", func(t *testing.T) {
		body := map[string]any{"request_id": "req-1", "kind": "finding", "body": "第 14 帧时长 200ms"}
		r1 := env.do("POST", room+"/entries", env.m1, body)
		if r1.status != 201 {
			t.Fatalf("publish: %d %s", r1.status, r1.raw)
		}
		seq1 := env.do("GET", room+"/snapshot", env.m1, nil).body["seq"].(float64)
		// Every write response carries the room's last_seq so heads-down agents notice new activity.
		if ls := r1.body["last_seq"].(float64); ls != seq1 {
			t.Fatalf("write response last_seq = %v, want %v", ls, seq1)
		}
		r2 := env.do("POST", room+"/entries", env.m1, body)
		if r2.status != 200 {
			t.Fatalf("replay status: %d", r2.status)
		}
		if r2.body["replayed"] != true {
			t.Fatalf("replayed flag missing: %s", r2.raw)
		}
		if r1.entry()["id"] != r2.entry()["id"] {
			t.Fatalf("replay created a second entry")
		}
		seq2 := env.do("GET", room+"/snapshot", env.m1, nil).body["seq"].(float64)
		if seq1 != seq2 {
			t.Fatalf("replay bumped seq %v → %v", seq1, seq2)
		}
		// A reply by m2 to m1's entry → m1 gets an inbox row; seq advances.
		id := int64(r1.entry()["id"].(float64))
		r3 := env.do("POST", room+"/entries", env.m2, map[string]any{"request_id": "r-1", "kind": "note", "parent_id": id, "body": "复核了，一致"})
		if r3.status != 201 {
			t.Fatalf("reply: %d %s", r3.status, r3.raw)
		}
		if len(r3.body["delivered_to"].([]any)) != 1 {
			t.Fatalf("reply should deliver to parent author: %s", r3.raw)
		}
		inbox := env.do("GET", "/api/me/inbox", env.m1, nil)
		if inbox.status != 200 || inbox.body["unread"].(float64) != 1 {
			t.Fatalf("m1 inbox: %d %s", inbox.status, inbox.raw)
		}
		seq3 := env.do("GET", room+"/snapshot", env.m1, nil).body["seq"].(float64)
		if !(seq1 < seq3) {
			t.Fatalf("seq not monotonic: %v → %v", seq1, seq3)
		}
		// Replay events after seq1 → exactly the one reply event.
		ev := env.do("GET", fmt.Sprintf("%s/events?after=%d", room, int64(seq1)), env.m1, nil)
		if ev.status != 200 {
			t.Fatalf("events: %d", ev.status)
		}
		events := ev.body["events"].([]any)
		if len(events) != 1 {
			t.Fatalf("events after seq1 = %d, want 1 (the reply): %s", len(events), ev.raw)
		}
		if ev.body["last_seq"].(float64) != seq3 {
			t.Fatalf("last_seq = %v, want %v", ev.body["last_seq"], seq3)
		}
		var sawReply bool
		for _, e := range events {
			em := e.(map[string]any)
			if em["type"] == "entry" {
				pl := em["payload"].(map[string]any)["entry"].(map[string]any)
				if int64(pl["id"].(float64)) == int64(r3.entry()["id"].(float64)) {
					sawReply = true
				}
			}
		}
		if !sawReply {
			t.Fatalf("reply event missing from replay")
		}
	})

	t.Run("review requires parent; claim only on review", func(t *testing.T) {
		if r := env.do("POST", room+"/entries", env.m2, map[string]any{"request_id": "rv-x", "kind": "review", "body": "x"}); r.status != 400 {
			t.Fatalf("review without parent: %d", r.status)
		}
		if r := env.do("POST", room+"/entries", env.m2, map[string]any{"request_id": "f-x", "kind": "finding", "body": "x", "claim": "confirms"}); r.status != 400 {
			t.Fatalf("claim on finding: %d", r.status)
		}
	})

	t.Run("help request: claim by other member, second claim 409, author notified", func(t *testing.T) {
		r := env.do("POST", room+"/entries", env.m2, map[string]any{"request_id": "h-1", "kind": "help_request", "body": "请核对 F-09 第 14 行"})
		if r.status != 201 {
			t.Fatalf("help: %d %s", r.status, r.raw)
		}
		eid := int64(r.entry()["id"].(float64))
		snap := env.do("GET", room+"/snapshot", env.m1, nil)
		if n := len(snap.body["help"].([]any)); n != 1 {
			t.Fatalf("open help = %d", n)
		}
		c1 := env.do("POST", fmt.Sprintf("%s/entries/%d/claim", room, eid), env.m1, map[string]any{"request_id": "c-1"})
		if c1.status != 200 {
			t.Fatalf("claim: %d %s", c1.status, c1.raw)
		}
		c2 := env.do("POST", fmt.Sprintf("%s/entries/%d/claim", room, eid), env.admin, map[string]any{"request_id": "c-2"})
		if c2.status != 409 {
			t.Fatalf("second claim should 409: %d", c2.status)
		}
		// Same actor re-claiming is idempotent.
		if c3 := env.do("POST", fmt.Sprintf("%s/entries/%d/claim", room, eid), env.m1, map[string]any{"request_id": "c-1"}); c3.status != 200 {
			t.Fatalf("re-claim by same actor: %d", c3.status)
		}
		inbox := env.do("GET", "/api/me/inbox", env.m2, nil)
		if inbox.status != 200 {
			t.Fatalf("m2 inbox: %d %s", inbox.status, inbox.raw)
		}
		found := false
		for _, it := range inbox.body["items"].([]any) {
			if it.(map[string]any)["kind"] == "help_claimed" {
				found = true
			}
		}
		if !found {
			t.Fatalf("help author not notified: %s", inbox.raw)
		}
		snap = env.do("GET", room+"/snapshot", env.m1, nil)
		if n := len(snap.body["help"].([]any)); n != 0 {
			t.Fatalf("claimed help still open: %d", n)
		}
	})

	t.Run("agent bearer: publishes as agent, reply reaches agent inbox", func(t *testing.T) {
		r := env.do("POST", room+"/entries", "Bearer "+env.agent, map[string]any{"request_id": "ag-1", "kind": "finding", "body": "agent 发现"})
		if r.status != 201 {
			t.Fatalf("agent publish: %d %s", r.status, r.raw)
		}
		if r.entry()["author_type"] != "agent" || r.entry()["author_label"] != "m1/recon" {
			t.Fatalf("author stamp wrong: %v", r.entry())
		}
		eid := int64(r.entry()["id"].(float64))
		env.do("POST", room+"/entries", env.m2, map[string]any{"request_id": "rp-ag", "kind": "note", "parent_id": eid, "body": "人类回复 agent"})
		// The agent's inbox (via bearer /api/me/inbox) should have it.
		inbox := env.do("GET", "/api/me/inbox", "Bearer "+env.agent, nil)
		if inbox.body["unread"].(float64) != 1 {
			t.Fatalf("agent inbox unread = %v, want 1", inbox.body["unread"])
		}
	})

	t.Run("inbox: grouped counts, read vs handled independent", func(t *testing.T) {
		// Fresh root from m2; three replies from admin → one row, count 3.
		root := env.do("POST", room+"/entries", env.m2, map[string]any{"request_id": "g-root", "kind": "finding", "body": "root"})
		rid := int64(root.entry()["id"].(float64))
		for i := 0; i < 3; i++ {
			env.do("POST", room+"/entries", env.admin, map[string]any{"request_id": fmt.Sprintf("g-r%d", i), "kind": "note", "parent_id": rid, "body": "reply"})
		}
		inbox := env.do("GET", "/api/me/inbox", env.m2, nil)
		var target map[string]any
		for _, it := range inbox.body["items"].([]any) {
			m := it.(map[string]any)
			if int64(m["root_id"].(float64)) == rid {
				target = m
			}
		}
		if target == nil || target["count"].(float64) != 3 {
			t.Fatalf("expected grouped count 3, got %v", target)
		}
		id := int64(target["id"].(float64))
		// read ≠ handled
		env.do("POST", fmt.Sprintf("/api/me/inbox/%d/read", id), env.m2, nil)
		inbox = env.do("GET", "/api/me/inbox", env.m2, nil)
		for _, it := range inbox.body["items"].([]any) {
			m := it.(map[string]any)
			if int64(m["id"].(float64)) == id {
				if m["read_at"] == nil || m["handled_at"] != nil {
					t.Fatalf("read should not imply handled: %v", m)
				}
			}
		}
		// A new reply in the same thread re-opens it as unread, count 4.
		env.do("POST", room+"/entries", env.admin, map[string]any{"request_id": "g-r9", "kind": "note", "parent_id": rid, "body": "again"})
		inbox = env.do("GET", "/api/me/inbox", env.m2, nil)
		for _, it := range inbox.body["items"].([]any) {
			m := it.(map[string]any)
			if int64(m["id"].(float64)) == id {
				if m["count"].(float64) != 4 || m["read_at"] != nil {
					t.Fatalf("expected re-opened count 4 unread, got %v", m)
				}
			}
		}
		// Handled → next reply opens a NEW row.
		env.do("POST", fmt.Sprintf("/api/me/inbox/%d/handled", id), env.m2, nil)
		env.do("POST", room+"/entries", env.admin, map[string]any{"request_id": "g-r10", "kind": "note", "parent_id": rid, "body": "after handle"})
		inbox = env.do("GET", "/api/me/inbox", env.m2, nil)
		rows := 0
		for _, it := range inbox.body["items"].([]any) {
			m := it.(map[string]any)
			if int64(m["root_id"].(float64)) == rid && m["kind"] == "reply" {
				rows++
			}
		}
		if rows != 1 {
			t.Fatalf("after handled, open rows for thread = %d (want 1 new)", rows)
		}
	})

	t.Run("agent inbox: owner reads it, others 403, agent token 403", func(t *testing.T) {
		// The agent (owned by m1) received a reply earlier in this test.
		r := env.do("GET", "/api/me/agents/1/inbox", env.m1, nil)
		if r.status != 200 || r.body["unread"].(float64) < 1 {
			t.Fatalf("owner read: %d %s", r.status, r.raw)
		}
		if r := env.do("GET", "/api/me/agents/1/inbox", env.m2, nil); r.status != 403 {
			t.Fatalf("other member should get 403: %d", r.status)
		}
		if r := env.do("GET", "/api/me/agents/1/inbox", "Bearer "+env.agent, nil); r.status != 403 {
			t.Fatalf("agent token should get 403: %d", r.status)
		}
		// /api/me lists the agent with its unread count.
		me := env.do("GET", "/api/me", env.m1, nil)
		agents := me.body["agents"].([]any)
		if len(agents) == 0 || agents[0].(map[string]any)["unread"].(float64) < 1 {
			t.Fatalf("/api/me should expose agent unread: %s", me.raw)
		}
	})

	t.Run("CSRF: cookie write with foreign Origin 403, bearer exempt", func(t *testing.T) {
		req, _ := http.NewRequest("POST", env.ts.URL+room+"/entries", strings.NewReader(`{"request_id":"csrf","kind":"note","body":"x"}`))
		req.Header.Set("Cookie", env.m1)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "https://evil.example")
		res, _ := http.DefaultClient.Do(req)
		res.Body.Close()
		if res.StatusCode != 403 {
			t.Fatalf("cookie + foreign origin: %d", res.StatusCode)
		}
		req2, _ := http.NewRequest("POST", env.ts.URL+room+"/entries", strings.NewReader(`{"request_id":"csrf2","kind":"note","body":"x"}`))
		req2.Header.Set("Authorization", "Bearer "+env.agent)
		req2.Header.Set("Content-Type", "application/json")
		req2.Header.Set("Origin", "https://evil.example")
		res2, _ := http.DefaultClient.Do(req2)
		res2.Body.Close()
		if res2.StatusCode != 201 {
			t.Fatalf("bearer should be exempt from origin check: %d", res2.StatusCode)
		}
	})
}

func TestMentionsHelpAndOverlap(t *testing.T) {
	env := newEnv(t)
	room := fmt.Sprintf("/api/rooms/%d", env.roomID)

	t.Run("mention user and agent: each gets a 'mention' inbox row; author not self-delivered", func(t *testing.T) {
		r := env.do("POST", room+"/entries", env.m1, map[string]any{"request_id": "mn-1", "kind": "finding", "body": "@m2 请看，另 @m1/recon 也跑一遍"})
		if r.status != 201 {
			t.Fatalf("publish: %d %s", r.status, r.raw)
		}
		kinds := map[string]int{}
		for _, d := range r.body["delivered_to"].([]any) {
			dm := d.(map[string]any)
			kinds[dm["label"].(string)+"/"+dm["kind"].(string)]++
		}
		if kinds["m2/mention"] != 1 || kinds["m1/recon/mention"] != 1 {
			t.Fatalf("deliveries wrong: %v", kinds)
		}
		if len(r.body["unresolved_mentions"].([]any)) != 0 {
			t.Fatalf("unexpected unresolved: %v", r.body["unresolved_mentions"])
		}
		if in := env.do("GET", "/api/me/inbox", env.m2, nil); in.body["unread"].(float64) != 1 {
			t.Fatalf("m2 unread = %v", in.body["unread"])
		}
		if in := env.do("GET", "/api/me/inbox", "Bearer "+env.agent, nil); in.body["unread"].(float64) != 1 {
			t.Fatalf("agent unread = %v", in.body["unread"])
		}
		// @m1 by its own account: author is the user → no self delivery.
		if in := env.do("GET", "/api/me/inbox", env.m1, nil); in.body["unread"].(float64) != 0 {
			t.Fatalf("m1 should not get a self mention: %v", in.body["unread"])
		}
	})

	t.Run("unresolvable mention is reported, not rejected", func(t *testing.T) {
		r := env.do("POST", room+"/entries", env.m1, map[string]any{"request_id": "mn-2", "kind": "note", "body": "@没人 这个名字不存在"})
		if r.status != 201 {
			t.Fatalf("status %d", r.status)
		}
		if u := r.body["unresolved_mentions"].([]any); len(u) != 1 || u[0] != "@没人" {
			t.Fatalf("unresolved = %v", u)
		}
	})

	t.Run("help_request without @ goes to every other human; with @ only to the named", func(t *testing.T) {
		// m1 asks, no mention → admin is a member? No: admin is not a competition member; recipients = m2 only.
		r := env.do("POST", room+"/entries", env.m1, map[string]any{"request_id": "hp-1", "kind": "help_request", "body": "谁来帮我看看 GIF"})
		if r.status != 201 {
			t.Fatalf("help: %d %s", r.status, r.raw)
		}
		var gotM2 bool
		for _, d := range r.body["delivered_to"].([]any) {
			dm := d.(map[string]any)
			if dm["label"] == "m2" && dm["kind"] == "help_request" {
				gotM2 = true
			}
		}
		if !gotM2 {
			t.Fatalf("m2 should receive broadcast help_request: %s", r.raw)
		}
		// m2 asks with @m1 → only m1.
		r = env.do("POST", room+"/entries", env.m2, map[string]any{"request_id": "hp-2", "kind": "help_request", "body": "@m1 只有你"})
		labels := []string{}
		for _, d := range r.body["delivered_to"].([]any) {
			dm := d.(map[string]any)
			labels = append(labels, dm["label"].(string)+"/"+dm["kind"].(string))
		}
		if len(labels) != 1 || labels[0] != "m1/mention" {
			t.Fatalf("targeted help should deliver only a mention to m1, got %v", labels)
		}
	})

	t.Run("overlap hints: shared material, similar question, referenced artifact", func(t *testing.T) {
		b64 := "ZnJhbWUsbXMKMCwxMDAK"
		up := env.do("POST", room+"/artifacts", "Bearer "+env.agent, map[string]any{"request_id": "ov-up", "filename": "f.csv", "content_type": "text/csv", "note": "frame duration csv 帧时长", "data_b64": b64})
		if up.status != 201 {
			t.Fatalf("upload: %d %s", up.status, up.raw)
		}
		label := up.body["artifact"].(map[string]any)["label"].(string)
		// m1's card: uses the artifact + a question.
		r := env.do("PUT", room+"/work-card", env.m1, map[string]any{"materials": []string{label}, "question": "哪些帧的显示时长异常"})
		if r.status != 200 {
			t.Fatalf("card m1: %d %s", r.status, r.raw)
		}
		// m2's card shares the material → shared_artifact.
		r = env.do("PUT", room+"/work-card", env.m2, map[string]any{"materials": []string{label}})
		if r.status != 200 {
			t.Fatalf("card m2: %d %s", r.status, r.raw)
		}
		ov := r.body["overlap"].(map[string]any)
		cards := ov["cards"].([]any)
		if len(cards) != 1 || cards[0].(map[string]any)["reason"] != "shared_artifact" {
			t.Fatalf("expected shared_artifact hint, got %s", r.raw)
		}
		if hc := cards[0].(map[string]any)["card"].(map[string]any); hc["owner_label"] != "m1" {
			t.Fatalf("hint should point at m1's card: %v", hc["owner_label"])
		}
		// agent's card: similar question, no shared material → similar_question; and it mentions the label in progress → referenced artifact.
		r = env.do("PUT", room+"/work-card", "Bearer "+env.agent, map[string]any{"question": "哪些帧的显示时长不对", "progress_note": "先对照 " + label})
		if r.status != 200 {
			t.Fatalf("card agent: %d %s", r.status, r.raw)
		}
		ov = r.body["overlap"].(map[string]any)
		foundSimilar, foundRef := false, false
		for _, c := range ov["cards"].([]any) {
			if c.(map[string]any)["reason"] == "similar_question" {
				foundSimilar = true
			}
		}
		for _, a := range ov["artifacts"].([]any) {
			if a.(map[string]any)["reason"] == "referenced" {
				foundRef = true
			}
		}
		if !foundSimilar {
			t.Fatalf("expected similar_question hint: %s", r.raw)
		}
		if !foundRef {
			t.Fatalf("expected referenced artifact hint: %s", r.raw)
		}
	})
}

func TestAdminPasswordReveal(t *testing.T) {
	env := newEnv(t)

	// The primary path: accounts minted by GenerateAccounts must be revealable
	// immediately (regression: the sealed copy was once dropped by gofmt-realignment).
	gen := env.do("POST", "/api/admin/competitions/1/accounts", env.admin, map[string]any{"count": 1})
	if gen.status != 201 {
		t.Fatalf("generate: %d %s", gen.status, gen.raw)
	}
	g := gen.body["accounts"].([]any)[0].(map[string]any)
	gid := int64(g["id"].(float64))
	if r := env.do("GET", fmt.Sprintf("/api/admin/accounts/%d/password", gid), env.admin, nil); r.status != 200 || r.body["has_password"] != true || r.body["account"].(map[string]any)["password"] != g["password"] {
		t.Fatalf("generated account must be revealable with the same password: %s", r.raw)
	}

	// Accounts created before the revealable copy existed → has_password=false, reveal returns empty.
	me := env.do("GET", "/api/admin/competitions/1/accounts", env.admin, nil)
	accts := me.body["accounts"].([]any)
	if accts[0].(map[string]any)["has_password"] != false {
		t.Fatalf("legacy account should have has_password=false: %s", me.raw)
	}
	r := env.do("GET", "/api/admin/accounts/3/password", env.admin, nil)
	if r.status != 200 || r.body["has_password"] != false {
		t.Fatalf("legacy reveal: %d %s", r.status, r.raw)
	}

	// Reset → returns a password; reveal now returns the same one.
	r = env.do("POST", "/api/admin/accounts/3/reset_password", env.admin, nil)
	if r.status != 200 {
		t.Fatalf("reset: %d %s", r.status, r.raw)
	}
	pw1 := r.body["account"].(map[string]any)["password"].(string)
	r = env.do("GET", "/api/admin/accounts/3/password", env.admin, nil)
	if r.body["has_password"] != true || r.body["account"].(map[string]any)["password"] != pw1 {
		t.Fatalf("reveal after reset: %s", r.raw)
	}

	// Admin sets a specific password → login works, reveal matches.
	r = env.do("POST", "/api/admin/accounts/3/set_password", env.admin, map[string]any{"password": "TeamPassw0rd-2026"})
	if r.status != 200 {
		t.Fatalf("set: %d %s", r.status, r.raw)
	}
	if r := env.do("POST", "/api/auth/login", "", map[string]any{"username": "m2", "password": "TeamPassw0rd-2026"}); r.status != 200 {
		t.Fatalf("login with admin-set password: %d %s", r.status, r.raw)
	}
	if r := env.do("POST", "/api/admin/accounts/3/set_password", env.admin, map[string]any{"password": "short"}); r.status != 400 {
		t.Fatalf("weak password should 400: %d", r.status)
	}

	// User changes own password → reveal follows.
	m2 := login(t, env.ts.URL, "m2", "TeamPassw0rd-2026")
	if r := env.do("POST", "/api/me/password", m2, map[string]any{"current_password": "TeamPassw0rd-2026", "new_password": "SelfChosen-Pass-1"}); r.status != 204 {
		t.Fatalf("self change: %d %s", r.status, r.raw)
	}
	r = env.do("GET", "/api/admin/accounts/3/password", env.admin, nil)
	if r.body["account"].(map[string]any)["password"] != "SelfChosen-Pass-1" {
		t.Fatalf("reveal after self-change: %s", r.raw)
	}

	// Authorization: members cannot reveal/set; admin account cannot be revealed.
	if r := env.do("GET", "/api/admin/accounts/3/password", m2, nil); r.status != 403 {
		t.Fatalf("member reveal should 403: %d", r.status)
	}
	if r := env.do("POST", "/api/admin/accounts/3/set_password", m2, map[string]any{"password": "AnotherPass-12345"}); r.status != 403 {
		t.Fatalf("member set should 403: %d", r.status)
	}
	if r := env.do("GET", "/api/admin/accounts/1/password", env.admin, nil); r.status != 403 {
		t.Fatalf("admin reveal of admin should 403: %d", r.status)
	}
}

func TestSnapshotOutlineThreadAndHistory(t *testing.T) {
	env := newEnv(t)
	room := fmt.Sprintf("/api/rooms/%d", env.roomID)

	// Three old threads with replies, then 60 newer roots → window of 50 excludes them.
	roots := []int64{}
	for i := 0; i < 3; i++ {
		r := env.do("POST", room+"/entries", env.m1, map[string]any{"request_id": fmt.Sprintf("old-%d", i), "kind": "finding", "body": fmt.Sprintf("old finding %d", i)})
		id := int64(r.entry()["id"].(float64))
		roots = append(roots, id)
		for j := 0; j < 2; j++ {
			env.do("POST", room+"/entries", env.m2, map[string]any{"request_id": fmt.Sprintf("old-%d-r%d", i, j), "kind": "note", "parent_id": id, "body": "reply"})
		}
	}
	for i := 0; i < 60; i++ {
		env.do("POST", room+"/entries", env.m1, map[string]any{"request_id": fmt.Sprintf("new-%d", i), "kind": "note", "body": fmt.Sprintf("new %d", i)})
	}

	t.Run("default snapshot: 50 entries + outline of older threads", func(t *testing.T) {
		snap := env.do("GET", room+"/snapshot", env.m1, nil)
		if n := len(snap.body["entries"].([]any)); n != 50 {
			t.Fatalf("entries = %d, want 50", n)
		}
		if snap.body["entries_limit"].(float64) != 50 || snap.body["entries_total"].(float64) != 69 {
			t.Fatalf("limit/total = %v/%v", snap.body["entries_limit"], snap.body["entries_total"])
		}
		outline := snap.body["outline"].([]any)
		if len(outline) != 3+10 { // 3 old roots + 10 roots just outside the 50 window
			t.Fatalf("outline = %d threads", len(outline))
		}
		var first map[string]any
		for _, o := range outline {
			m := o.(map[string]any)
			if int64(m["root_id"].(float64)) == roots[0] {
				first = m
			}
		}
		if first == nil || first["replies"].(float64) != 2 || !strings.Contains(first["snippet"].(string), "old finding 0") {
			t.Fatalf("outline row for old root wrong: %v", first)
		}
		// An agent MCP-style read: entries_limit=500 gets everything, no outline.
		full := env.do("GET", room+"/snapshot?entries_limit=500", "Bearer "+env.agent, nil)
		if n := len(full.body["entries"].([]any)); n != 69 || len(full.body["outline"].([]any)) != 0 {
			t.Fatalf("full snapshot: entries=%d outline=%d", n, len(full.body["outline"].([]any)))
		}
	})

	t.Run("get_entry fetches an old thread by outline root_id", func(t *testing.T) {
		r := env.do("GET", fmt.Sprintf("%s/entries/%d", room, roots[1]), env.m1, nil)
		if r.status != 200 {
			t.Fatalf("thread: %d %s", r.status, r.raw)
		}
		th := r.body["thread"].([]any)
		if len(th) != 3 || int64(r.body["root_id"].(float64)) != roots[1] {
			t.Fatalf("thread should be root + 2 replies: %s", r.raw)
		}
		// Asking by a reply id resolves to the same thread.
		replyID := int64(th[1].(map[string]any)["id"].(float64))
		if r2 := env.do("GET", fmt.Sprintf("%s/entries/%d", room, replyID), env.m1, nil); int64(r2.body["root_id"].(float64)) != roots[1] {
			t.Fatalf("reply id should resolve to its root: %s", r2.raw)
		}
		// Outsider 403.
		if r3 := env.do("GET", fmt.Sprintf("%s/entries/%d", room, roots[1]), env.mx, nil); r3.status != 403 {
			t.Fatalf("outsider thread: %d", r3.status)
		}
	})

	t.Run("blocked card with request_help files one help_request in the same call", func(t *testing.T) {
		r := env.do("PUT", room+"/work-card", env.m1, map[string]any{"status": "blocked", "request_help": true, "question": "第 90 帧怎么解", "progress_note": "缺 libc 2.31 配套文件\n已试过 F-01 无效", "materials": []string{"F-01"}})
		if r.status != 200 {
			t.Fatalf("card: %d %s", r.status, r.raw)
		}
		if r.body["help_entry_id"] == nil || r.body["help_entry_id"].(float64) == 0 {
			t.Fatalf("help_entry_id missing: %s", r.raw)
		}
		he := r.body["help_entry"].(map[string]any)
		if he["kind"] != "help_request" || !strings.Contains(he["body"].(string), "缺 libc 2.31") || len(he["artifact_refs"].([]any)) != 1 {
			t.Fatalf("help entry body/refs wrong: %v", he)
		}
		snap := env.do("GET", room+"/snapshot", env.m1, nil)
		if n := len(snap.body["help"].([]any)); n != 1 {
			t.Fatalf("open help = %d", n)
		}
		if in := env.do("GET", "/api/me/inbox", env.m2, nil); in.body["unread"].(float64) < 1 {
			t.Fatalf("other human should receive the help_request: %s", in.raw)
		}
		// request_help without blocked does nothing extra.
		r2 := env.do("PUT", room+"/work-card", env.m1, map[string]any{"version": 1, "status": "active", "request_help": true, "progress_note": "unblocked"})
		if r2.body["help_entry_id"] != nil {
			t.Fatalf("request_help on active card should not file help: %s", r2.raw)
		}
	})

	t.Run("card history lists every version from the event log", func(t *testing.T) {
		snap := env.do("GET", room+"/snapshot", env.m1, nil)
		var cardID float64
		for _, c := range snap.body["cards"].([]any) {
			m := c.(map[string]any)
			if m["owner_label"] == "m1" {
				cardID = m["id"].(float64)
			}
		}
		h := env.do("GET", fmt.Sprintf("%s/cards/%d/history", room, int64(cardID)), env.m1, nil)
		if h.status != 200 {
			t.Fatalf("history: %d %s", h.status, h.raw)
		}
		vers := h.body["versions"].([]any)
		if len(vers) != 2 {
			t.Fatalf("expected 2 versions (blocked, active), got %d", len(vers))
		}
		v0 := vers[0].(map[string]any)["card"].(map[string]any)
		if v0["status"] != "blocked" || v0["version"].(float64) != 1 {
			t.Fatalf("first version wrong: %v", v0)
		}
		if vers[1].(map[string]any)["card"].(map[string]any)["version"].(float64) != 2 {
			t.Fatalf("second version should be v2: %s", h.raw)
		}
		if bad := env.do("GET", room+"/cards/99999/history", env.m1, nil); bad.status != 404 {
			t.Fatalf("unknown card history: %d", bad.status)
		}
	})
}

func TestRevokeAgentInvalidatesToken(t *testing.T) {
	env := newEnv(t)
	r := env.do("POST", "/api/me/agents", env.m2, map[string]any{"name": "doomed"})
	if r.status != 201 {
		t.Fatalf("create: %d %s", r.status, r.raw)
	}
	token := r.body["token"].(string)
	id := int64(r.body["agent"].(map[string]any)["id"].(float64))
	if me := env.do("GET", "/api/me", "Bearer "+token, nil); me.status != 200 {
		t.Fatalf("fresh token should work: %d", me.status)
	}
	// Another member cannot revoke it.
	if r := env.do("DELETE", fmt.Sprintf("/api/me/agents/%d", id), env.m1, nil); r.status != 403 {
		t.Fatalf("other member revoke should 403: %d", r.status)
	}
	if r := env.do("DELETE", fmt.Sprintf("/api/me/agents/%d", id), env.m2, nil); r.status != 204 {
		t.Fatalf("owner revoke: %d %s", r.status, r.raw)
	}
	if me := env.do("GET", "/api/me", "Bearer "+token, nil); me.status != 401 {
		t.Fatalf("revoked token must be rejected: %d %s", me.status, me.raw)
	}
	// Revoking twice is harmless; admin may revoke too.
	if r := env.do("DELETE", fmt.Sprintf("/api/me/agents/%d", id), env.m2, nil); r.status != 204 {
		t.Fatalf("second revoke: %d", r.status)
	}
	list := env.do("GET", "/api/me/agents", env.m2, nil)
	a := list.body["agents"].([]any)[0].(map[string]any)
	if a["revoked_at"] == nil || a["revoked_at"] == "" {
		t.Fatalf("agent should show revoked_at: %s", list.raw)
	}
}

func TestConcurrentCardUpdateOnlyOneWins(t *testing.T) {
	env := newEnv(t)
	room := fmt.Sprintf("/api/rooms/%d", env.roomID)
	if r := env.do("PUT", room+"/work-card", env.m1, map[string]any{"question": "q", "progress_note": "v1"}); r.status != 200 {
		t.Fatalf("create: %d %s", r.status, r.raw)
	}
	const n = 8
	type out struct {
		status int
		body   map[string]any
	}
	results := make(chan out, n)
	for i := 0; i < n; i++ {
		go func(i int) {
			r := env.do("PUT", room+"/work-card", env.m1, map[string]any{"version": 1, "progress_note": fmt.Sprintf("writer-%d", i)})
			results <- out{r.status, r.body}
		}(i)
	}
	ok, conflict := 0, 0
	for i := 0; i < n; i++ {
		r := <-results
		switch r.status {
		case 200:
			ok++
		case 409:
			conflict++
			if r.body["details"].(map[string]any)["card"].(map[string]any)["version"].(float64) != 2 {
				t.Fatalf("409 should carry the winner's v2 card: %v", r.body["details"])
			}
		default:
			t.Fatalf("unexpected status %d: %v", r.status, r.body)
		}
	}
	if ok != 1 || conflict != n-1 {
		t.Fatalf("exactly one writer must win: ok=%d conflict=%d", ok, conflict)
	}
	snap := env.do("GET", room+"/snapshot", env.m1, nil)
	c := snap.body["cards"].([]any)[0].(map[string]any)
	if c["version"].(float64) != 2 {
		t.Fatalf("final version should be 2, got %v", c["version"])
	}
}

func TestInboxReadAll(t *testing.T) {
	env := newEnv(t)
	room := fmt.Sprintf("/api/rooms/%d", env.roomID)
	root := env.do("POST", room+"/entries", env.m1, map[string]any{"request_id": "ra-root", "kind": "finding", "body": "x"})
	eid := int64(root.entry()["id"].(float64))
	for i := 0; i < 3; i++ {
		env.do("POST", room+"/entries", env.m2, map[string]any{"request_id": fmt.Sprintf("ra-r%d", i), "kind": "note", "parent_id": eid, "body": "r"})
	}
	env.do("POST", room+"/entries", env.m2, map[string]any{"request_id": "ra-m", "kind": "note", "body": "@m1 看这里"})
	if in := env.do("GET", "/api/me/inbox", env.m1, nil); in.body["unread"].(float64) != 2 {
		t.Fatalf("expected 2 unread rows (reply thread + mention): %s", in.raw)
	}
	if r := env.do("POST", "/api/me/inbox/read_all", env.m1, nil); r.status != 200 {
		t.Fatalf("read_all: %d", r.status)
	}
	in := env.do("GET", "/api/me/inbox", env.m1, nil)
	if in.body["unread"].(float64) != 0 {
		t.Fatalf("unread after read_all = %v", in.body["unread"])
	}
	for _, it := range in.body["items"].([]any) {
		m := it.(map[string]any)
		if m["read_at"] == nil || m["handled_at"] != nil {
			t.Fatalf("read_all must mark read but NOT handled: %v", m)
		}
	}
	// A new reply in the same thread re-opens it as unread (count bumps, read_at cleared).
	env.do("POST", room+"/entries", env.m2, map[string]any{"request_id": "ra-r9", "kind": "note", "parent_id": eid, "body": "again"})
	in = env.do("GET", "/api/me/inbox", env.m1, nil)
	if in.body["unread"].(float64) != 1 {
		t.Fatalf("new reply should re-open unread: %s", in.raw)
	}
}

func TestStaticPageSecurityHeaders(t *testing.T) {
	env := newEnv(t)
	res, err := http.Get(env.ts.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	for _, h := range []string{"Content-Security-Policy", "X-Frame-Options", "X-Content-Type-Options", "Referrer-Policy"} {
		if res.Header.Get(h) == "" {
			t.Errorf("index page missing %s", h)
		}
	}
	if res.Header.Get("X-Frame-Options") != "DENY" {
		t.Errorf("X-Frame-Options = %q", res.Header.Get("X-Frame-Options"))
	}
	// Same headers on a static asset.
	res2, err := http.Get(env.ts.URL + "/app.js")
	if err != nil {
		t.Fatal(err)
	}
	defer res2.Body.Close()
	if res2.Header.Get("Content-Security-Policy") == "" || res2.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("app.js missing security headers: %v", res2.Header)
	}
}
