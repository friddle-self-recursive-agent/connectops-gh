// watch_stats_test.go —— 断流修复验收（issue #175）：
// per-repo 错误隔离（单 repo 失败不饿死其余 repo）、部分成功拍 seen 落盘、
// 连续全失败计数与恢复锚、Stats 投影。
package ghwatch

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

)

// repoLister 按 repo 分发响应（单 repo 故障替身）。
type repoLister struct {
	refs map[string][]IssueRef
	errs map[string]error
}

func (r *repoLister) Issues(_ context.Context, repo, _ string) ([]IssueRef, error) {
	if err, ok := r.errs[repo]; ok {
		return nil, err
	}
	return r.refs[repo], nil
}

func newStatsWatcher(t *testing.T, list Lister, repos []string, seenPath string) *Watcher {
	t.Helper()
	w, err := New(testSink(), list,
		Config{Interval: "1m", Repos: repos, Label: "needs-triage", State: "open"}, seenPath)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return w
}

func TestPollOnceIsolatesRepoFailure(t *testing.T) {
	list := &repoLister{
		refs: map[string][]IssueRef{
			"b-repo": {{Repo: "b-repo", Number: 2, State: "open", Title: "t2", Labels: []string{"needs-triage"}}},
		},
		errs: map[string]error{"a-repo": errors.New("conn timeout")},
	}
	w := newStatsWatcher(t, list, []string{"a-repo", "b-repo"}, "")
	keys, ps, err := w.PollOnceTyped(context.Background())
	if err == nil {
		t.Fatal("应携带首条 repo 错误（可见不静默）")
	}
	if len(keys) != 1 || keys[0] != "gh-issue:b-repo:2" {
		t.Fatalf("单 repo 失败不饿死其余 repo：keys=%v", keys)
	}
	if len(ps.Errors) != 1 || ps.FullFail {
		t.Fatalf("错误注记/FullFail 判定不符：%+v", ps)
	}
	if w.Stats().ConsecFail != 0 {
		t.Fatalf("部分成功拍不计入连续失败：%+v", w.Stats())
	}
}

func TestPollOnceFullFailCountsAndRecovers(t *testing.T) {
	list := &repoLister{errs: map[string]error{"a-repo": errors.New("down")}}
	w := newStatsWatcher(t, list, []string{"a-repo"}, "")
	for i := 0; i < 3; i++ {
		_, ps, _ := w.PollOnceTyped(context.Background())
		if !ps.FullFail || ps.ConsecFail != i+1 {
			t.Fatalf("连续失败计数：%+v", ps)
		}
	}
	if st := w.Stats(); st.ConsecFail != 3 || st.LastError == "" {
		t.Fatalf("Stats 断流进行中投影：%+v", st)
	}
	list.errs = nil
	list.refs = map[string][]IssueRef{"a-repo": {
		{Repo: "a-repo", Number: 5, State: "open", Title: "t5", Labels: []string{"needs-triage"}}}}
	_, ps, _ := w.PollOnceTyped(context.Background())
	if !ps.Recovered || ps.PrevFail != 3 || ps.New != 1 {
		t.Fatalf("恢复拍锚不符：%+v", ps)
	}
	if st := w.Stats(); st.ConsecFail != 0 {
		t.Fatalf("恢复后计数清零：%+v", st)
	}
}

func TestPartialSuccessSavesSeen(t *testing.T) {
	dir := t.TempDir()
	seen := filepath.Join(dir, "seen.json")
	list := &repoLister{
		refs: map[string][]IssueRef{
			"b-repo": {{Repo: "b-repo", Number: 2, State: "open", Title: "t2", Labels: []string{"needs-triage"}}},
		},
		errs: map[string]error{"a-repo": errors.New("down")},
	}
	w := newStatsWatcher(t, list, []string{"a-repo", "b-repo"}, seen)
	if _, _, err := w.PollOnceTyped(context.Background()); err == nil {
		t.Fatal("预置：部分失败拍应带错误")
	}
	if _, err := os.Stat(seen); err != nil {
		t.Fatalf("部分成功拍 seen 也应落盘（重启零重放——#175 缺口 2 消除）：%v", err)
	}
	// 重启装载：已产条目不重放。
	w2, err := New(testSink(), list,
		Config{Interval: "1m", Repos: []string{"a-repo", "b-repo"}, Label: "needs-triage"}, seen)
	if err != nil {
		t.Fatalf("重启装载: %v", err)
	}
	keys, _, _ := w2.PollOnceTyped(context.Background())
	if len(keys) != 0 {
		t.Fatalf("重启后已产条目不应重放：%v", keys)
	}
}

func TestStatsProjectsCumulative(t *testing.T) {
	list := &repoLister{refs: map[string][]IssueRef{"a-repo": {
		{Repo: "a-repo", Number: 1, State: "open", Title: "t1", Labels: []string{"needs-triage"}}}}}
	w := newStatsWatcher(t, list, []string{"a-repo"}, "")
	w.PollOnceTyped(context.Background())
	w.PollOnceTyped(context.Background()) // 第二拍幂等跳过
	st := w.Stats()
	if st.Polls != 2 || st.Events != 1 || st.LastNew != 0 || st.LastPolled != 1 {
		t.Fatalf("累计投影不符：%+v", st)
	}
}
