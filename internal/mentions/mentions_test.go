package mentions

import (
	"reflect"
	"strconv"
	"testing"
)

var people = []Participant{
	{Type: "user", ID: 1, DisplayName: "张三"},
	{Type: "user", ID: 2, DisplayName: "lulu"},
	{Type: "user", ID: 3, DisplayName: "李四"},
	{Type: "agent", ID: 10, OwnerUserID: 1, AgentName: "recon", OwnerDisplayName: "张三"},
	{Type: "agent", ID: 11, OwnerUserID: 2, AgentName: "reviewer", OwnerDisplayName: "lulu"},
}

func TestScan(t *testing.T) {
	cases := []struct {
		body  string
		count int
		first Token
	}{
		{"@张三 看看这个", 1, Token{Raw: "@张三", Name: "张三"}},
		{"@张三/recon 去核对", 1, Token{Raw: "@张三/recon", Name: "张三", Agent: "recon", HasSvc: true}},
		{"邮箱 a@b.c 不算", 0, Token{}},
		{"(@李四) 括号里算", 1, Token{Raw: "@李四", Name: "李四"}},
		{"开头不算@张三", 0, Token{}},
		{"两个 @张三 和 @lulu", 2, Token{Raw: "@张三", Name: "张三"}},
		{"换行\n@张三 也算", 1, Token{Raw: "@张三", Name: "张三"}},
		{"@张三/ 空 agent", 1, Token{Raw: "@张三/", Name: "张三", HasSvc: true}},
	}
	for _, c := range cases {
		got := Scan(c.body)
		if len(got) != c.count {
			t.Errorf("%q: got %d tokens %+v, want %d", c.body, len(got), got, c.count)
			continue
		}
		if c.count > 0 && !reflect.DeepEqual(got[0], c.first) {
			t.Errorf("%q: first = %+v, want %+v", c.body, got[0], c.first)
		}
	}
}

func TestResolve(t *testing.T) {
	cases := []struct {
		body      string
		wantHits  []string // "user:1" / "agent:10"
		wantUnres []string
	}{
		{"@张三 帮我看看", []string{"user:1"}, nil},
		{"@张三/recon 核对一下", []string{"agent:10"}, nil},
		{"@LULU 大小写不敏感", []string{"user:2"}, nil},
		{"@lulu/REVIEWER agent 名大小写敏感 → 不匹配", nil, []string{"@lulu/REVIEWER"}},
		{"@不存在 的 人", nil, []string{"@不存在"}},
		{"@张三 和 @张三 重复只算一次", []string{"user:1"}, nil},
		{"@张三/@lulu 坏 token + 独立 @lulu", []string{"user:2"}, []string{"@张三/"}},
		{"@张三. 句末点号", []string{"user:1"}, nil},
		{"谢谢@张三 前面是汉字 → 不算", nil, nil},
		{"@张三/ 空 agent 不匹配但也不算用户", nil, []string{"@张三/"}},
		{"@李四 和 @张三/recon 同时", []string{"user:3", "agent:10"}, nil},
	}
	for _, c := range cases {
		got := Resolve(c.body, people)
		var hits []string
		for _, h := range got.Hits {
			id := h.ID
			if h.Type == "user" {
				hits = append(hits, "user:"+itoaTest(id))
			} else {
				hits = append(hits, "agent:"+itoaTest(id))
			}
		}
		if !reflect.DeepEqual(hits, c.wantHits) {
			t.Errorf("%q: hits = %v, want %v", c.body, hits, c.wantHits)
		}
		if !reflect.DeepEqual(got.Unresolved, c.wantUnres) && !(len(got.Unresolved) == 0 && len(c.wantUnres) == 0) {
			t.Errorf("%q: unresolved = %v, want %v", c.body, got.Unresolved, c.wantUnres)
		}
	}
}

func itoaTest(v int64) string { return strconv.FormatInt(v, 10) }
