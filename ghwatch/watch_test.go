package ghwatch

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/friddle-self-recursive-agent/core_system_workservice/connectors"
)

// ---- 替身 ----

type fakeLister struct {
	refs []IssueRef
	err  error
}

func (f *fakeLister) Issues(ctx context.Context, repo, state string) ([]IssueRef, error) {
	return f.refs, f.err
}

// hangLister 挂死替身（阻塞至 ctx 取消——单拍时限验证用）。
type hangLister struct{}

func (h hangLister) Issues(ctx context.Context, repo, state string) ([]IssueRef, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

type fakeConnector struct{ ops []string }

func (f *fakeConnector) Type() string    { return "connectops-gh" }
func (f *fakeConnector) Version() string { return "test" }
func (f *fakeConnector) Ops() []string   { return f.ops }
func (f *fakeConnector) Invoke(ctx context.Context, op string, params []byte) ([]byte, error) {
	return nil, nil
}
func (f *fakeConnector) Probe(ctx context.Context) error { return nil }

// fakeSink 事件总线替身（EventSink 注入面；记录信封供断言）。
type fakeSink struct {
	events []EventEnvelope
}

func (f *fakeSink) EventLevel(eventType string) (string, error) {
	if eventType != EventType {
		return "", fmt.Errorf("事件类型未注册: %s", eventType)
	}
	return "info", nil
}

func (f *fakeSink) Publish(e EventEnvelope) error {
	f.events = append(f.events, e)
	return nil
}

func testSink() *fakeSink { return &fakeSink{} }

func testGate(typ string) error { return nil }

func reg(ops []string) func(string) (connectors.OpsConnector, bool) {
	return func(name string) (connectors.OpsConnector, bool) {
		if name != "connectops-gh" {
			return nil, false
		}
		return &fakeConnector{ops: ops}, true
	}
}

// ---- Enabled 判据 ----

func TestEnabledRequiresAllPieces(t *testing.T) {
	if _, _, ok := Enabled(nil, testGate, reg([]string{"issue-list"})); ok {
		t.Fatal("runtime nil 应不启动")
	}
	// 配置缺席（scheme 在但 runtime.ghIssueWatch 缺席）
	if _, _, ok := Enabled(map[string]any{}, testGate, reg([]string{"issue-list"})); ok {
		t.Fatal("runtime.ghIssueWatch 缺席应不启动")
	}
	// 配置在案但 interval 空
	rt := map[string]any{"ghIssueWatch": map[string]any{"repos": []any{"r"}}}
	if _, _, ok := Enabled(rt, testGate, reg([]string{"issue-list"})); ok {
		t.Fatal("interval 缺席应不启动")
	}
	// 数据面缺席
	rt2 := map[string]any{"ghIssueWatch": map[string]any{"interval": "1m", "repos": []any{"r"}}}
	if _, _, ok := Enabled(rt2, testGate, reg([]string{"issue-close"})); ok {
		t.Fatal("issue-list 不在声明集应不启动")
	}
}

// 注：Enabled 的配置分支在 ghIssueWatchConfig 内（map 解析），这里经 New 的 seen 路径
// 与 PollOnce 的发布语义覆盖主行为；装配判据的完整矩阵由装配层测试覆盖。

// ---- PollOnce 发布语义 ----

func newWatcher(t *testing.T, refs []IssueRef, sink *fakeSink) *Watcher {
	t.Helper()
	cfg := Config{Interval: "1m", Repos: []string{"core_system_workservice"}, Label: "needs-triage", State: "open"}
	w, err := New(sink, &fakeLister{refs: refs}, cfg, "")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return w
}

func TestPollOncePublishesNewIssuesWithSchemeWordforms(t *testing.T) {
	sink := testSink()
	w := newWatcher(t, []IssueRef{
		{Repo: "core_system_workservice", Number: 7, State: "open", Title: "t7", Labels: []string{"needs-triage"}},
		{Repo: "core_system_workservice", Number: 9, State: "open", Title: "t9", Labels: nil}, // 无标签应被滤
	}, sink)
	keys, err := w.PollOnce(context.Background())
	if err != nil {
		t.Fatalf("PollOnce: %v", err)
	}
	if len(keys) != 1 || keys[0] != "gh-issue:core_system_workservice:7" {
		t.Fatalf("应只发布带标签的 #7: %v", keys)
	}
	// 幂等：第二轮不重发
	keys2, err := w.PollOnce(context.Background())
	if err != nil || len(keys2) != 0 {
		t.Fatalf("幂等失败: %v %v", keys2, err)
	}
}

func TestPollOnceLabelFilterOffWhenEmpty(t *testing.T) {
	sink := testSink()
	cfg := Config{Interval: "1m", Repos: []string{"r"}, Label: "", State: "open"}
	w, err := New(sink, &fakeLister{refs: []IssueRef{
		{Repo: "r", Number: 1, State: "open", Title: "x"},
	}}, cfg, "")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	keys, err := w.PollOnce(context.Background())
	if err != nil || len(keys) != 1 {
		t.Fatalf("空 label=不过滤: %v %v", keys, err)
	}
}

func TestSeenFilePersistsAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/seen.json"
	sink := testSink()
	cfg := Config{Interval: "1m", Repos: []string{"r"}, Label: "", State: "open", SeenPath: path}
	l := &fakeLister{refs: []IssueRef{{Repo: "r", Number: 3, State: "open", Title: "x"}}}
	w1, err := New(sink, l, cfg, path)
	if err != nil {
		t.Fatalf("New1: %v", err)
	}
	if _, err := w1.PollOnce(context.Background()); err != nil {
		t.Fatalf("PollOnce1: %v", err)
	}
	w2, err := New(sink, l, cfg, path)
	if err != nil {
		t.Fatalf("New2: %v", err)
	}
	keys, err := w2.PollOnce(context.Background())
	if err != nil || len(keys) != 0 {
		t.Fatalf("重启后不应重放: %v %v", keys, err)
	}
}

func TestMaxPerPollBound(t *testing.T) {
	sink := testSink()
	cfg := Config{Interval: "1m", Repos: []string{"r"}, State: "open", MaxPerPoll: 2}
	var refs []IssueRef
	for i := 1; i <= 5; i++ {
		refs = append(refs, IssueRef{Repo: "r", Number: i, State: "open", Title: "x"})
	}
	w, err := New(sink, &fakeLister{refs: refs}, cfg, "")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	keys, err := w.PollOnce(context.Background())
	if err != nil || len(keys) != 2 {
		t.Fatalf("单轮上限应=2: %v %v", keys, err)
	}
	keys, _ = w.PollOnce(context.Background())
	if len(keys) != 2 {
		t.Fatalf("下一拍续发: %v", keys)
	}
}

// ---- #205 单拍时限（pollTimeout）----

func TestPollBudgetDefaultAndDeclared(t *testing.T) {
	sink := testSink()
	// 缺省=30s（cli 通道零自超时、http 超时随声明漂移——单拍无界即 #205 连拍停摆根因半边）
	w, err := New(sink, &fakeLister{}, Config{Interval: "1m", Repos: []string{"r"}}, "")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if w.PollBudget() != 30*time.Second {
		t.Fatalf("缺省单拍时限应=30s: %v", w.PollBudget())
	}
	// 显式声明生效
	w2, err := New(sink, &fakeLister{}, Config{Interval: "1m", Repos: []string{"r"}, PollTimeout: "5s"}, "")
	if err != nil {
		t.Fatalf("New2: %v", err)
	}
	if w2.PollBudget() != 5*time.Second {
		t.Fatalf("声明 pollTimeout 应生效: %v", w2.PollBudget())
	}
	// 非法声明=回缺省（不启动由 Enabled 拦——这里防御性缺省）
	w3, err := New(sink, &fakeLister{}, Config{Interval: "1m", Repos: []string{"r"}, PollTimeout: "bogus"}, "")
	if err != nil {
		t.Fatalf("New3: %v", err)
	}
	if w3.PollBudget() != 30*time.Second {
		t.Fatalf("非法 pollTimeout 应回缺省: %v", w3.PollBudget())
	}
}

func TestEnabledRejectsBadPollTimeout(t *testing.T) {
	rt := map[string]any{"ghIssueWatch": map[string]any{"interval": "1m", "repos": []any{"r"}, "pollTimeout": "notaduration"}}
	if _, _, ok := Enabled(rt, testGate, reg([]string{"issue-list"})); ok {
		t.Fatal("pollTimeout 非法应不启动（缺口启动锚可见）")
	}
	rt2 := map[string]any{"ghIssueWatch": map[string]any{"interval": "1m", "repos": []any{"r"}, "pollTimeout": "10s"}}
	if _, _, ok := Enabled(rt2, testGate, reg([]string{"issue-list"})); !ok {
		t.Fatal("pollTimeout 合法应启动")
	}
}

// TestPollOnceTimesOutHangingLister 单拍时限真实生效：数据面挂死时 PollOnce 到点显式失败
// （不再挂死轮询 ticker——#205 连拍失败且零恢复节奏的根因半边）。
func TestPollOnceTimesOutHangingLister(t *testing.T) {
	sink := testSink()
	cfg := Config{Interval: "1m", Repos: []string{"r"}, State: "open", PollTimeout: "60ms"}
	w, err := New(sink, &hangLister{}, cfg, "")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := w.PollOnce(context.Background())
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("挂死数据面应在时限内显式失败")
		}
		if !strings.Contains(err.Error(), "issue-list repo=r") {
			t.Fatalf("失败应带 repo 锚: %v", err)
		}
		if !strings.Contains(err.Error(), "mode=") || !strings.Contains(err.Error(), "GH_TOKEN=") {
			t.Fatalf("失败应旁挂通道诊断: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("PollOnce 未在时限内返回（单拍无界复现）")
	}
}

// TestChannelDiagnosisWordforms 通道诊断词形（mode/gh CLI/GH_TOKEN 三事实；零值出）。
func TestChannelDiagnosisWordforms(t *testing.T) {
	t.Setenv("GH_TOKEN", "")
	// 连接器不在册（fake 注册表缺席）→ mode=cli(缺省)；gh CLI 本机缺席与否不假设——只验词形骨架
	d := channelDiagnosis()
	if !strings.Contains(d, "mode=") || !strings.Contains(d, "gh CLI=") || !strings.Contains(d, "GH_TOKEN=缺席") {
		t.Fatalf("诊断词形不符: %q", d)
	}
	t.Setenv("GH_TOKEN", "x")
	d = channelDiagnosis()
	if !strings.Contains(d, "GH_TOKEN=在场") {
		t.Fatalf("token 在场词形不符: %q", d)
	}
}
