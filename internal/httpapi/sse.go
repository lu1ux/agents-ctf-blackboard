package httpapi

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	sseReplayMax = 500 // behind by more than this → send reset and let the client refetch
	ssePingEvery = 25 * time.Second
	sseWriteWait = 10 * time.Second
)

// sseWriter frames Server-Sent Events and flushes each one.
type sseWriter struct {
	w  http.ResponseWriter
	rc *http.ResponseController
}

func newSSE(w http.ResponseWriter) *sseWriter {
	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache, no-store")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no") // nginx; Caddy uses flush_interval
	w.WriteHeader(http.StatusOK)
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Now().Add(sseWriteWait))
	return &sseWriter{w: w, rc: rc}
}

func (s *sseWriter) event(id int64, name string, data any) error {
	var payload []byte
	switch d := data.(type) {
	case []byte:
		payload = d
	case string:
		payload = []byte(d)
	default:
		b, err := json.Marshal(data)
		if err != nil {
			return err
		}
		payload = b
	}
	var b strings.Builder
	if id > 0 {
		fmt.Fprintf(&b, "id: %d\n", id)
	}
	if name != "" {
		fmt.Fprintf(&b, "event: %s\n", name)
	}
	// Data may contain newlines; SSE requires one "data:" per line.
	for _, line := range strings.Split(string(payload), "\n") {
		b.WriteString("data: ")
		b.WriteString(line)
		b.WriteByte('\n')
	}
	b.WriteByte('\n')
	_ = s.rc.SetWriteDeadline(time.Now().Add(sseWriteWait))
	if _, err := io.WriteString(s.w, b.String()); err != nil {
		return err
	}
	return s.rc.Flush()
}

func (s *sseWriter) comment(text string) error {
	_ = s.rc.SetWriteDeadline(time.Now().Add(sseWriteWait))
	if _, err := io.WriteString(s.w, ": "+text+"\n\n"); err != nil {
		return err
	}
	return s.rc.Flush()
}

// afterCursor resolves the replay cursor from Last-Event-ID or ?after=.
func afterCursor(r *http.Request) int64 {
	if v := strings.TrimSpace(r.Header.Get("Last-Event-ID")); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n >= 0 {
			return n
		}
	}
	if v := r.URL.Query().Get("after"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n >= 0 {
			return n
		}
	}
	return -1 // -1 → start from "now" (no replay)
}

// handleRoomStream serves every event of one room: hello → (reset)? → replay
// → live. Subscribe happens BEFORE the replay read so no event can slip
// between the two; buffered duplicates are skipped by seq.
func (s *Server) handleRoomStream(w http.ResponseWriter, r *http.Request) error {
	p, _ := Principal(r.Context())
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	room, err := s.svc.AuthorizeRoom(r.Context(), p, id)
	if err != nil {
		return err
	}
	after := afterCursor(r)

	sub := s.svc.Hub().SubscribeRoom(id)
	defer s.svc.Hub().Unsubscribe(sub)

	out := newSSE(w)
	if err := out.event(0, "hello", map[string]any{"room_id": id, "last_seq": room.LastSeq, "server_time": time.Now().UTC().Format(time.RFC3339)}); err != nil {
		return nil // client gone
	}

	if after >= 0 && room.LastSeq-after > sseReplayMax {
		// Too far behind: tell the client to refetch a snapshot and continue live.
		if err := out.event(room.LastSeq, "reset", map[string]any{"last_seq": room.LastSeq}); err != nil {
			return nil
		}
		after = room.LastSeq
	}

	last := after
	if after >= 0 {
		events, _, err := s.svc.ListEvents(r.Context(), p, id, after, 1000)
		if err != nil {
			return err
		}
		for _, ev := range events {
			if err := out.event(ev.Seq, ev.Type, ev.Payload); err != nil {
				return nil
			}
			last = ev.Seq
		}
	}

	// Drain anything the subscription buffered during the replay read.
	for {
		select {
		case ev := <-sub.Ch:
			if ev.Seq > last {
				if err := out.event(ev.Seq, ev.Type, ev.Data); err != nil {
					return nil
				}
				last = ev.Seq
			}
		default:
			goto live
		}
	}

live:
	ticker := time.NewTicker(ssePingEvery)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return nil
		case <-sub.Done():
			// Evicted for being slow: close so the browser reconnects with Last-Event-ID.
			_ = out.comment("slow")
			return nil
		case <-ticker.C:
			if err := out.comment("ping"); err != nil {
				return nil
			}
		case ev := <-sub.Ch:
			if err := out.event(ev.Seq, ev.Type, ev.Data); err != nil {
				return nil
			}
		}
	}
}

// handleMeStream is the personal channel: inbox wakes and announcements.
// No replay — wakes are hints; clients pull /api/me/inbox or /events.
func (s *Server) handleMeStream(w http.ResponseWriter, r *http.Request) error {
	p, _ := Principal(r.Context())
	sub := s.svc.Hub().SubscribePrincipal(p.Key())
	defer s.svc.Hub().Unsubscribe(sub)

	out := newSSE(w)
	unread, err := s.svc.UnreadCount(r.Context(), p)
	if err != nil {
		return err
	}
	if err := out.event(0, "hello", map[string]any{"unread": unread, "server_time": time.Now().UTC().Format(time.RFC3339)}); err != nil {
		return nil
	}
	ticker := time.NewTicker(ssePingEvery)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return nil
		case <-sub.Done():
			_ = out.comment("slow")
			return nil
		case <-ticker.C:
			if err := out.comment("ping"); err != nil {
				return nil
			}
		case ev := <-sub.Ch:
			if err := out.event(0, ev.Type, ev.Data); err != nil {
				return nil
			}
		}
	}
}
