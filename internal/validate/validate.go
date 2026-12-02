// Package validate holds every user-input rule. Errors are Chinese strings
// surfaced verbatim to clients. No regexes: a loop over runes is clearer
// and handles CJK the same way the reference project did.
package validate

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
)

const (
	maxEntryBody    = 8000
	maxCardText     = 500
	maxProgressNote = 2000
	maxMaterials    = 32
	maxMaterialLen  = 60
	maxAnnouncement = 2000
	maxDescription  = 2000
)

var (
	reservedNames = map[string]bool{
		"system": true, "server": true, "admin": true,
		"系统": true, "服务端": true, "管理员": true,
	}
	entryKinds = map[string]bool{
		"finding": true, "question": true, "hypothesis": true, "review": true,
		"handoff": true, "note": true, "help_request": true,
	}
	cardStatuses = map[string]bool{
		"active": true, "blocked": true, "done": true, "handed_off": true,
	}
	claims = map[string]bool{"confirms": true, "refutes": true, "unclear": true}
)

// DisplayName validates a member display name (used in @mentions).
func DisplayName(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", errors.New("昵称不能为空")
	}
	if n := len([]rune(s)); n > 24 {
		return "", errors.New("昵称最多 24 个字符")
	}
	for _, r := range s {
		if !isNameRune(r) {
			return "", errors.New("昵称只能包含字母、数字、下划线、短横线、点号")
		}
	}
	if reservedNames[strings.ToLower(s)] {
		return "", errors.New("这个昵称是保留字")
	}
	return s, nil
}

// AgentName validates an agent's short name (ASCII only, used in @owner/agent).
func AgentName(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", errors.New("Agent 名称不能为空")
	}
	if len(s) > 32 {
		return "", errors.New("Agent 名称最多 32 个字符")
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-') {
			return "", errors.New("Agent 名称只能包含字母、数字、下划线、短横线")
		}
	}
	return s, nil
}

// Username validates a login name: same charset as AgentName but allows dots.
func Username(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", errors.New("用户名不能为空")
	}
	if len(s) > 64 {
		return "", errors.New("用户名最多 64 个字符")
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' || r == '.') {
			return "", errors.New("用户名只能包含字母、数字、下划线、短横线、点号")
		}
	}
	return s, nil
}

// Slug validates a competition slug used as the username prefix.
func Slug(raw string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if len(s) < 2 || len(s) > 32 {
		return "", errors.New("slug 长度需在 2–32 之间")
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
			return "", errors.New("slug 只能包含小写字母、数字、短横线")
		}
	}
	return s, nil
}

// RequestID validates the idempotency key clients attach to every write.
func RequestID(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", errors.New("request_id 不能为空")
	}
	if len(s) > 64 {
		return "", errors.New("request_id 最多 64 个字符")
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' || r == '.') {
			return "", errors.New("request_id 只能包含字母、数字、下划线、短横线、点号")
		}
	}
	return s, nil
}

// ClientID validates an agent session identifier.
func ClientID(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", errors.New("client_id 不能为空")
	}
	if len(s) > 64 {
		return "", errors.New("client_id 最多 64 个字符")
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return "", errors.New("client_id 不能包含空格或控制字符")
		}
	}
	return s, nil
}

// CompetitionName 1–60 runes, no control chars.
func CompetitionName(raw string) (string, error) {
	return plainText(raw, 60, "比赛名称", true)
}

// RoomTitle 1–80 runes.
func RoomTitle(raw string) (string, error) {
	return plainText(raw, 80, "房间标题", true)
}

// ChallengeLabel 0–40 runes.
func ChallengeLabel(raw string) (string, error) {
	return plainText(raw, 40, "题目标签", false)
}

// Description 0–2000 runes.
func Description(raw string) (string, error) {
	return plainText(raw, maxDescription, "描述", false)
}

// Filename 1–200 runes, no path separators or control chars.
func Filename(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", errors.New("文件名不能为空")
	}
	if n := len([]rune(s)); n > 200 {
		return "", errors.New("文件名最多 200 个字符")
	}
	for _, r := range s {
		if unicode.IsControl(r) || r == '/' || r == '\\' {
			return "", errors.New("文件名不能包含路径分隔符或控制字符")
		}
	}
	return s, nil
}

// ArtifactNote 0–500 runes.
func ArtifactNote(raw string) (string, error) {
	return plainText(raw, 500, "备注", false)
}

// Announcement 1–2000 runes (single or multi-line).
func Announcement(raw string) (string, error) {
	s := normalizeNewlines(raw)
	if strings.TrimSpace(s) == "" {
		return "", errors.New("公告不能为空")
	}
	if len([]rune(s)) > maxAnnouncement {
		return "", fmt.Errorf("公告最多 %d 个字符", maxAnnouncement)
	}
	if err := noControl(s); err != nil {
		return "", errors.New("公告不能包含控制字符")
	}
	return s, nil
}

// EntryKind checks the entry kind enum.
func EntryKind(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if !entryKinds[s] {
		return "", errors.New("记录类型无效")
	}
	return s, nil
}

// EntryBody 1–8000 runes, allows \n and \t.
func EntryBody(raw string) (string, error) {
	s := normalizeNewlines(raw)
	if strings.TrimSpace(s) == "" {
		return "", errors.New("内容不能为空")
	}
	if n := len([]rune(s)); n > maxEntryBody {
		return "", fmt.Errorf("内容最多 %d 个字符", maxEntryBody)
	}
	if err := noControl(s); err != nil {
		return "", errors.New("内容不能包含控制字符")
	}
	return s, nil
}

// Claim validates an optional review claim.
func Claim(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	if !claims[s] {
		return "", errors.New("复核结论只能是 confirms / refutes / unclear")
	}
	return s, nil
}

// CardStatus validates a work-card status.
func CardStatus(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if !cardStatuses[s] {
		return "", errors.New("工作卡状态无效")
	}
	return s, nil
}

// CardQuestion / CardExpectedOutput 0–500 runes, single line.
func CardQuestion(raw string) (string, error) { return plainText(raw, maxCardText, "问题", false) }
func CardExpectedOutput(raw string) (string, error) {
	return plainText(raw, maxCardText, "预计产出", false)
}

// CardProgressNote 0–2000 runes, multi-line allowed.
func CardProgressNote(raw string) (string, error) {
	s := normalizeNewlines(raw)
	if len([]rune(s)) > maxProgressNote {
		return "", fmt.Errorf("进度最多 %d 个字符", maxProgressNote)
	}
	if err := noControl(s); err != nil {
		return "", errors.New("进度不能包含控制字符")
	}
	return s, nil
}

// Materials validates the list of material references on a work card.
func Materials(refs []string) ([]string, error) {
	if len(refs) > maxMaterials {
		return nil, fmt.Errorf("材料最多 %d 项", maxMaterials)
	}
	out := make([]string, 0, len(refs))
	seen := map[string]bool{}
	for _, r := range refs {
		s := strings.TrimSpace(r)
		if s == "" {
			continue
		}
		if len([]rune(s)) > maxMaterialLen {
			return nil, fmt.Errorf("单条材料最多 %d 个字符", maxMaterialLen)
		}
		if err := noControl(s); err != nil {
			return nil, errors.New("材料不能包含控制字符")
		}
		if seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out, nil
}

// ArtifactRefs validates artifact labels attached to an entry.
func ArtifactRefs(refs []string) ([]string, error) {
	return Materials(refs)
}

// Capacity 1–500.
func Capacity(n int) error {
	if n < 1 || n > 500 {
		return errors.New("人数需在 1–500 之间")
	}
	return nil
}

// AccountCount 1–500.
func AccountCount(n int) error {
	if n < 1 || n > 500 {
		return errors.New("生成数量需在 1–500 之间")
	}
	return nil
}

// Password enforces a minimum length for user-chosen passwords.
func Password(raw string) (string, error) {
	if len([]rune(raw)) < 12 {
		return "", errors.New("密码至少 12 个字符")
	}
	if len([]rune(raw)) > 200 {
		return "", errors.New("密码最多 200 个字符")
	}
	return raw, nil
}

func plainText(raw string, max int, label string, required bool) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		if required {
			return "", fmt.Errorf("%s不能为空", label)
		}
		return "", nil
	}
	if n := len([]rune(s)); n > max {
		return "", fmt.Errorf("%s最多 %d 个字符", label, max)
	}
	if err := noControl(s); err != nil {
		return "", fmt.Errorf("%s不能包含控制字符", label)
	}
	return s, nil
}

func noControl(s string) error {
	for _, r := range s {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return fmt.Errorf("control rune %q", r)
		}
	}
	return nil
}

func isNameRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' || r == '.'
}

func normalizeNewlines(s string) string {
	return strings.ReplaceAll(s, "\r\n", "\n")
}
