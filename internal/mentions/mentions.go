// Package mentions parses "@昵称" and "@昵称/agent" tokens out of entry
// bodies and resolves them against a room's participants. Hand-rolled rune
// scanner, no regexp — same spirit as the reference project's validators.
//
// Grammar:
//
//	mention  := "@" name [ "/" agent ]
//	name     := namechar { namechar }            (unicode letters/digits/_ - .)
//	agent    := agentchar { agentchar }          ([A-Za-z0-9_-])
//
// "@" must start the text or follow whitespace or one of ( ( 【 [ ， , ； ; ： :
// so emails like a@b.c are never mentions. Unresolvable tokens are reported
// back, never rejected.
package mentions

import (
	"strconv"
	"strings"
	"unicode"
)

// Participant is one addressable member or agent in a competition.
type Participant struct {
	Type             string // "user" | "agent"
	ID               int64  // user id or agent id
	OwnerUserID      int64  // for agents: the human behind it
	DisplayName      string // for users
	AgentName        string // for agents
	OwnerDisplayName string // for agents
}

// Result of resolving a body.
type Result struct {
	Hits       []Participant
	Unresolved []string
}

var boundary = map[rune]bool{
	'(': true, '（': true, '[': true, '【': true, '{': true,
	',': true, '，': true, ';': true, '；': true, ':': true, '：': true,
	'"': true, '“': true, '”': true, '\'': true, '`': true, '\n': true, '\t': true, ' ': true,
	'=': true, '>': true, '|': true, '/': true, '-': true, '#': true, '+': true, '*': true,
}

// Token is one raw mention found by Scan.
type Token struct {
	Raw    string // "@张三/recon" as written (without surrounding punctuation)
	Name   string
	Agent  string // empty for plain @name
	HasSvc bool   // a "/" was present
}

// Scan extracts candidate tokens from body.
func Scan(body string) []Token {
	runes := []rune(body)
	var out []Token
	for i := 0; i < len(runes); i++ {
		if runes[i] != '@' {
			continue
		}
		if i > 0 && !boundary[runes[i-1]] {
			continue // e.g. a@b.c
		}
		j := i + 1
		start := j
		for j < len(runes) && isNameRune(runes[j]) {
			j++
		}
		name := string(runes[start:j])
		if name == "" {
			continue
		}
		tok := Token{Name: name}
		if j < len(runes) && runes[j] == '/' {
			tok.HasSvc = true
			k := j + 1
			for k < len(runes) && isAgentRune(runes[k]) {
				k++
			}
			tok.Agent = string(runes[j+1 : k])
			j = k
		}
		tok.Raw = string(runes[i:j])
		out = append(out, tok)
		i = j - 1
	}
	return out
}

// Resolve maps tokens to participants. A trailing "." / "-" / "_" on a name
// is treated as sentence punctuation when the trimmed form matches.
func Resolve(body string, participants []Participant) Result {
	res := Result{Hits: []Participant{}, Unresolved: []string{}}
	seenHit := map[string]bool{}
	seenUnres := map[string]bool{}
	for _, tok := range Scan(body) {
		if p, ok := lookup(tok, participants); ok {
			key := p.Type + ":" + strconv.FormatInt(p.ID, 10)
			if !seenHit[key] {
				seenHit[key] = true
				res.Hits = append(res.Hits, p)
			}
			continue
		}
		// Try trimming trailing punctuation from the name.
		trimmed := tok
		trimmed.Name = strings.TrimRight(tok.Name, ".-_")
		if trimmed.Name != "" && trimmed.Name != tok.Name {
			if p, ok := lookup(trimmed, participants); ok {
				key := p.Type + ":" + strconv.FormatInt(p.ID, 10)
				if !seenHit[key] {
					seenHit[key] = true
					res.Hits = append(res.Hits, p)
				}
				continue
			}
		}
		if !seenUnres[tok.Raw] {
			seenUnres[tok.Raw] = true
			res.Unresolved = append(res.Unresolved, tok.Raw)
		}
	}
	return res
}

func lookup(tok Token, participants []Participant) (Participant, bool) {
	if tok.HasSvc {
		if tok.Agent == "" {
			return Participant{}, false
		}
		for _, p := range participants {
			if p.Type == "agent" && p.AgentName == tok.Agent && strings.EqualFold(p.OwnerDisplayName, tok.Name) {
				return p, true
			}
		}
		return Participant{}, false
	}
	for _, p := range participants {
		if p.Type == "user" && strings.EqualFold(p.DisplayName, tok.Name) {
			return p, true
		}
	}
	// "@昵称/agent" written without the agent part never matches an agent;
	// but an agent whose own name equals the token (no owner) is not
	// addressable on its own — humans address humans, owner/agent addresses agents.
	return Participant{}, false
}

func isNameRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' || r == '.'
}

func isAgentRune(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-'
}
