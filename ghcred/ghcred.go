// Package ghcred —— GitHub 凭据面统一解析（issue #329：承接 #300 遗留——废除裸
// GH_TOKEN env 依赖，改走 scheme/config 声明 secretRef → provider/secrets-db 解析
// → 内存持有）。
//
// 纪律（R-ENG-15 显式失败、provider.md 规则 2 引用式取值）：
//   - 声明面 secretRef 非空 → connectors.ResolveSecret（secret:/env: 引用）取真值；
//     解析失败/空值 = 显式错误，绝不静默降级成空凭据或裸 env。
//   - 兼容期：声明面缺 secretRef 才回退进程 env GH_TOKEN，且返回注记「env 降级」
//     供日志/诊断面显式可见。
//   - 声明面缺 ref 且 env 缺席 = 未认证降级注记（REST 直连公开仓/httptest 可跑，不静默）；
package ghcred

import (
	"fmt"
	"os"
	"strings"

	"github.com/friddle-self-recursive-agent/core_system_workservice/connectors"
	"gopkg.in/yaml.v3"
)

const (
	// DefaultSecretRef 缺省声明引用（部署侧 secretstore 名 cored-gh-token；零明文入库）。
	DefaultSecretRef = "secret:cored-gh-token"
	// EnvFallbackVar 兼容期裸 env 名（仅在声明面缺 secretRef 时回退）。
	EnvFallbackVar = "GH_TOKEN"
	// EnvDegradeNote env 降级注记词形。
	EnvDegradeNote = "env 降级（GH_TOKEN；声明面缺 secretRef）"
)

// Resolver 一次 GH 凭据解析的装配快照（装配层注入 SecretStore + scheme 声明值）。
// Getenv 缺省 os.Getenv（测试可注入假体——零真实进程 env 依赖的硬验收面）。
type Resolver struct {
	SecretRef string                 // 声明面引用式取值（secret:cored-gh-token / env:GH_TOKEN）；裸名默认补 secret:
	Secrets   connectors.SecretStore // 部署侧秘密库（nil=secret: 引用缺口可见报错）
	Getenv    func(string) string    // 缺省 os.Getenv
	EnvVar    string                 // 兼容期 env 降级变量名（缺省 GH_TOKEN）
}

// NormalizeRef 引用式归一：裸名（无前缀）按 secret:<name> 处理；已有 secret:/env: 原样。
// 其余前缀（vault:/keychain:）交 ResolveSecret 显式拒绝（declared-deferred）。
func NormalizeRef(ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return ""
	}
	if strings.HasPrefix(ref, "secret:") || strings.HasPrefix(ref, "env:") ||
		strings.HasPrefix(ref, "vault:") || strings.HasPrefix(ref, "keychain:") {
		return ref
	}
	return "secret:" + ref
}

// Token 取一次凭据，返回 (token, sourceNote, err)：
//   - sourceNote 标明取用通路（secretRef=<ref> / env 降级注记）；成功时非空。
//   - err 非空即显式失败（R-ENG-15）——调用方不得拿空 token 冒充可用。
func (r Resolver) Token() (string, string, error) {
	getenv := r.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	ref := NormalizeRef(r.SecretRef)
	if ref != "" {
		tok, err := connectors.ResolveSecret(ref, r.Secrets, getenv)
		if err != nil {
			return "", "", fmt.Errorf("GH 凭据解析失败（secretRef=%s）：%w", ref, err)
		}
		if strings.TrimSpace(tok) == "" {
			return "", "", fmt.Errorf("GH 凭据解析为空（secretRef=%s）——显式失败不静默", ref)
		}
		return strings.TrimSpace(tok), "secretRef=" + ref, nil
	}
	// 兼容期：声明面缺 ref 才回退裸 env，且返回降级注记显式可见。
	envVar := strings.TrimSpace(r.EnvVar)
	if envVar == "" {
		envVar = EnvFallbackVar
	}
	if tok := strings.TrimSpace(getenv(envVar)); tok != "" {
		if envVar == EnvFallbackVar {
			return tok, EnvDegradeNote, nil
		}
		return tok, fmt.Sprintf("env 降级（%s；声明面缺 secretRef）", envVar), nil
	}
	// 兼容期：声明面缺 ref 且 env 缺席 → 未认证降级（显式注记，不静默；REST 直连仍可用——
	// #321 既有口径：httptest/公开仓读路零凭据可跑，note 照实标出未认证限频面）。
	return "", fmt.Sprintf("凭据缺席（secretRef 未声明且 env %s 未设——未认证限频面）", envVar), nil
}

// SecretRefFromRuntime 从 scheme spec.runtime.ghIssueWatch.secretRef 读声明值（缺席=空串=env 降级兼容期）。
func SecretRefFromRuntime(runtime map[string]any) string {
	if runtime == nil {
		return ""
	}
	m, _ := runtime["ghIssueWatch"].(map[string]any)
	ref, _ := m["secretRef"].(string)
	return strings.TrimSpace(ref)
}

// DefaultRepoFromRuntime 从 scheme spec.runtime.ghIssueWatch 推导缺省 owner 与首个 repo（#329：
// params/config.owner 未声明时由 ghwatch 的 owner 或 repos 中 owner/repo 词形推导，不空转）。
func DefaultRepoFromRuntime(runtime map[string]any) (owner, repo string) {
	if runtime == nil {
		return "", ""
	}
	m, _ := runtime["ghIssueWatch"].(map[string]any)
	if m == nil {
		return "", ""
	}
	if v, ok := m["owner"].(string); ok {
		owner = strings.TrimSpace(v)
	}
	var repos []string
	switch raw := m["repos"].(type) {
	case []any:
		for _, it := range raw {
			if s, ok := it.(string); ok && strings.TrimSpace(s) != "" {
				repos = append(repos, strings.TrimSpace(s))
			}
		}
	case []string:
		for _, s := range raw {
			if strings.TrimSpace(s) != "" {
				repos = append(repos, strings.TrimSpace(s))
			}
		}
	}
	for _, r := range repos {
		parts := strings.SplitN(r, "/", 2)
		if len(parts) == 2 {
			o, b := strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
			if owner == "" && o != "" {
				owner = o
			}
			if repo == "" && b != "" {
				repo = b
			}
		} else if repo == "" {
			repo = r
		}
	}
	return owner, repo
}

// SecretRefFromProviderYAML 从 Provider/global/gh YAML 读声明凭据引用（spec.auth.secret.source
// 优先，次选 spec.config.secretRef / spec.secretRef；缺席=空串）。
func SecretRefFromProviderYAML(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	var doc struct {
		Spec struct {
			SecretRef string `yaml:"secretRef"`
			Auth      struct {
				Secret struct {
					Source string `yaml:"source"`
					Ref    string `yaml:"ref"`
				} `yaml:"secret"`
			} `yaml:"auth"`
			Config struct {
				SecretRef string `yaml:"secretRef"`
				TokenRef  string `yaml:"tokenRef"`
			} `yaml:"config"`
		} `yaml:"spec"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return ""
	}
	for _, cand := range []string{
		doc.Spec.Auth.Secret.Source,
		doc.Spec.Auth.Secret.Ref,
		doc.Spec.Config.SecretRef,
		doc.Spec.Config.TokenRef,
		doc.Spec.SecretRef,
	} {
		if s := strings.TrimSpace(cand); s != "" {
			return s
		}
	}
	return ""
}
