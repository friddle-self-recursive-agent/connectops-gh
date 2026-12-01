package gh

// connector_213_test.go —— issue-display 展示投影 op 单测（issue #213，gh-issue 契约）：
// 路由单条/列表两态 + 投影规范化词形（labels→名字、author=user.login、updatedAt 降序）。

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// TestIssueDisplayRoute 单条（number 在场）与列表（缺席，limit 缺省/上限）路由词形。
func TestIssueDisplayRoute(t *testing.T) {
	c := New(Config{Owner: "o", Mode: "cli"})
	cases := []struct {
		name string
		p    string
		want string
	}{
		{"single", `{"owner": "o", "repo": "r", "number": 7}`, "GET /repos/o/r/issues/7"},
		{"list-default", `{"owner": "o", "repo": "r"}`, "GET /repos/o/r/issues?state=all&per_page=20"},
		{"list-limit", `{"owner": "o", "repo": "r", "limit": 5}`, "GET /repos/o/r/issues?state=all&per_page=5"},
		{"list-cap", `{"owner": "o", "repo": "r", "limit": 500}`, "GET /repos/o/r/issues?state=all&per_page=100"},
	}
	for _, tc := range cases {
		req, err := c.route("issue-display", mustParams(t, tc.p))
		if err != nil {
			t.Fatalf("%s: route: %v", tc.name, err)
		}
		got := req.method + " " + req.path
		if got != tc.want {
			t.Fatalf("%s: route=%s want=%s", tc.name, got, tc.want)
		}
	}
}

// TestIssueDisplayProjection 投影规范化：单条词形字段映射 + 列表降序 + labels 名字数组。
func TestIssueDisplayProjection(t *testing.T) {
	single := `{"number": 7, "title": "fix bug", "state": "open", "body": "b", "html_url": "https://x/7", "labels": [{"name": "bug"}, {"name": "p1"}], "user": {"login": "friddle"}, "updated_at": "2026-12-01T00:00:00Z", "private_field": "私有词形不得透出"}`
	out, err := issueDisplay([]byte(single))
	if err != nil {
		t.Fatalf("single: %v", err)
	}
	var d map[string]any
	if err := json.Unmarshal(out, &d); err != nil {
		t.Fatalf("投影不可解析: %v", err)
	}
	for _, k := range []string{"number", "title", "state", "body", "url", "labels", "author", "updatedAt"} {
		if _, ok := d[k]; !ok {
			t.Fatalf("词形缺 %s: %s", k, out)
		}
	}
	if d["url"] != "https://x/7" || d["author"] != "friddle" {
		t.Fatalf("映射不符: %v", d)
	}
	labels, _ := d["labels"].([]any)
	if len(labels) != 2 || labels[0] != "bug" || labels[1] != "p1" {
		t.Fatalf("labels 投影不符: %v", d["labels"])
	}
	if strings.Contains(string(out), "private_field") || strings.Contains(string(out), "html_url") {
		t.Fatalf("gh 私有词形透出（R-ENG-11 解耦反例）: %s", out)
	}

	list := `[{"number": 1, "title": "a", "state": "closed", "body": "", "html_url": "u1", "labels": [], "user": {"login": "x"}, "updated_at": "2026-11-01T00:00:00Z"},
{"number": 2, "title": "b", "state": "open", "body": "", "html_url": "u2", "labels": [{"name": "l"}], "user": {"login": "y"}, "updated_at": "2026-12-01T00:00:00Z"}]`
	out, err = issueDisplay([]byte(list))
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	var arr []ghDisplay
	if err := json.Unmarshal(out, &arr); err != nil {
		t.Fatalf("列表投影不可解析: %v", err)
	}
	if len(arr) != 2 || arr[0].Number != 2 || arr[1].Number != 1 {
		t.Fatalf("列表未按 updatedAt 降序: %+v", arr)
	}
	if arr[1].Labels == nil || len(arr[1].Labels) != 0 {
		t.Fatalf("空 labels 应为 [] 非缺席: %+v", arr[1].Labels)
	}
}

// TestInvokeIssueDisplayOpInSet op 在声明集内（Invoke 前置闸不拒）——双通道词形一致性的
// 声明面锚（调用即效果的执行面走 route/doCLI 已由 TestIssueDisplayRoute 与离线投影覆盖）。
func TestInvokeIssueDisplayOpInSet(t *testing.T) {
	c := New(Config{Owner: "o", Mode: "cli"})
	found := false
	for _, op := range c.Ops() {
		if op == "issue-display" {
			found = true
		}
	}
	if !found {
		t.Fatalf("issue-display 不在 Ops() 声明集")
	}
	// 不在集的 op 前置闸仍拒（守恒断言）。
	if _, err := c.Invoke(context.Background(), "issue-display-not-exist", nil); err == nil || !strings.Contains(err.Error(), "不在") {
		t.Fatalf("野 op 前置闸失效: %v", err)
	}
}
