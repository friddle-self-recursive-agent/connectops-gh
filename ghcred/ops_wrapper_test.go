package ghcred

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
)

type stubInnerOps struct {
	applied []byte
	calls   []struct {
		op     string
		params string
	}
	probeCalled bool
}

func (s *stubInnerOps) Type() string    { return "connectops-gh" }
func (s *stubInnerOps) Version() string { return "0.1.0" }
func (s *stubInnerOps) Ops() []string {
	return []string{
		"issue-list", "issue-get", "issue-display", "issue-create",
		"issue-comment", "issue-label", "issue-close", "repo-push",
	}
}
func (s *stubInnerOps) ApplyConfig(raw []byte) error {
	s.applied = append([]byte(nil), raw...)
	return nil
}
func (s *stubInnerOps) Probe(ctx context.Context) error {
	s.probeCalled = true
	return nil
}
func (s *stubInnerOps) Invoke(ctx context.Context, op string, params []byte) ([]byte, error) {
	s.calls = append(s.calls, struct {
		op     string
		params string
	}{op: op, params: string(params)})
	return []byte(`{"delegated":true}`), nil
}

// TestOpsWrapperReadCommentCloseNoEnv 硬验收①：移除进程 env GH_TOKEN 后（仅保留 secretRef
// 声明），gh 读（issue-list/issue-get/issue-display）、评（issue-comment）、关（issue-close）
// 与 Probe 全部经 secrets-db 内存持有的 Bearer token 正常完成。
func TestOpsWrapperReadCommentCloseNoEnv(t *testing.T) {
	t.Setenv("GH_TOKEN", "")
	const wantTok = "secret-store-tok-329"

	var hits []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer "+wantTok {
			http.Error(w, "bad auth: "+got, http.StatusUnauthorized)
			return
		}
		hits = append(hits, r.Method+" "+r.URL.RequestURI())
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/user":
			_, _ = w.Write([]byte(`{"login":"core-bot"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/repos/org-a/repo-b/issues":
			_, _ = w.Write([]byte(`[{"number":329,"title":"去 env 化","state":"open","body":"正文","html_url":"https://github.com/org-a/repo-b/issues/329","labels":[{"name":"bug"}],"user":{"login":"friddle"},"updated_at":"2026-12-07T16:00:00Z"}]`))
		case r.Method == http.MethodGet && r.URL.Path == "/repos/org-a/repo-b/issues/329":
			_, _ = w.Write([]byte(`{"number":329,"title":"去 env 化","state":"open","body":"正文"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/repos/org-a/repo-b/issues/329/comments":
			b, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(b), "验收通过") {
				http.Error(w, "missing body", http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{"id":99,"body":"验收通过"}`))
		case r.Method == http.MethodPatch && r.URL.Path == "/repos/org-a/repo-b/issues/329":
			b, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(b), `"state":"closed"`) {
				http.Error(w, "missing closed state", http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{"number":329,"state":"closed"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	inner := &stubInnerOps{}
	w := WrapOpsConnector(inner, Resolver{
		SecretRef: "cored-gh-token",
		Secrets:   fakeSecretStore{vals: map[string]string{"cored-gh-token": wantTok}},
		Getenv:    func(string) string { return "" },
	}, "org-a", "repo-b")
	w.SetLookPath(func(string) (string, error) { return "", exec.ErrNotFound })
	if err := w.ApplyConfig([]byte(`{"mode":"cli","baseUrl":"` + srv.URL + `"}`)); err != nil {
		t.Fatalf("ApplyConfig 失败: %v", err)
	}
	if len(inner.applied) == 0 {
		t.Fatal("ApplyConfig 应同步透传给底层 connectops-gh")
	}

	ctx := context.Background()
	if err := w.Probe(ctx); err != nil {
		t.Fatalf("Probe 应通过: %v", err)
	}
	// 读：issue-list（无 owner/repo 声明时自动推导）
	out, err := w.Invoke(ctx, "issue-list", []byte(`{}`))
	if err != nil || !strings.Contains(string(out), `"number":329`) {
		t.Fatalf("issue-list 失败: out=%s err=%v", out, err)
	}
	// 读：issue-get（兼容字符串 number 词形）
	out, err = w.Invoke(ctx, "issue-get", []byte(`{"repo":"repo-b","number":"329"}`))
	if err != nil || !strings.Contains(string(out), "去 env 化") {
		t.Fatalf("issue-get 失败: out=%s err=%v", out, err)
	}
	// 读：issue-display（规范化投影）
	out, err = w.Invoke(ctx, "issue-display", []byte(`{"repo":"repo-b"}`))
	if err != nil || !strings.Contains(string(out), `"author":"friddle"`) || !strings.Contains(string(out), `"updatedAt":"2026-12-07T16:00:00Z"`) {
		t.Fatalf("issue-display 投影不符: out=%s err=%v", out, err)
	}
	// 评：issue-comment
	out, err = w.Invoke(ctx, "issue-comment", []byte(`{"repo":"repo-b","number":"329","body":"验收通过"}`))
	if err != nil || !strings.Contains(string(out), `"id":99`) {
		t.Fatalf("issue-comment 失败: out=%s err=%v", out, err)
	}
	// 关：issue-close
	out, err = w.Invoke(ctx, "issue-close", []byte(`{"repo":"repo-b","number":"329"}`))
	if err != nil || !strings.Contains(string(out), `"state":"closed"`) {
		t.Fatalf("issue-close 失败: out=%s err=%v", out, err)
	}
	if len(inner.calls) != 0 {
		t.Fatalf("REST 直连路径不应回落 CLI 底层，得 %+v", inner.calls)
	}
	if len(hits) != 6 {
		t.Fatalf("应命中 6 次 REST 请求（Probe+3读+评+关），实际 %d: %v", len(hits), hits)
	}
}

// TestOpsWrapperModeCLINoGHFallsBackToRESTEnvDegrade 硬验收②：mode=cli 无 gh CLI 且声明面
// 缺 secretRef 时，兼容期经 env GH_TOKEN 走 api.github.com REST 直连（不因无 gh 二进制报错）。
func TestOpsWrapperModeCLINoGHFallsBackToRESTEnvDegrade(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer env-fallback-tok" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"number":7,"title":"CLI 无二进制 REST 直连","body":"ok"}`))
	}))
	defer srv.Close()

	w := WrapOpsConnector(&stubInnerOps{}, Resolver{
		SecretRef: "",
		Getenv: func(k string) string {
			if k == EnvFallbackVar {
				return "env-fallback-tok"
			}
			return ""
		},
	}, "friddle-self-recursive-agent", "core_system_workservice")
	w.SetLookPath(func(string) (string, error) { return "", exec.ErrNotFound })
	_ = w.ApplyConfig([]byte(`{"mode":"cli","baseUrl":"` + srv.URL + `"}`))

	out, err := w.Invoke(context.Background(), "issue-get", []byte(`{"repo":"core_system_workservice","number":7}`))
	if err != nil || !strings.Contains(string(out), "CLI 无二进制 REST 直连") {
		t.Fatalf("mode=cli 无 gh CLI 应走 REST 直连成功，out=%s err=%v", out, err)
	}
}

// TestOpsWrapperSecretRefMissingNeverFallsBackToEnv R-ENG-15：声明 secretRef 但 secrets-db
// 解析失败时必须显式报错，绝不静默回退进程 env GH_TOKEN。
func TestOpsWrapperSecretRefMissingNeverFallsBackToEnv(t *testing.T) {
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srv.Close()

	w := WrapOpsConnector(&stubInnerOps{}, Resolver{
		SecretRef: "secret:missing-gh-token",
		Secrets:   fakeSecretStore{vals: map[string]string{}},
		Getenv:    func(string) string { return "env-must-not-be-used" },
	}, "friddle-self-recursive-agent", "core_system_workservice")
	w.SetLookPath(func(string) (string, error) { return "", exec.ErrNotFound })
	_ = w.ApplyConfig([]byte(`{"mode":"cli","baseUrl":"` + srv.URL + `"}`))

	_, err := w.Invoke(context.Background(), "issue-list", []byte(`{}`))
	if err == nil || !strings.Contains(err.Error(), "secretRef=secret:missing-gh-token") {
		t.Fatalf("secretRef 缺失应显式报错，得 err=%v", err)
	}
	if called {
		t.Fatal("secretRef 解析失败时不得发出 HTTP 请求或回退 env")
	}
}

// TestOpsWrapperOwnerDerivationFromRuntime 硬验收③：params/config.owner 皆未声明时，
// 从 ghwatch runtime.repos 推导 owner/repo，issue-list 自动命中正确端点。
func TestOpsWrapperOwnerDerivationFromRuntime(t *testing.T) {
	rt := map[string]any{
		"ghIssueWatch": map[string]any{
			"repos": []any{"friddle-self-recursive-agent/core_system_workservice"},
		},
	}
	owner, repo := DefaultRepoFromRuntime(rt)
	if owner != "friddle-self-recursive-agent" || repo != "core_system_workservice" {
		t.Fatalf("DefaultRepoFromRuntime 不符: owner=%q repo=%q", owner, repo)
	}

	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.RequestURI()
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srv.Close()

	w := WrapOpsConnector(&stubInnerOps{}, Resolver{
		SecretRef: "cored-gh-token",
		Secrets:   fakeSecretStore{vals: map[string]string{"cored-gh-token": "tok"}},
		Getenv:    func(string) string { return "" },
	}, owner, repo)
	_ = w.ApplyConfig([]byte(`{"mode":"http","baseUrl":"` + srv.URL + `"}`))

	if _, err := w.Invoke(context.Background(), "issue-list", []byte(`{"repo":"core_system_workservice"}`)); err != nil {
		t.Fatalf("issue-list owner 推导应成功: %v", err)
	}
	if gotPath != "/repos/friddle-self-recursive-agent/core_system_workservice/issues?state=open" {
		t.Fatalf("推导路径不符: %s", gotPath)
	}
}

// TestOpsWrapperDelegatesCLIAbsentRefAndRepoPush mode=cli 有 gh CLI 且未声明 secretRef 时
// 保持 CLI 委托（并补齐推导 owner）；repo-push 恒委托底层。
func TestOpsWrapperDelegatesCLIAbsentRefAndRepoPush(t *testing.T) {
	inner := &stubInnerOps{}
	w := WrapOpsConnector(inner, Resolver{SecretRef: ""}, "friddle-self-recursive-agent", "core_system_workservice")
	w.SetLookPath(func(string) (string, error) { return "/usr/bin/gh", nil })

	if _, err := w.Invoke(context.Background(), "issue-list", []byte(`{"repo":"core_system_workservice"}`)); err != nil {
		t.Fatalf("CLI 委托失败: %v", err)
	}
	if len(inner.calls) != 1 || inner.calls[0].op != "issue-list" {
		t.Fatalf("应委托给底层 CLI: %+v", inner.calls)
	}
	var got map[string]any
	_ = json.Unmarshal([]byte(inner.calls[0].params), &got)
	if got["owner"] != "friddle-self-recursive-agent" {
		t.Fatalf("CLI 委托也应带推导 owner，得 %s", inner.calls[0].params)
	}

	// repo-push 恒委托底层，即便声明了 secretRef 且无 gh CLI。
	w2 := WrapOpsConnector(inner, Resolver{
		SecretRef: "cored-gh-token",
		Secrets:   fakeSecretStore{vals: map[string]string{"cored-gh-token": "tok"}},
	}, "friddle-self-recursive-agent", "core_system_workservice")
	w2.SetLookPath(func(string) (string, error) { return "", errors.New("no gh") })
	if _, err := w2.Invoke(context.Background(), "repo-push", []byte(`{"dir":"/tmp/r"}`)); err != nil {
		t.Fatalf("repo-push 应委托底层: %v", err)
	}
	if len(inner.calls) != 2 || inner.calls[1].op != "repo-push" {
		t.Fatalf("repo-push 未委托底层: %+v", inner.calls)
	}
}

func TestSecretRefFromProviderYAML(t *testing.T) {
	raw := []byte("apiVersion: core/v1\nkind: Provider\nmetadata: {name: gh, scope: global}\nspec:\n  auth:\n    secret:\n      source: secret:cored-gh-token\n")
	if got := SecretRefFromProviderYAML(raw); got != "secret:cored-gh-token" {
		t.Fatalf("Provider auth.secret.source 解析不符: %q", got)
	}
	raw2 := []byte("spec:\n  config:\n    secretRef: cored-gh-token\n")
	if got := SecretRefFromProviderYAML(raw2); got != "cored-gh-token" {
		t.Fatalf("Provider config.secretRef 解析不符: %q", got)
	}
}
