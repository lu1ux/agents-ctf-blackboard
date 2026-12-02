// Package hub is the in-memory SSE fan-out registry. Subscriptions are keyed
// by room (every event in that room) or by principal (personal wakes).
// Publishing never blocks: a subscriber whose buffer is full is dropped and
// expected to reconnect and replay from its last event id.
package hub

import (
	"sync"
	"sync/atomic"
)

// Event is one pushed frame. Data is pre-marshalled JSON.
type Event struct {
	RoomID int64
	Seq    int64
	Type   string
	Data   []byte
}

// Sub is one subscriber's buffered channel.
type Sub struct {
	Key     string // "room:<id>" or a principal key
	RoomID  int64  // 0 for principal subscriptions
	Ch      chan Event
	done    chan struct{}
	once    sync.Once
	dropped atomic.Bool
}

// Close releases the subscriber; safe to call more than once.
func (s *Sub) Close() { s.once.Do(func() { close(s.done) }) }

// Done is closed when the subscriber must stop (client gone or dropped).
func (s *Sub) Done() <-chan struct{} { return s.done }

// Dropped reports whether the hub evicted this subscriber for being slow.
func (s *Sub) Dropped() bool { return s.dropped.Load() }

// Hub holds all live subscriptions.
type Hub struct {
	mu          sync.Mutex
	byRoom      map[int64]map[*Sub]struct{}
	byPrincipal map[string]map[*Sub]struct{}

	// presence, when set, is called (outside the lock) whenever a principal
	// key transitions between offline and online, so rooms can refresh
	// their "who is online" roster without polling.
	presence func(key string, online bool)
}

// New builds an empty hub.
func New() *Hub {
	return &Hub{byRoom: map[int64]map[*Sub]struct{}{}, byPrincipal: map[string]map[*Sub]struct{}{}}
}

// SetPresenceHook installs the online/offline transition callback.
func (h *Hub) SetPresenceHook(fn func(key string, online bool)) {
	h.mu.Lock()
	h.presence = fn
	h.mu.Unlock()
}

// SubscribeRoom registers for every event of a room.
func (h *Hub) SubscribeRoom(roomID int64) *Sub {
	s := &Sub{Key: "room", RoomID: roomID, Ch: make(chan Event, 64), done: make(chan struct{})}
	h.mu.Lock()
	defer h.mu.Unlock()
	set := h.byRoom[roomID]
	if set == nil {
		set = map[*Sub]struct{}{}
		h.byRoom[roomID] = set
	}
	set[s] = struct{}{}
	return s
}

// SubscribePrincipal registers for personal wakes addressed to key.
func (h *Hub) SubscribePrincipal(key string) *Sub {
	s := &Sub{Key: key, Ch: make(chan Event, 64), done: make(chan struct{})}
	h.mu.Lock()
	set := h.byPrincipal[key]
	wasOffline := len(set) == 0
	if set == nil {
		set = map[*Sub]struct{}{}
		h.byPrincipal[key] = set
	}
	set[s] = struct{}{}
	hook := h.presence
	h.mu.Unlock()
	if wasOffline && hook != nil {
		hook(key, true)
	}
	return s
}

// Unsubscribe removes s from the hub (idempotent).
func (h *Hub) Unsubscribe(s *Sub) {
	s.Close()
	h.mu.Lock()
	if s.RoomID != 0 {
		if set := h.byRoom[s.RoomID]; set != nil {
			delete(set, s)
			if len(set) == 0 {
				delete(h.byRoom, s.RoomID)
			}
		}
		h.mu.Unlock()
		return
	}
	nowOffline := false
	if set := h.byPrincipal[s.Key]; set != nil {
		delete(set, s)
		if len(set) == 0 {
			delete(h.byPrincipal, s.Key)
			nowOffline = true
		}
	}
	hook := h.presence
	h.mu.Unlock()
	if nowOffline && hook != nil {
		hook(s.Key, false)
	}
}

// PublishRoom fans an event out to every subscriber of the room.
func (h *Hub) PublishRoom(roomID int64, ev Event) {
	h.mu.Lock()
	subs := make([]*Sub, 0, len(h.byRoom[roomID]))
	for s := range h.byRoom[roomID] {
		subs = append(subs, s)
	}
	h.mu.Unlock()
	for _, s := range subs {
		offer(s, ev)
	}
}

// PublishPrincipal sends a personal wake to every stream of that principal
// (a user may have several tabs; an agent may have several sessions).
func (h *Hub) PublishPrincipal(key string, ev Event) {
	h.mu.Lock()
	subs := make([]*Sub, 0, len(h.byPrincipal[key]))
	for s := range h.byPrincipal[key] {
		subs = append(subs, s)
	}
	h.mu.Unlock()
	for _, s := range subs {
		offer(s, ev)
	}
}

// OnlinePrincipals returns the set of principal keys with a live stream.
func (h *Hub) OnlinePrincipals() map[string]bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make(map[string]bool, len(h.byPrincipal))
	for k, set := range h.byPrincipal {
		if len(set) > 0 {
			out[k] = true
		}
	}
	return out
}

// RoomAudience counts live subscribers of a room (used in logs only).
func (h *Hub) RoomAudience(roomID int64) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.byRoom[roomID])
}

func offer(s *Sub, ev Event) {
	select {
	case <-s.done:
		return
	default:
	}
	select {
	case s.Ch <- ev:
	default:
		// Slow consumer: evict rather than block the publisher. The client
		// reconnects with Last-Event-ID and replays what it missed.
		s.dropped.Store(true)
		s.Close()
	}
}

// CloseAll drops every subscriber (server shutdown).
func (h *Hub) CloseAll() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, set := range h.byRoom {
		for s := range set {
			s.Close()
		}
	}
	for _, set := range h.byPrincipal {
		for s := range set {
			s.Close()
		}
	}
	h.byRoom = map[int64]map[*Sub]struct{}{}
	h.byPrincipal = map[string]map[*Sub]struct{}{}
}
