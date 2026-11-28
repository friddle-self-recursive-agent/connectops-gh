// repopush_test.go —— repo-push op 单测（本地 bare 远端全离线——2026-11-28 批量 fan-out
// 交叉汇总提交面：only 收窄/已并跳过/合并 push 证据三断言）。
package gh

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"testing"
)

// gitInit 辅助：dir 内跑 git 命令（测试专用——错误即 Fatal）。
func gitInit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "HOME="+dir) // 隔离全局配置
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v（%s）", args, err, out)
	}
	return string(out)
}

func TestRepoPush(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	origin := root + "/origin.git"
	work := root + "/work"
	gitInit(t, root, "init", "--bare", "-b", "main", origin)
	gitInit(t, root, "clone", origin, work)
	gitInit(t, work, "config", "user.email", "t@t")
	gitInit(t, work, "config", "user.name", "t")
	os.WriteFile(work+"/main.txt", []byte("base"), 0o644)
	gitInit(t, work, "add", "-A")
	gitInit(t, work, "commit", "-m", "base")
	gitInit(t, work, "push", "origin", "main")
	// 修复支：agent/issue-7 一笔提交（only 锚定）+ agent/legacy 一笔提交（非本批——不并）。
	gitInit(t, work, "checkout", "-b", "agent/issue-7")
	os.WriteFile(work+"/fix7.txt", []byte("fix7"), 0o644)
	gitInit(t, work, "add", "-A")
	gitInit(t, work, "commit", "-m", "fix: #7")
	gitInit(t, work, "checkout", "main")
	gitInit(t, work, "checkout", "-b", "agent/legacy")
	os.WriteFile(work+"/legacy.txt", []byte("legacy"), 0o644)
	gitInit(t, work, "add", "-A")
	gitInit(t, work, "commit", "-m", "legacy wip")
	gitInit(t, work, "checkout", "main")

	raw, _ := json.Marshal(repoPushParams{Dir: work, Only: []string{"agent/issue-7"}})
	out, err := repoPush(ctx, raw)
	if err != nil {
		t.Fatalf("repoPush: %v", err)
	}
	var res struct {
		Merged  []string `json:"merged"`
		Pushed  bool     `json:"pushed"`
	}
	if json.Unmarshal(out, &res) != nil || !res.Pushed || len(res.Merged) != 1 || res.Merged[0] != "agent/issue-7" {
		t.Fatalf("repo-push 回执不符（欲 merged=[agent/issue-7] pushed=true，得 %s）", out)
	}
	// legacy 未被并（only 收窄——历史在制支不碰）。
	if c := gitInit(t, work, "branch", "--list", "agent/legacy"); c == "" {
		t.Fatal("agent/legacy 分支不应被清理")
	}
	// 基线含修复内容（push 前本地 merge 已落）。
	if c := gitInit(t, work, "show", "main:fix7.txt"); c != "fix7" {
		t.Fatalf("main 应含 fix7.txt（得 %q）", c)
	}
	// 幂等二跑：零待并（已并分支不再收）。
	out2, err := repoPush(ctx, raw)
	if err != nil {
		t.Fatalf("repoPush 幂等二跑: %v", err)
	}
	if !containsField(string(out2), `"pushed":false`) {
		t.Fatalf("二跑应零待并不 push（得 %s）", out2)
	}
}

func containsField(s, sub string) bool {
	return len(s) >= len(sub) && (func() bool {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
		return false
	})()
}
