package service

import (
	"context"
	"database/sql"
	"sort"
	"strings"

	"agents-ctf-blackboard/internal/auth"
	"agents-ctf-blackboard/internal/mentions"
	"agents-ctf-blackboard/internal/store"
)

// Phase-5 seams used by PublishEntry and UpsertWorkCard.

// mentionResult is what the mention resolver found in a body.
type mentionResult struct {
	Recipients []store.Recipient
	Unresolved []string
}

// participantsFor loads every addressable participant of a competition.
func participantsFor(ctx context.Context, q store.Querier, competitionID int64) ([]mentions.Participant, error) {
	users, err := store.ListHumanMembers(ctx, q, competitionID)
	if err != nil {
		return nil, err
	}
	agents, err := store.ListActiveAgents(ctx, q, competitionID)
	if err != nil {
		return nil, err
	}
	owners := map[int64]string{}
	for _, u := range users {
		owners[u.ID] = u.DisplayName
	}
	out := make([]mentions.Participant, 0, len(users)+len(agents))
	for _, u := range users {
		out = append(out, mentions.Participant{Type: "user", ID: u.ID, DisplayName: u.DisplayName})
	}
	for _, a := range agents {
		out = append(out, mentions.Participant{Type: "agent", ID: a.ID, OwnerUserID: a.OwnerUserID,
			AgentName: a.Name, OwnerDisplayName: owners[a.OwnerUserID]})
	}
	return out, nil
}

// resolveMentions scans body for @昵称 / @昵称/agent and maps hits to
// inbox recipients.
func (s *Service) resolveMentions(ctx context.Context, tx *sql.Tx, room *store.Room, body string) mentionResult {
	res := mentionResult{Recipients: []store.Recipient{}, Unresolved: []string{}}
	parts, err := participantsFor(ctx, tx, room.CompetitionID)
	if err != nil {
		return res
	}
	r := mentions.Resolve(body, parts)
	for _, h := range r.Hits {
		if h.Type == auth.KindAgent {
			res.Recipients = append(res.Recipients, store.Recipient{Type: auth.KindAgent, UserID: h.OwnerUserID, AgentID: h.ID})
		} else {
			res.Recipients = append(res.Recipients, store.Recipient{Type: auth.KindUser, UserID: h.ID})
		}
	}
	res.Unresolved = r.Unresolved
	return res
}

// helpAudience: a help request with an @mention goes only to the mentioned;
// without any, every other human member of the competition is asked.
func (s *Service) helpAudience(ctx context.Context, tx *sql.Tx, room *store.Room, existing []Delivery, self store.Recipient) []store.Recipient {
	for _, d := range existing {
		if d.Kind == "mention" {
			return nil
		}
	}
	members, err := store.ListHumanMembers(ctx, tx, room.CompetitionID)
	if err != nil {
		return nil
	}
	var out []store.Recipient
	for _, u := range members {
		r := store.Recipient{Type: auth.KindUser, UserID: u.ID}
		if !sameRecipient(r, self) {
			out = append(out, r)
		}
	}
	return out
}

// ---------------------------------------------------------- overlap hints

const (
	overlapJaccard = 0.34
	overlapMinHit  = 2
	overlapMax     = 5
)

var stopwords = map[string]bool{
	"的": true, "了": true, "是": true, "在": true, "和": true, "与": true, "有": true, "个": true, "我": true, "你": true,
	"什么": true, "怎么": true, "如何": true, "是否": true, "哪些": true, "这个": true, "那个": true,
	"the": true, "a": true, "an": true, "is": true, "are": true, "to": true, "of": true, "in": true, "on": true,
	"for": true, "and": true, "or": true, "with": true, "by": true, "at": true, "from": true, "that": true, "this": true,
}

// tokens splits text into a set of comparison tokens: CJK bigrams and ASCII
// words (len ≥ 2), lowercased, stopwords removed.
func tokens(text string) map[string]bool {
	out := map[string]bool{}
	var word strings.Builder
	flush := func() {
		if word.Len() >= 2 {
			w := strings.ToLower(word.String())
			if !stopwords[w] {
				out[w] = true
			}
		}
		word.Reset()
	}
	runes := []rune(strings.ToLower(text))
	var prevCJK rune
	for _, r := range runes {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_':
			word.WriteRune(r)
			prevCJK = 0
		case isCJK(r):
			flush()
			if prevCJK != 0 {
				bigram := string([]rune{prevCJK, r})
				if !stopwords[bigram] {
					out[bigram] = true
				}
			}
			prevCJK = r
		default:
			flush()
			prevCJK = 0
		}
	}
	flush()
	return out
}

func isCJK(r rune) bool {
	return r >= 0x4E00 && r <= 0x9FFF || r >= 0x3400 && r <= 0x4DBF || r >= 0xF900 && r <= 0xFAFF
}

func jaccard(a, b map[string]bool) (float64, int) {
	inter := 0
	for k := range a {
		if b[k] {
			inter++
		}
	}
	union := len(a) + len(b) - inter
	if union == 0 {
		return 0, 0
	}
	return float64(inter) / float64(union), inter
}

func intersect(a, b []string) []string {
	set := map[string]bool{}
	for _, s := range b {
		set[s] = true
	}
	var out []string
	for _, s := range a {
		if set[s] {
			out = append(out, s)
		}
	}
	return out
}

// overlapHints computes advisory overlaps for a just-updated card: other
// active cards sharing materials or asking a similar question, plus
// artifacts the card seems to reference or that look related.
func (s *Service) overlapHints(ctx context.Context, roomID int64, card *store.WorkCard) *OverlapHints {
	hints := &OverlapHints{Cards: []CardHint{}, Artifacts: []ArtifactHint{}}
	others, err := store.ActiveCardsForOverlap(ctx, s.db(), roomID, card.ID)
	if err != nil {
		return hints
	}
	qToks := tokens(card.Question)
	for _, c := range others {
		if shared := intersect(card.Materials, c.Materials); len(shared) > 0 {
			hints.Cards = append(hints.Cards, CardHint{Card: c, Reason: "shared_artifact", Shared: shared, Score: 1})
			continue
		}
		if score, n := jaccard(qToks, tokens(c.Question)); score >= overlapJaccard && n >= overlapMinHit {
			hints.Cards = append(hints.Cards, CardHint{Card: c, Reason: "similar_question", Score: score})
		}
	}
	sort.SliceStable(hints.Cards, func(i, j int) bool { return hints.Cards[i].Score > hints.Cards[j].Score })
	if len(hints.Cards) > overlapMax {
		hints.Cards = hints.Cards[:overlapMax]
	}

	arts, err := store.ListArtifacts(ctx, s.db(), roomID)
	if err != nil {
		return hints
	}
	text := card.Question + "\n" + card.ExpectedOutput + "\n" + card.ProgressNote
	textToks := tokens(text)
	myMats := map[string]bool{}
	for _, m := range card.Materials {
		myMats[m] = true
	}
	latest := map[string]store.Artifact{}
	for _, a := range arts {
		if cur, ok := latest[a.Label]; !ok || a.Version > cur.Version {
			latest[a.Label] = a
		}
	}
	for _, a := range latest {
		if myMats[a.Label] {
			continue
		}
		switch {
		case strings.Contains(text, a.Label):
			hints.Artifacts = append(hints.Artifacts, ArtifactHint{Artifact: a, Reason: "referenced"})
		case len(intersect(keys(textToks), keys(tokens(a.Note+" "+a.Filename)))) >= overlapMinHit:
			hints.Artifacts = append(hints.Artifacts, ArtifactHint{Artifact: a, Reason: "related"})
		}
	}
	if len(hints.Artifacts) > overlapMax {
		hints.Artifacts = hints.Artifacts[:overlapMax]
	}
	return hints
}

func keys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
