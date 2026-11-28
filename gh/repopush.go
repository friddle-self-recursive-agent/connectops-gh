// repopush.go —— repo-push op：批量修复分支的交叉汇总提交（2026-11-28 用户令「最后交叉汇总。
// 提交代码 push」——workflow 发版判定域的 git 执行半边）。
//
// 语义：本地检出目录内——①fetch origin；②收集「前缀分支 ∧ 未并入基线」的修复分支
// （子链 developer-system 会话按约定 branchPrefix=agent/ 建 worktree 分支提交）；③逐支
// --no-ff 并入基线（冲突=中止整批显式失败——不半推不静默）；④push 基线到 origin；⑤清理
// 已并分支与其 worktree。产出 JSON {merged, pushed, worktrees}（零 decision 词=机械 advance
// 收束——发版与否由 merge judge 的判断边决定，push 不代判）。
//
// 边界：本 op 是 git 域（本机检出+网络 push），不经 ghRequest 双通道（route/REST 不适用）；
// push 凭据=检出自身的 remote 配置（https+GH_TOKEN 凭 helper/ssh key——部署侧既有登录态），
// 本 op 零 token 组装零凭据拼接。params.dir 缺席=显式失败（不猜检出位置）。
package gh

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
)

// repoPushParams repo-push op 参数声明形态（JSON；dir 必带，其余缺省见常量）。
type repoPushParams struct {
	Dir          string   `json:"dir"`          // 本地检出目录（必填——显式缺口不猜测）
	BranchPrefix string   `json:"branchPrefix"` // 修复分支前缀（缺省 agent/——workflow systemBindings.developerSystem.conventions 同词形）
	BaseBranch   string   `json:"baseBranch"`   // 基线分支（缺省 main）
	Remote       string   `json:"remote"`       // 远端名（缺省 origin）
	Only         []string `json:"only"`         // 只并这些分支（本批子链锚定集——不碰历史 agent/* 在制支；空=前缀全集）
}

// repoPush 缺省词形。
const (
	defaultBranchPrefix = "agent/"
	defaultBaseBranch   = "main"
	defaultRemote       = "origin"
)

// gitRun 一次 git 子进程（dir 为工作目录；失败带 stderr 人读面）。
func gitRun(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		return out.String(), fmt.Errorf("git %s: %w（%s）", strings.Join(args, " "), err, strings.TrimSpace(errOut.String()))
	}
	return out.String(), nil
}

// repoPush repo-push op 执行体（Invoke 前置分派——API 双通道不适用本 op）。
func repoPush(ctx context.Context, raw []byte) ([]byte, error) {
	var p repoPushParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, fmt.Errorf("repo-push: params 不可解析: %w", err)
		}
	}
	if strings.TrimSpace(p.Dir) == "" {
		return nil, fmt.Errorf("repo-push: 缺 dir（本地检出位置未声明——显式缺口不猜测）")
	}
	if p.BranchPrefix == "" {
		p.BranchPrefix = defaultBranchPrefix
	}
	if p.BaseBranch == "" {
		p.BaseBranch = defaultBaseBranch
	}
	if p.Remote == "" {
		p.Remote = defaultRemote
	}
	if _, err := gitRun(ctx, p.Dir, "rev-parse", "--is-inside-work-tree"); err != nil {
		return nil, fmt.Errorf("repo-push: %s 非工作检出（%w）", p.Dir, err)
	}
	if _, err := gitRun(ctx, p.Dir, "fetch", p.Remote, "--prune"); err != nil {
		return nil, fmt.Errorf("repo-push: fetch 失败: %w", err)
	}
	// 修复分支收集：本地分支 ∧ 前缀命中 ∧ 未并入基线（已并/历史残支零动作）；
	// Only 在场=进一步收窄到本批锚定集（前缀仍是硬闸——越前缀的 only 项不收）。
	out, err := gitRun(ctx, p.Dir, "branch", "--format=%(refname:short)")
	if err != nil {
		return nil, fmt.Errorf("repo-push: 分支枚举失败: %w", err)
	}
	onlySet := map[string]bool{}
	for _, b := range p.Only {
		if strings.HasPrefix(b, p.BranchPrefix) {
			onlySet[strings.TrimSpace(b)] = true
		}
	}
	var pending []string
	for _, b := range strings.Split(out, "\n") {
		b = strings.TrimSpace(b)
		if b == "" || !strings.HasPrefix(b, p.BranchPrefix) {
			continue
		}
		if len(onlySet) > 0 && !onlySet[b] {
			continue // 本批未锚定（历史在制支不并——交叉汇总只汇总本批）
		}
		// is-ancestor 语义：退出码 0=已并入（输出空）→跳过；退出码 1（err 非 nil）=未并入→收集。
		if _, merr := gitRun(ctx, p.Dir, "merge-base", "--is-ancestor", b, p.BaseBranch); merr == nil {
			continue
		}
		pending = append(pending, b)
	}
	mergedList := make([]string, 0, len(pending))
	for _, b := range pending {
		if _, err := gitRun(ctx, p.Dir, "merge", "--no-ff", "-m",
			fmt.Sprintf("merge %s (auto batch push)", b), b); err != nil {
			_, _ = gitRun(ctx, p.Dir, "merge", "--abort") // 冲突=整批中止（不半推——缺口可见）
			return nil, fmt.Errorf("repo-push: 合并 %s 失败（已中止整批——冲突需人工）: %w", b, err)
		}
		mergedList = append(mergedList, b)
	}
	if len(mergedList) == 0 {
		return []byte(`{"merged":[],"pushed":false,"note":"无待并修复分支（前缀 ` + p.BranchPrefix + ` 均已并入 ` + p.BaseBranch + ` 或不存在）"}`), nil
	}
	if _, err := gitRun(ctx, p.Dir, "push", p.Remote, p.BaseBranch); err != nil {
		return nil, fmt.Errorf("repo-push: push %s 失败: %w", p.BaseBranch, err)
	}
	// 清理：已并分支 -d（安全删——仅已并入才成功）+ 其 worktree remove。
	worktrees := []string{}
	if wtOut, err := gitRun(ctx, p.Dir, "worktree", "list", "--porcelain"); err == nil {
		cur := map[string]string{}
		var wtPath string
		for _, line := range strings.Split(wtOut, "\n") {
			if strings.HasPrefix(line, "worktree ") {
				wtPath = strings.TrimSpace(strings.TrimPrefix(line, "worktree "))
			} else if strings.HasPrefix(line, "branch ") && wtPath != "" && strings.Contains(wtPath, "/worktrees/") {
				cur[strings.TrimSpace(strings.TrimPrefix(line, "branch refs/heads/"))] = wtPath
				wtPath = ""
			}
		}
		for _, b := range mergedList {
			if wtPath, ok := cur[b]; ok {
				if _, err := gitRun(ctx, p.Dir, "worktree", "remove", "--force", wtPath); err == nil {
					worktrees = append(worktrees, wtPath)
				}
			}
		}
	}
	for _, b := range mergedList {
		_, _ = gitRun(ctx, p.Dir, "branch", "-d", b) // 已并入=必成功；失败只注记（worktree 占用等）
	}
	outBytes, _ := json.Marshal(map[string]any{
		"merged": mergedList, "pushed": true, "base": p.BaseBranch, "worktrees": worktrees,
	})
	return outBytes, nil
}
