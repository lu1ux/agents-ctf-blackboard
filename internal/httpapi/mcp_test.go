package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type bearerRT struct {
	token string
	base  http.RoundTripper
}

func (b bearerRT) RoundTrip(r *http.Request) (*http.Response, error) {
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.base.RoundTrip(r)
}

func TestMCPEndpoint(t *testing.T) {
	env := newEnv(t)

	t.Run("no bearer → 401; GET → 405", func(t *testing.T) {
		res, err := http.Post(env.ts.URL+"/mcp", "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 401 {
			t.Fatalf("no bearer: %d", res.StatusCode)
		}
		res2, err := http.Get(env.ts.URL + "/mcp")
		if err != nil {
			t.Fatal(err)
		}
		res2.Body.Close()
		if res2.StatusCode != 405 {
			t.Fatalf("GET /mcp: %d, want 405", res2.StatusCode)
		}
	})

	t.Run("agent connects, lists tools, calls them", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		client := mcp.NewClient(&mcp.Implementation{Name: "actfbb-test", Version: "0"}, nil)
		cs, err := client.Connect(ctx, &mcp.StreamableClientTransport{
			Endpoint:   env.ts.URL + "/mcp",
			HTTPClient: &http.Client{Transport: bearerRT{token: env.agent, base: http.DefaultTransport}},
		}, nil)
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		defer cs.Close()

		tools, err := cs.ListTools(ctx, nil)
		if err != nil {
			t.Fatalf("list tools: %v", err)
		}
		want := map[string]bool{"list_rooms": true, "get_room_snapshot": true, "list_events": true, "get_entry": true,
			"get_card_history": true, "upsert_work_card": true, "publish_entry": true, "claim_help": true,
			"put_artifact": true, "get_artifact": true, "get_inbox": true, "mark_handled": true, "heartbeat": true}
		got := map[string]bool{}
		for _, tl := range tools.Tools {
			got[tl.Name] = true
		}
		if len(got) != len(want) {
			t.Fatalf("tools = %v, want %v", got, want)
		}
		for n := range want {
			if !got[n] {
				t.Fatalf("missing tool %s in %v", n, got)
			}
		}

		// list_rooms
		var rooms struct {
			Rooms []struct {
				ID    int64  `json:"id"`
				Title string `json:"title"`
			} `json:"rooms"`
		}
		call(t, ctx, cs, "list_rooms", map[string]any{}, &rooms)
		if len(rooms.Rooms) != 1 || rooms.Rooms[0].Title != "room" {
			t.Fatalf("list_rooms = %+v", rooms)
		}

		// upsert_work_card → v1
		var card struct {
			Card struct {
				ID      int64  `json:"id"`
				Version int64  `json:"version"`
				Owner   string `json:"owner_label"`
			} `json:"card"`
			Overlap struct {
				Cards []any `json:"cards"`
			} `json:"overlap"`
		}
		call(t, ctx, cs, "upsert_work_card", map[string]any{"room_id": env.roomID, "question": "哪些帧时长异常", "materials": []string{"F-01"}}, &card)
		if card.Card.Version != 1 || card.Card.Owner != "m1/recon" {
			t.Fatalf("card = %+v", card.Card)
		}
		// stale version → note + current card, not an error
		var stale struct {
			Note string `json:"note"`
			Card struct {
				Version int64 `json:"version"`
			} `json:"card"`
		}
		call(t, ctx, cs, "upsert_work_card", map[string]any{"room_id": env.roomID, "version": 9, "progress_note": "x"}, &stale)
		if stale.Note == "" || stale.Card.Version != 1 {
			t.Fatalf("stale = %+v", stale)
		}

		// publish_entry as the agent, @m2 → delivered_to has m2
		var pub struct {
			Result struct {
				Entry struct {
					ID         int64  `json:"id"`
					AuthorType string `json:"author_type"`
				} `json:"entry"`
				DeliveredTo []struct {
					Label string `json:"label"`
					Kind  string `json:"kind"`
				} `json:"delivered_to"`
				Replayed bool `json:"replayed"`
			} `json:"result"`
		}
		call(t, ctx, cs, "publish_entry", map[string]any{"room_id": env.roomID, "request_id": "mcp-1", "kind": "finding", "body": "@m2 agent 发现"}, &pub)
		if pub.Result.Entry.AuthorType != "agent" || len(pub.Result.DeliveredTo) != 1 || pub.Result.DeliveredTo[0].Label != "m2" {
			t.Fatalf("publish = %+v", pub.Result)
		}
		// replay same request_id
		call(t, ctx, cs, "publish_entry", map[string]any{"room_id": env.roomID, "request_id": "mcp-1", "kind": "finding", "body": "@m2 agent 发现"}, &pub)
		if !pub.Result.Replayed {
			t.Fatalf("second call should replay")
		}

		// get_entry: the thread of the agent's own finding; get_card_history: versions of its card.
		var thread struct {
			Thread []struct {
				ID int64 `json:"id"`
			} `json:"thread"`
			RootID int64 `json:"root_id"`
		}
		call(t, ctx, cs, "get_entry", map[string]any{"room_id": env.roomID, "entry_id": pub.Result.Entry.ID}, &thread)
		if thread.RootID != pub.Result.Entry.ID || len(thread.Thread) != 1 {
			t.Fatalf("get_entry = %+v", thread)
		}
		var hist struct {
			Versions []struct {
				Card struct {
					Version int64 `json:"version"`
				} `json:"card"`
			} `json:"versions"`
		}
		call(t, ctx, cs, "get_card_history", map[string]any{"room_id": env.roomID, "card_id": card.Card.ID}, &hist)
		if len(hist.Versions) == 0 || hist.Versions[len(hist.Versions)-1].Card.Version != 1 {
			t.Fatalf("get_card_history = %+v", hist)
		}
		// blocked + request_help files a help request in the same call.
		var blocked struct {
			HelpEntryID int64 `json:"help_entry_id"`
			HelpEntry   struct {
				Kind string `json:"kind"`
			} `json:"help_entry"`
		}
		call(t, ctx, cs, "upsert_work_card", map[string]any{"room_id": env.roomID, "version": 1, "status": "blocked", "question": "卡在哪", "progress_note": "缺 F-02", "request_help": true}, &blocked)
		if blocked.HelpEntryID == 0 || blocked.HelpEntry.Kind != "help_request" {
			t.Fatalf("request_help did not file help: %+v", blocked)
		}

		// put_artifact + get_artifact round trip (base64 of "hello")
		var put struct {
			Result struct {
				Artifact struct {
					Label string `json:"label"`
				} `json:"artifact"`
			} `json:"result"`
		}
		call(t, ctx, cs, "put_artifact", map[string]any{"room_id": env.roomID, "request_id": "up-mcp", "filename": "h.txt", "data_b64": "aGVsbG8="}, &put)
		if put.Result.Artifact.Label != "F-01" && put.Result.Artifact.Label != "F-02" {
			t.Fatalf("label = %q", put.Result.Artifact.Label)
		}
		var get struct {
			DataB64 string `json:"data_b64"`
		}
		call(t, ctx, cs, "get_artifact", map[string]any{"room_id": env.roomID, "label": put.Result.Artifact.Label}, &get)
		if get.DataB64 != "aGVsbG8=" {
			t.Fatalf("get_artifact data = %q", get.DataB64)
		}

		// heartbeat
		var hb struct {
			InboxUnread int `json:"inbox_unread"`
		}
		call(t, ctx, cs, "heartbeat", map[string]any{"client_id": "test-run-1"}, &hb)
		if hb.InboxUnread != 0 {
			t.Fatalf("agent inbox unread = %d, want 0", hb.InboxUnread)
		}

		// m2 replies to the agent's entry → agent get_inbox shows it
		env.do("POST", fmt.Sprintf("/api/rooms/%d/entries", env.roomID), env.m2, map[string]any{"request_id": "r-m2", "kind": "note", "parent_id": pub.Result.Entry.ID, "body": "人类回复"})
		var inbox struct {
			Page struct {
				Items []struct {
					ID   int64  `json:"id"`
					Kind string `json:"kind"`
				} `json:"items"`
				Unread int `json:"unread"`
			} `json:"page"`
		}
		call(t, ctx, cs, "get_inbox", map[string]any{}, &inbox)
		if inbox.Page.Unread != 1 || len(inbox.Page.Items) != 1 {
			t.Fatalf("inbox = %+v", inbox.Page)
		}
		var handled struct {
			Item struct {
				HandledAt string `json:"handled_at"`
			} `json:"item"`
		}
		call(t, ctx, cs, "mark_handled", map[string]any{"inbox_id": inbox.Page.Items[0].ID}, &handled)
		if handled.Item.HandledAt == "" {
			t.Fatalf("mark_handled did not stamp: %+v", handled)
		}
	})
}

func call(t *testing.T, ctx context.Context, cs *mcp.ClientSession, name string, args map[string]any, out any) {
	t.Helper()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if res.IsError {
		msgs := []string{}
		for _, c := range res.Content {
			if tc, ok := c.(*mcp.TextContent); ok {
				msgs = append(msgs, tc.Text)
			}
		}
		t.Fatalf("%s: tool error: %s", name, strings.Join(msgs, " | "))
	}
	if res.StructuredContent == nil {
		t.Fatalf("%s: no structured content", name)
	}
	raw, _ := json.Marshal(res.StructuredContent)
	if err := json.Unmarshal(raw, out); err != nil {
		t.Fatalf("%s: decode: %v (%s)", name, err, raw)
	}
}
