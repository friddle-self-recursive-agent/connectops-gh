package gh

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// TestInvokeRouting op→请求路由单点（cli/http 两通道同源零漂移）。
func TestInvokeRouting(t *testing.T) {
	c := New(Config{Owner: "friddle-self-recursive-agent", Mode: "cli"})
	// route 契约=纯 p 派生零 cfg 读（ApplyConfig 并发安全裁决）——owner 缺省在 Invoke 内
	// cfgOwnerLocked 快照应用，直调 route 须 params 自带 owner（2026-11-28 修：原用例零 owner
	// 直调=与契约相悖恒失败）。
	const own = `"owner":"friddle-self-recursive-agent",`
	cases := []struct {
		op     string
		params string
		method string
		path   string
	}{
		{"issue-list", `{` + own + `"repo":"connectops-gh"}`, "GET", "/repos/friddle-self-recursive-agent/connectops-gh/issues?state=open"},
		{"issue-comment", `{` + own + `"repo":"r","number":7,"body":"done"}`, "POST", "/repos/friddle-self-recursive-agent/r/issues/7/comments"},
		{"issue-close", `{` + own + `"repo":"r","number":3}`, "PATCH", "/repos/friddle-self-recursive-agent/r/issues/3"},
		{"release-create", `{` + own + `"repo":"r","tag":"v0.1.0","title":"rel","body":"notes"}`, "POST", "/repos/friddle-self-recursive-agent/r/releases"},
		{"workflow-dispatch", `{` + own + `"repo":"r","workflow":"ci.yml"}`, "POST", "/repos/friddle-self-recursive-agent/r/actions/workflows/ci.yml/dispatches"},
	}
	for _, tc := range cases {
		req, err := c.route(tc.op, mustParams(t, tc.params))
		if err != nil {
			t.Fatalf("route(%s): %v", tc.op, err)
		}
		if req.method != tc.method || req.path != tc.path {
			t.Errorf("route(%s)={%s %s} want {%s %s}", tc.op, req.method, req.path, tc.method, tc.path)
		}
	}
	if _, err := c.route("nonexistent", mustParams(t, "{}")); err == nil {
		t.Error("未路由 op 应显式报错（不即兴）")
	}
}

// TestInvokeRejectsUnknownOp 调用侧防御：op 不在声明集即拒。
func TestInvokeRejectsUnknownOp(t *testing.T) {
	c := New(Config{})
	if _, err := c.Invoke(context.Background(), "nope", []byte("{}")); err == nil {
		t.Fatal("未声明 op 应拒绝")
	}
}

// TestProbeCLIMissingGh cli 探针在 gh 缺席时显式报错（不 panic 不静默）。
func TestProbeCLIMissingGh(t *testing.T) {
	if _, err := exec.LookPath("gh"); err != nil {
		c := New(Config{Mode: "cli"})
		if err := c.Probe(context.Background()); err == nil {
			t.Fatal("gh 缺席 Probe 应报错")
		}
	}
}

// TestHTTPModeRequiresTokenRef http 通道 token 引用式取值（env 缺席=显式报错零明文）。
func TestHTTPModeRequiresTokenRef(t *testing.T) {
	t.Setenv("GH_TOKEN_TEST", "")
	c := New(Config{Mode: "http", TokenEnv: "GH_TOKEN_TEST"})
	if _, err := c.Invoke(context.Background(), "issue-list", []byte(`{"repo":"r"}`)); err == nil {
		t.Fatal("http 模式缺 token 应显式报错（声明面零明文）")
	}
	if os.Getenv("GH_TOKEN_TEST") != "" {
		t.Fatal("token 不应回读进声明面")
	}
}

func mustParams(t *testing.T, s string) ghParams {
	t.Helper()
	var p ghParams
	if err := json.Unmarshal([]byte(s), &p); err != nil {
		t.Fatalf("params: %v", err)
	}
	return p
}

// TestNormalizeTimeoutFloor issue #205：拍间隔与 client 超时失配防线——显式低于 5s 抬到 5s，
// 0/负=缺省 30s；New 与 ApplyConfig 同一 normalize 单点，装配面走 ApplyConfig 亦同防线。
func TestNormalizeTimeoutFloor(t *testing.T) {
	cases := []struct {
		in   int
		want int
	}{
		{0, 30}, {-3, 30}, {1, 5}, {4, 5}, {5, 5}, {30, 30}, {120, 120},
	}
	for _, tc := range cases {
		if got := New(Config{Timeout: tc.in}).cfg.Timeout; got != tc.want {
			t.Errorf("New(Timeout=%d).Timeout=%d want %d", tc.in, got, tc.want)
		}
	}
	c := New(Config{Timeout: 120})
	if err := c.ApplyConfig([]byte(`{"timeout":1}`)); err != nil {
		t.Fatalf("ApplyConfig: %v", err)
	}
	c.mu.Lock()
	got := c.cfg.Timeout
	c.mu.Unlock()
	if got != 5 {
		t.Fatalf("ApplyConfig(timeout=1) 应抬到 5s: %d", got)
	}
	if c.hc.Timeout != 5*time.Second {
		t.Fatalf("hc.Timeout 应与 cfg 同步: %s", c.hc.Timeout)
	}
}

// TestCLIMissingGhExplicitError issue #205：mode=cli 但主机无 gh CLI——Invoke 显式报
// 「通道缺席」词形错误（不落到 exec 冒充其它故障）；环境在 gh 时跳过（不翻转既有真通道用例）。
func TestCLIMissingGhExplicitError(t *testing.T) {
	if _, err := exec.LookPath("gh"); err == nil {
		t.Skip("本机有 gh CLI——缺席词形用例不适用")
	}
	c := New(Config{Mode: "cli"})
	_, err := c.Invoke(context.Background(), "issue-list", []byte(`{"owner":"o","repo":"r"}`))
	if err == nil {
		t.Fatal("gh 缺席 Invoke 应显式报错")
	}
	if !strings.Contains(err.Error(), "gh CLI 缺席") {
		t.Fatalf("错误词应指明 gh CLI 缺席（误导性超时词已除）: %v", err)
	}
	if err := c.Probe(context.Background()); err == nil {
		t.Fatal("gh 缺席 Probe 应显式报错")
	}
}

// TestConfigSnapshotReadOnly issue #205：ghwatch 进程内诊断读声明词形（mode/timeout/owner/
// baseUrl 事实集）——只读副本，调用方改动不回写 cfg；注册表断言词形同名 ConfigSnapshot。
func TestConfigSnapshotReadOnly(t *testing.T) {
	c := New(Config{Owner: "org-a", Mode: "http", Timeout: 45})
	snap := c.ConfigSnapshot()
	if snap["mode"] != "http" || snap["timeout"] != 45 || snap["owner"] != "org-a" {
		t.Fatalf("快照词形不符: %v", snap)
	}
	snap["mode"] = "tampered"
	if c.cfg.Mode != "http" {
		t.Fatal("快照改动不应回写 cfg（只读面）")
	}
	var _ interface{ ConfigSnapshot() map[string]any } = c // 注册表诊断断言词形同源
}
