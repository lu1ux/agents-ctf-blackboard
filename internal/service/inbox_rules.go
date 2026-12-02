package service

import (
	"context"

	"agents-ctf-blackboard/internal/auth"
	"agents-ctf-blackboard/internal/store"
)

// The three independent delivery actions:
//  1. record to room   — always (entry row + room event)
//  2. deliver to inbox — only for the recipients computed here
//  3. wake             — only for inbox recipients (never for plain updates)
//
// Normal updates (work cards, plain findings/questions/notes) stop at #1.

// Delivery is one inbox recipient and the kind it will see.
type Delivery struct {
	R    store.Recipient
	Kind string
}

// DeliveryInfo is the recipient as reported back to the author.
type DeliveryInfo struct {
	Type    string `json:"type"`
	UserID  int64  `json:"user_id"`
	AgentID int64  `json:"agent_id"`
	Label   string `json:"label"`
	Kind    string `json:"kind"`
}

func authorRecipient(e *store.Entry) store.Recipient {
	return store.Recipient{Type: e.AuthorType, UserID: e.AuthorUserID, AgentID: e.AuthorAgentID}
}

func sameRecipient(a, b store.Recipient) bool {
	return a.Type == b.Type && a.UserID == b.UserID && a.AgentID == b.AgentID
}

func addDelivery(out []Delivery, r store.Recipient, kind string, self store.Recipient) []Delivery {
	if sameRecipient(r, self) {
		return out
	}
	for _, d := range out {
		if sameRecipient(d.R, r) {
			return out
		}
	}
	return append(out, Delivery{R: r, Kind: kind})
}

// deliveriesForEntry computes inbox recipients for a new entry. Mentions
// (phase 5) are appended by the caller via addMentionDeliveries.
func deliveriesForEntry(e *store.Entry, parent *store.Entry, self store.Recipient) []Delivery {
	var out []Delivery
	if parent == nil {
		return out
	}
	if e.Kind == "review" {
		return addDelivery(out, authorRecipient(parent), "review", self)
	}
	if e.Kind == "help_request" || e.Kind == "handoff" {
		return out // no implicit parent delivery; @mentions / broadcast decide
	}
	return addDelivery(out, authorRecipient(parent), "reply", self)
}

// describe turns deliveries into the response shape using the tx's views.
func describe(ctx context.Context, q store.Querier, ds []Delivery) []DeliveryInfo {
	out := make([]DeliveryInfo, 0, len(ds))
	for _, d := range ds {
		info := DeliveryInfo{Type: d.R.Type, UserID: d.R.UserID, AgentID: d.R.AgentID, Kind: d.Kind}
		if u, err := store.UserByID(ctx, q, d.R.UserID); err == nil {
			info.Label = u.DisplayName
		}
		if d.R.Type == auth.KindAgent && d.R.AgentID != 0 {
			if a, err := store.AgentByID(ctx, q, d.R.AgentID); err == nil {
				info.Label += "/" + a.Name
			}
		}
		out = append(out, info)
	}
	return out
}
