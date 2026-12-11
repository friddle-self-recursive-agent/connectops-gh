package ghwatch

import (
	"context"
	"strings"
	"testing"
)

// captureOps issue-list 调用捕获替身（验证 params.owner/repo 推导词形）。
type captureOps struct {
	invokeFn func(op string, raw []byte) ([]byte, error)
}

func (c *captureOps) Type() string                    { return "connectops-gh" }
func (c *captureOps) Version() string                 { return "test" }
func (c *captureOps) Ops() []string                   { return []string{"issue-list"} }
func (c *captureOps) Probe(ctx context.Context) error { return nil }
func (c *captureOps) Invoke(ctx context.Context, op string, raw []byte) ([]byte, error) {
	return c.invokeFn(op, raw)
}

// TestDeriveOwner 用例④：issue-list owner 推导——params/config.owner 未声明时，
// 从 ghwatch 的 repo 列表（owner/repo 词形）推导，不再因缺 owner 空转。
func TestDeriveOwner(t *testing.T) {
	// 生产形如 friddle-self-recursive-agent/core_system_workservice。
	if got := DeriveOwner([]string{"friddle-self-recursive-agent/core_system_workservice"}); got != "friddle-self-recursive-agent" {
		t.Fatalf("owner 推导不符，得 %q", got)
	}
	// 多 repo 取首个带 owner 的词形。
	if got := DeriveOwner([]string{"bare-repo", "org-b/second"}); got != "org-b" {
		t.Fatalf("多 repo 应取首个带 owner，得 %q", got)
	}
	// 裸 repo 名无 owner 信息=空串（交 connector config.owner 兜底，不猜）。
	if got := DeriveOwner([]string{"core_system_workservice"}); got != "" {
		t.Fatalf("裸 repo 名应空串不猜，得 %q", got)
	}
}

// TestRepoName repo 词归一：owner/repo → 裸 repo（owner 由 params.owner 单独传）。
func TestRepoName(t *testing.T) {
	if got := RepoName("friddle-self-recursive-agent/core_system_workservice"); got != "core_system_workservice" {
		t.Fatalf("owner/repo 应归一为裸 repo，得 %q", got)
	}
	if got := RepoName("bare-repo"); got != "bare-repo" {
		t.Fatalf("裸 repo 原样，得 %q", got)
	}
}

// TestSecretRefConfigParse scheme runtime.ghIssueWatch.secretRef 解析（#329）。
func TestSecretRefConfigParse(t *testing.T) {
	cfg, ok := ghIssueWatchConfig(map[string]any{
		"ghIssueWatch": map[string]any{
			"interval":  "1m",
			"repos":     []any{"core_system_workservice"},
			"secretRef": "secret:cored-gh-token",
		},
	})
	if !ok || cfg.SecretRef != "secret:cored-gh-token" {
		t.Fatalf("secretRef 解析不符，得 %q ok=%v", cfg.SecretRef, ok)
	}
}

// TestConnectorIssuesOwnerDerivation connectorLister 缺 owner 时从 repo 词推导 params.owner。
func TestConnectorIssuesOwnerDerivation(t *testing.T) {
	c := &captureOps{
		invokeFn: func(op string, raw []byte) ([]byte, error) {
			if !strings.Contains(string(raw), `"owner":"friddle-self-recursive-agent"`) {
				t.Errorf("issue-list params 应带推导 owner，得 %s", raw)
			}
			if !strings.Contains(string(raw), `"repo":"core_system_workservice"`) {
				t.Errorf("issue-list params.repo 应归一为裸名，得 %s", raw)
			}
			return []byte(`[]`), nil
		},
	}
	l, ok := NewConnectorLister(c, "") // owner 未声明
	if !ok {
		t.Fatal("issue-list 在册应可用")
	}
	if _, err := l.Issues(context.Background(), "friddle-self-recursive-agent/core_system_workservice", "open"); err != nil {
		t.Fatalf("Issues: %v", err)
	}
}
