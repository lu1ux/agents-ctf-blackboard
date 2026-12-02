package service

import (
	"context"

	"agents-ctf-blackboard/internal/auth"
	"agents-ctf-blackboard/internal/store"
)

// UnreadCount is the caller's open, unread inbox row count.
func (s *Service) UnreadCount(ctx context.Context, p auth.Principal) (int, error) {
	return store.UnreadInboxCount(ctx, s.db(), recipientOf(p))
}

// InboxPage is the recipient's inbox.
type InboxPage struct {
	Items  []store.InboxItem `json:"items"`
	Unread int               `json:"unread"`
}

// GetInbox lists the caller's items.
func (s *Service) GetInbox(ctx context.Context, p auth.Principal, includeHandled bool, limit int) (*InboxPage, error) {
	r := recipientOf(p)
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

// MarkRead stamps one item read.
func (s *Service) MarkRead(ctx context.Context, p auth.Principal, id int64) (*store.InboxItem, error) {
	r := recipientOf(p)
	if err := store.MarkInboxRead(ctx, s.db(), r, id, store.Now()); err != nil {
		return nil, wrapStore(err, "收件箱条目不存在", "冲突", "无权")
	}
	it, err := store.InboxOwnedBy(ctx, s.db(), r, id)
	if err != nil {
		return nil, wrapStore(err, "收件箱条目不存在", "冲突", "无权")
	}
	return it, nil
}

// MarkHandled stamps one item read + handled; the thread opens a fresh row
// on its next delivery.
func (s *Service) MarkHandled(ctx context.Context, p auth.Principal, id int64) (*store.InboxItem, error) {
	r := recipientOf(p)
	if err := store.MarkInboxHandled(ctx, s.db(), r, id, store.Now()); err != nil {
		return nil, wrapStore(err, "收件箱条目不存在", "冲突", "无权")
	}
	it, err := store.InboxOwnedBy(ctx, s.db(), r, id)
	if err != nil {
		return nil, wrapStore(err, "收件箱条目不存在", "冲突", "无权")
	}
	return it, nil
}

// MarkAllRead clears the unread badge.
func (s *Service) MarkAllRead(ctx context.Context, p auth.Principal) error {
	return store.MarkAllInboxRead(ctx, s.db(), recipientOf(p), store.Now())
}
