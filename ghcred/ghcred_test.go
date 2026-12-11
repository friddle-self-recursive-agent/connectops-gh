package ghcred

import (
	"errors"
	"strings"
	"testing"
)

// fakeSecretStore 部署侧秘密库替身（零真实 secrets-db 依赖）。
type fakeSecretStore struct {
	vals map[string]string
}

func (s fakeSecretStore) Secret(name string) (string, error) {
	v, ok := s.vals[name]
	if !ok {
		return "", errors.New("secret 不存在: " + name)
	}
	return v, nil
}

// TestSecretRefResolution 用例①：secret ref 解析——声明 secretRef → secrets-db 取值，
// 零进程 env 依赖（硬验收：移除 GH_TOKEN env 后仍能取到 token）。
func TestSecretRefResolution(t *testing.T) {
	store := fakeSecretStore{vals: map[string]string{"cored-gh-token": "secret-store-token"}}
	r := Resolver{
		SecretRef: "secret:cored-gh-token",
		Secrets:   store,
		Getenv:    func(string) string { return "" }, // env 恒缺席——去 env 化硬验收
	}
	tok, note, err := r.Token()
	if err != nil {
		t.Fatalf("secretRef 解析应成功（env 缺席）: %v", err)
	}
	if tok != "secret-store-token" {
		t.Fatalf("token 应来自 secrets-db，得 %q", tok)
	}
	if !strings.Contains(note, "secretRef=secret:cored-gh-token") {
		t.Fatalf("sourceNote 应标明 secretRef 通路，得 %q", note)
	}
	if strings.Contains(note, "env 降级") {
		t.Fatalf("secretRef 通路不得冒充 env 降级，得 %q", note)
	}

	// 裸名归一（secretRef: cored-gh-token）走同一 secret: 通路。
	r2 := Resolver{SecretRef: "cored-gh-token", Secrets: store, Getenv: func(string) string { return "" }}
	tok2, _, err := r2.Token()
	if err != nil || tok2 != "secret-store-token" {
		t.Fatalf("裸名应补 secret: 归一后解析成功，得 tok=%q err=%v", tok2, err)
	}
}

// TestSecretRefMissingFailsExplicit 声明 ref 但 secrets-db 无此名=显式失败（R-ENG-15 不静默、不回退 env）。
func TestSecretRefMissingFailsExplicit(t *testing.T) {
	r := Resolver{
		SecretRef: "secret:missing-token",
		Secrets:   fakeSecretStore{vals: map[string]string{}},
		Getenv:    func(string) string { return "env-should-not-be-used" },
	}
	tok, _, err := r.Token()
	if err == nil || tok != "" {
		t.Fatalf("secretRef 解析失败应显式报错且不回退 env，得 tok=%q err=%v", tok, err)
	}
	if !strings.Contains(err.Error(), "secretRef=secret:missing-token") {
		t.Fatalf("错误须带因由 secretRef，得 %v", err)
	}
}

// TestEnvDegradeNote 用例②：env 降级注记——声明面缺 ref 才回退 env，且注记显式可见。
func TestEnvDegradeNote(t *testing.T) {
	r := Resolver{
		SecretRef: "",
		Secrets:   fakeSecretStore{vals: map[string]string{}},
		Getenv: func(k string) string {
			if k == EnvFallbackVar {
				return "legacy-env-token"
			}
			return ""
		},
	}
	tok, note, err := r.Token()
	if err != nil {
		t.Fatalf("env 降级应取到 token: %v", err)
	}
	if tok != "legacy-env-token" {
		t.Fatalf("env 降级 token 不符，得 %q", tok)
	}
	if !strings.Contains(note, "env 降级") || !strings.Contains(note, "GH_TOKEN") {
		t.Fatalf("env 降级注记须显式可见，得 %q", note)
	}
}

// TestBothMissingDegradesExplicit ref 与 env 皆缺=未认证降级注记（不静默；REST 直连公开仓可跑）。
func TestBothMissingDegradesExplicit(t *testing.T) {
	r := Resolver{SecretRef: "", Secrets: nil, Getenv: func(string) string { return "" }}
	tok, note, err := r.Token()
	if err != nil || tok != "" {
		t.Fatalf("凭据全缺应未认证降级（空 token + 注记，无错），得 tok=%q err=%v", tok, err)
	}
	if !strings.Contains(note, "未认证限频面") {
		t.Fatalf("降级须显式注记，得 %q", note)
	}
}

// TestSecretRefFromRuntime scheme runtime 声明读取（缺席=空串=env 降级兼容期）。
func TestSecretRefFromRuntime(t *testing.T) {
	if got := SecretRefFromRuntime(nil); got != "" {
		t.Fatalf("nil runtime 应空串，得 %q", got)
	}
	rt := map[string]any{"ghIssueWatch": map[string]any{"secretRef": "secret:cored-gh-token"}}
	if got := SecretRefFromRuntime(rt); got != "secret:cored-gh-token" {
		t.Fatalf("secretRef 读取不符，得 %q", got)
	}
}
