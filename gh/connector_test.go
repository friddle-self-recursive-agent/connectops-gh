package gh

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"testing"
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
