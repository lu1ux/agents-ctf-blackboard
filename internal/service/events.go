package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"strconv"

	"agents-ctf-blackboard/internal/auth"
	"agents-ctf-blackboard/internal/hub"
	"agents-ctf-blackboard/internal/store"
)

// actorOf maps a principal to row stamps.
func actorOf(p auth.Principal) store.Actor {
	t, uid, aid := p.Actor()
	return store.Actor{Type: t, UserID: uid, AgentID: aid}
}

// beginRoomTx opens an IMMEDIATE transaction, loads the room and enforces
// archive + membership. Caller must defer tx.Rollback().
func (s *Service) beginRoomTx(ctx context.Context, p auth.Principal, roomID int64) (*sql.Tx, *store.Room, error) {
	tx, err := s.st.Begin(ctx)
	if err != nil {
		return nil, nil, err
	}
	room, err := store.RoomByID(ctx, tx, roomID)
	if err != nil {
		tx.Rollback()
		return nil, nil, wrapStore(err, "房间不存在", "冲突", "无权")
	}
	if room.ArchivedAt != "" {
		tx.Rollback()
		return nil, nil, BadRequest("房间已归档")
	}
	if !p.CanAccessCompetition(room.CompetitionID) {
		tx.Rollback()
		return nil, nil, Forbidden("你不在这个比赛里")
	}
	return tx, room, nil
}

// emit appends an event inside the transaction.
func emit(ctx context.Context, tx *sql.Tx, roomID int64, typ string, a store.Actor, payload any) (*store.Event, error) {
	return store.AppendEvent(ctx, tx, roomID, typ, a, payload)
}

// fanoutRoom pushes a committed event to every room subscriber.
func (s *Service) fanoutRoom(ev *store.Event) {
	s.hub.PublishRoom(ev.RoomID, hub.Event{RoomID: ev.RoomID, Seq: ev.Seq, Type: ev.Type, Data: ev.Payload})
}

// wake pushes a personal hint to a recipient's streams. It carries the room
// seq so an agent knows which cursor to catch up to.
func (s *Service) wake(r store.Recipient, roomID, seq int64, kind string, entryID int64) {
	data, _ := json.Marshal(map[string]any{"room_id": roomID, "seq": seq, "kind": kind, "entry_id": entryID})
	key := "u:" + itoa(r.UserID)
	if r.Type == auth.KindAgent {
		key = "a:" + itoa(r.AgentID)
	}
	s.hub.PublishPrincipal(key, hub.Event{RoomID: roomID, Seq: seq, Type: "wake", Data: data})
}

func itoa(v int64) string { return strconv.FormatInt(v, 10) }
