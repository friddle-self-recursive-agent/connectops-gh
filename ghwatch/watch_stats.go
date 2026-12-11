// watch_stats.go —— 断流修复与观测锚（issue #175）。
//
// 断流根因（#175 活体排查，2026-12-01 复核：现场 event_log GhIssueEvent=214、seen 账
// 已连续记账——历史断流形态发生在下述两个结构缺口的组合窗口）：
//  1. **单 repo 失败饿死整拍**：旧 PollOnce 循环内整体 return err——排序靠前的 repo
//     出错即整体中断，后续 repo 本拍不扫（断流点：一个 repo 的连接器抖动=全部 repo
//     停摆，且无「哪个 repo 断了」的可见性）；
//  2. **save 缺席窗口**：seen 落盘只在全 repo 成功后执行——部分成功拍（已发布事件）
//     的 seen 账不落盘，进程重启即重放已产事件（总线窗口去重兜住重复事件，但 seen↔
//     event_log 一致性破口：重启窗口内 seen 缺行——#175 观察到的「seen 账仅 1 条」
//     即此词形）。
//
// 修复：per-repo 错误隔离 + 每拍终了无条件 save + 每拍观测锚（polled/new/seen/filtered/
// per-repo errors——断流可归因）+ 连续全失败拍升级告警、恢复即报 recovered。
package ghwatch

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

)

// pollStats 单拍扫描统计（观测锚载荷）。
type pollStats struct {
	Repos      int      // 本拍声明 repo 数
	Polled     int      // issue-list 返回条数（label 过滤前）
	New        int      // 本拍新产事件数
	SeenSkips  int      // 已 seen 跳过数
	Filtered   int      // label 过滤数
	MaxCapped  bool     // maxPerPoll 截断发生
	Errors     []string // per-repo 错误注记（repo: err 原文）
	FullFail   bool     // 全 repo 失败（本拍零扫描成功）
	Recovered  bool     // 本拍自连续失败中恢复（ConsecFail 归零拍）
	PrevFail   int      // 恢复拍的前连续失败数（Recovered=true 时有值）
	ConsecFail int      // 拍后连续全失败计数（断流进行中判据）
}

// Stats 断流观测投影（并发安全快照；诊断面可挂）。
type Stats struct {
	Polls        int64    // 累计拍数
	Events       int64    // 累计新产事件
	LastNew      int      // 最近一拍新产数
	LastPolled   int      // 最近一拍扫描条数
	ConsecFail   int      // 当前连续全失败拍数（>0=断流进行中）
	LastError    string   // 最近一条错误注记原文（空=无）
	RepoFailLast []string // 最近一拍失败 repo 列表
}

// Stats 查询（并发安全）。
func (w *Watcher) Stats() Stats {
	w.mu.Lock()
	defer w.mu.Unlock()
	return Stats{
		Polls: w.st.Polls, Events: w.st.Events, LastNew: w.st.lastNew,
		LastPolled: w.st.lastPolled, ConsecFail: w.st.consecFail,
		LastError: w.st.lastError, RepoFailLast: append([]string{}, w.st.lastFailRepos...),
	}
}

// PollOnceTyped 带统计的扫描发布。per-repo 隔离：单 repo 失败注记后继续；单条发布失败
// 注记继续（不落 seen——下拍重试该条）；每拍终了无条件 save。
func (w *Watcher) PollOnceTyped(ctx context.Context) ([]string, pollStats, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.st.Polls++
	// #205 单拍数据面时限（与 per-repo 隔离共存：超时=本拍各 repo 均报错注记，照常落盘）。
	ctx, cancel := context.WithTimeout(ctx, w.PollBudget())
	defer cancel()
	state := w.cfg.State
	if state == "" {
		state = "open"
	}
	repos := append([]string(nil), w.cfg.Repos...)
	sort.Strings(repos)
	max := w.cfg.MaxPerPoll
	if max <= 0 {
		max = 20
	}
	ps := pollStats{Repos: len(repos)}
	var out []string
	var firstErr error
	noteErr := func(note string) {
		ps.Errors = append(ps.Errors, note)
		w.st.lastError = note
		if firstErr == nil {
			firstErr = errors.New(note)
		}
	}
	for _, repo := range repos {
		refs, err := w.list.Issues(ctx, repo, state)
		if err != nil {
			// per-repo 隔离（#175 断流点消除）：注记继续，不饿死其余 repo。
			w.st.lastFailRepos = append(w.st.lastFailRepos, repo)
			noteErr(fmt.Sprintf("issue-list repo=%s: %v（%s）", repo, err, w.credDiagnosis()))
			continue
		}
		ps.Polled += len(refs)
		sort.Slice(refs, func(i, j int) bool { return refs[i].Number < refs[j].Number })
		capped := false
		for _, it := range refs {
			if w.cfg.Label != "" && !hasLabel(it.Labels, w.cfg.Label) {
				ps.Filtered++
				continue
			}
			key := DedupKey(it.Repo, it.Number)
			if _, ok := w.seen[key]; ok {
				ps.SeenSkips++
				continue
			}
			if len(out) >= max {
				capped = true
				break
			}
			level, err := w.sink.EventLevel(EventType)
			if err != nil {
				return out, ps, err // 注册表闸门（Enabled 已挡，防御性再断——结构性错误直接上抛）
			}
			e := EventEnvelope{
				Type:     EventType,
				Source:   EventSource,
				Involved: fmt.Sprintf("Repository/global/%s#%d", it.Repo, it.Number),
				DedupKey: key,
				Level:    level,
			}
			if err := w.sink.Publish(e); err != nil {
				noteErr(repo + ": publish " + key + ": " + err.Error())
				continue
			}
			w.seen[key] = time.Now().UTC().Format(time.RFC3339)
			out = append(out, key)
			ps.New++
		}
		if capped {
			ps.MaxCapped = true
			break
		}
	}
	ps.FullFail = len(repos) > 0 && len(ps.Errors) == len(repos)
	if ps.FullFail {
		w.st.consecFail++
	} else {
		if w.st.consecFail > 0 {
			ps.Recovered = true
			ps.PrevFail = w.st.consecFail
		}
		w.st.consecFail = 0
		if !ps.FullFail && len(ps.Errors) == 0 {
			w.st.lastFailRepos = nil
		}
	}
	ps.ConsecFail = w.st.consecFail
	w.st.Events += int64(ps.New)
	w.st.lastNew = ps.New
	w.st.lastPolled = ps.Polled
	w.save() // 每拍终了无条件落盘（部分成功拍 seen 也落——重启零重放，#175 缺口 2 消除）
	return out, ps, firstErr
}
