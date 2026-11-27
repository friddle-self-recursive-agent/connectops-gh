// Package gh —— connectops-gh watch 桥（GhIssueEvent 自产首段）。
//
// 设计纪律（core_design/concepts/workflow.md §9c.1 / event.md 规则 8、12）：
//   - 生产者在连接器仓（connectops-gh），零引擎硬编码：cored 只注册 GhIssueEvent
//     类型并按 scheme.dispatch 路由，不认识 gh 语义；
//   - 外部变化经 OpsConnector 契约（issue-list）读取，dedupKey=gh-issue:<repo>:<num>
//     （scheme.yaml GhIssueEvent 行声明），同 issue 只产一次（状态文件幂等）；
//   - 事件经 cored 注入面 POST /v1/events 进同一条主干（类型注册闸门/去重/派发/
//     归档零旁路），source 由服务侧判定（注入恒 human，审计事实不由载荷声明）。
package gh

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// EventType 本桥产出的事件类型（scheme.yaml eventTypes 注册名，零硬编码于引擎）。
const EventType = "GhIssueEvent"

// DedupKey 生成 scheme 声明形态 dedupKey=gh-issue:<repo>:<num>。
func DedupKey(repo string, number int) string {
	return fmt.Sprintf("gh-issue:%s:%d", repo, number)
}

// IssueRef watch 桥关心的 Issue 指针（事件只带指针不带内容——event.md 规则 2）。
type IssueRef struct {
	Repo   string   `json:"repo"`
	Number int      `json:"number"`
	State  string   `json:"state"`
	Title  string   `json:"title"`
	Labels []string `json:"labels"`
}

// IssueLister 外部变化读取面（由 OpsConnector issue-list 实现；测试可替身）。
type IssueLister interface {
	Issues(ctx context.Context, repo, state string) ([]IssueRef, error)
}

// connectorLister OpsConnector 适配（issue-list op → IssueRef 集）。
type connectorLister struct{ c *Connector }

// NewConnectorLister 以 gh Connector 构造 IssueLister。
func NewConnectorLister(c *Connector) IssueLister { return &connectorLister{c: c} }

// Issues 走 connector issue-list（两通道同源，声明 mode 决定 cli/http）。
func (l *connectorLister) Issues(ctx context.Context, repo, state string) ([]IssueRef, error) {
	params, err := json.Marshal(map[string]any{"repo": repo, "state": state})
	if err != nil {
		return nil, err
	}
	out, err := l.c.Invoke(ctx, "issue-list", params)
	if err != nil {
		return nil, err
	}
	var raw []struct {
		Number int    `json:"number"`
		State  string `json:"state"`
		Title  string `json:"title"`
		Labels []struct {
			Name string `json:"name"`
		} `json:"labels"`
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, fmt.Errorf("issue-list 响应不可解析: %w", err)
	}
	refs := make([]IssueRef, 0, len(raw))
	for _, it := range raw {
		labels := make([]string, 0, len(it.Labels))
		for _, lb := range it.Labels {
			labels = append(labels, lb.Name)
		}
		refs = append(refs, IssueRef{Repo: repo, Number: it.Number, State: it.State, Title: it.Title, Labels: labels})
	}
	return refs, nil
}

// PublishResult 一次事件发布回执（与 cored 注入面回执同源）。
type PublishResult struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	DedupKey string `json:"dedupKey"`
	Level    string `json:"level"`
	Source   string `json:"source"`
	Involved string `json:"involved"`
}

// Publisher 事件发布面（cored POST /v1/events；可替身）。
type Publisher interface {
	Publish(ctx context.Context, ev PublishResult) error
}

// coredPublisher cored 注入面实现（subject=connectops-gh-watch 审计留痕）。
type coredPublisher struct {
	addr   string
	client *http.Client
}

// NewCoredPublisher 构造 cored 注入面发布器（addr 如 http://127.0.0.1:45671）。
func NewCoredPublisher(addr string, client *http.Client) Publisher {
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	return &coredPublisher{addr: strings.TrimRight(addr, "/"), client: client}
}

// Publish 发布一条事件；非 2xx 显式失败（不静默吞）。
func (p *coredPublisher) Publish(ctx context.Context, ev PublishResult) error {
	body, err := json.Marshal(map[string]any{
		"type": ev.Type, "involved": ev.Involved, "level": ev.Level,
		"dedupKey": ev.DedupKey,
		"subject":  map[string]any{"user": "connectops-gh-watch", "roles": []string{"role/global/admin"}},
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.addr+"/v1/events", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("POST /v1/events: HTTP %d（%s）", resp.StatusCode, strings.TrimSpace(string(out)))
	}
	return nil
}

// watchedState 状态文件（seen[dedupKey]=首次发布时间；发布成功才落盘=幂等不丢事件）。
type watchedState struct {
	Seen map[string]string `json:"seen"`
}

// Bridge watch 桥装配（lister 读外部、publisher 进总线、stateFile 记幂等）。
type Bridge struct {
	Lister    IssueLister
	Publisher Publisher
	StateFile string
	Repos     []string
	Label     string // 空=不过滤；非空=必须含该 label（如 needs-triage）
	State     string // issue 状态过滤（缺省 open）
	now       func() time.Time
}

// Published 本拍新产出的事件（验收投影用）。
type Published struct {
	Repo     string `json:"repo"`
	Number   int    `json:"number"`
	DedupKey string `json:"dedupKey"`
	Involved string `json:"involved"`
}

// PollOnce 一轮扫描：新开/重开 Issue 产 GhIssueEvent（dedup 幂等）。
func (b *Bridge) PollOnce(ctx context.Context) ([]Published, error) {
	st, err := b.load()
	if err != nil {
		return nil, err
	}
	state := b.State
	if state == "" {
		state = "open"
	}
	repos := append([]string(nil), b.Repos...)
	sort.Strings(repos) // 确定性扫描序
	var out []Published
	for _, repo := range repos {
		refs, err := b.Lister.Issues(ctx, repo, state)
		if err != nil {
			return out, fmt.Errorf("issue-list repo=%s: %w", repo, err)
		}
		sort.Slice(refs, func(i, j int) bool { return refs[i].Number < refs[j].Number })
		for _, it := range refs {
			if b.Label != "" && !hasLabel(it.Labels, b.Label) {
				continue
			}
			key := DedupKey(it.Repo, it.Number)
			if _, ok := st.Seen[key]; ok {
				continue
			}
			involved := fmt.Sprintf("Repository/%s/%s#%d", "global", it.Repo, it.Number)
			if err := b.Publisher.Publish(ctx, PublishResult{
				Type: EventType, Involved: involved, Level: "info", DedupKey: key,
			}); err != nil {
				return out, fmt.Errorf("publish %s: %w", key, err)
			}
			st.Seen[key] = b.clock().UTC().Format(time.RFC3339)
			out = append(out, Published{Repo: it.Repo, Number: it.Number, DedupKey: key, Involved: involved})
		}
	}
	if err := b.save(st); err != nil {
		return out, err
	}
	return out, nil
}

// Run 周期扫描（--loop；缺省一轮由 PollOnce 直接调）。
func (b *Bridge) Run(ctx context.Context, interval time.Duration) error {
	if interval <= 0 {
		interval = time.Minute
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if _, err := b.PollOnce(ctx); err != nil {
			fmt.Fprintf(os.Stderr, "gh-watch: 本拍失败: %v\n", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}

func (b *Bridge) clock() time.Time {
	if b.now != nil {
		return b.now()
	}
	return time.Now()
}

func (b *Bridge) load() (watchedState, error) {
	st := watchedState{Seen: map[string]string{}}
	if b.StateFile == "" {
		return st, nil
	}
	data, err := os.ReadFile(b.StateFile)
	if os.IsNotExist(err) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(data, &st); err != nil {
		return st, fmt.Errorf("state 文件损坏: %w", err)
	}
	if st.Seen == nil {
		st.Seen = map[string]string{}
	}
	return st, nil
}

func (b *Bridge) save(st watchedState) error {
	if b.StateFile == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(b.StateFile), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp := b.StateFile + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, b.StateFile)
}

func hasLabel(labels []string, want string) bool {
	for _, l := range labels {
		if l == want {
			return true
		}
	}
	return false
}
