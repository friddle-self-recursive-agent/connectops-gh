package gh

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

// fakeLister 可替身外部变化读取面。
type fakeLister struct{ byRepo map[string][]IssueRef }

func (f fakeLister) Issues(_ context.Context, repo, _ string) ([]IssueRef, error) {
	return f.byRepo[repo], nil
}

// capturingPublisher 采集发布调用（验收 dedup/路由形态）。
type capturingPublisher struct{ got []PublishResult }

func (c *capturingPublisher) Publish(_ context.Context, ev PublishResult) error {
	c.got = append(c.got, ev)
	return nil
}

// TestWatchBridgeEmitOnce 同 issue 只产一次（状态文件幂等），dedupKey=gh-issue:repo:num。
func TestWatchBridgeEmitOnce(t *testing.T) {
	pub := &capturingPublisher{}
	stateFile := filepath.Join(t.TempDir(), "seen.json")
	b := &Bridge{
		Lister: fakeLister{byRepo: map[string][]IssueRef{
			"workservice": {
				{Repo: "workservice", Number: 3, State: "open", Labels: []string{"needs-triage"}},
				{Repo: "workservice", Number: 9, State: "open", Labels: []string{"other"}},
			},
		}},
		Publisher: pub, StateFile: stateFile,
		Repos: []string{"workservice"}, Label: "needs-triage",
	}
	first, err := b.PollOnce(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 1 || first[0].DedupKey != "gh-issue:workservice:3" {
		t.Fatalf("首拍产出=%+v，期望 1 条 gh-issue:workservice:3", first)
	}
	if pub.got[0].Type != EventType || pub.got[0].Involved == "" || pub.got[0].Level != "info" {
		t.Fatalf("发布形态错: %+v", pub.got[0])
	}
	second, err := b.PollOnce(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(second) != 0 || len(pub.got) != 1 {
		t.Fatalf("第二拍应零产出（幂等），got=%+v pub=%d", second, len(pub.got))
	}
}

// TestCoredPublisherFace 发布走 cored POST /v1/events（注入面），非 2xx 显式失败。
func TestCoredPublisherFace(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/events" || r.Method != http.MethodPost {
			t.Errorf("面错: %s %s", r.Method, r.URL.Path)
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"evt-x","source":"human"}`))
	}))
	defer srv.Close()
	if err := NewCoredPublisher(srv.URL, nil).Publish(context.Background(), PublishResult{
		Type: EventType, Involved: "Repository/global/r#1", Level: "info", DedupKey: "gh-issue:r:1",
	}); err != nil {
		t.Fatal(err)
	}
	if body["type"] != EventType || body["dedupKey"] != "gh-issue:r:1" {
		t.Fatalf("载荷错: %+v", body)
	}
	subj, _ := body["subject"].(map[string]any)
	if subj == nil || subj["user"] != "connectops-gh-watch" {
		t.Fatalf("subject 形态错: %+v", body["subject"])
	}
}
