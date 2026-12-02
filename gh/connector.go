// Package gh —— connectops-gh：GitHub 工具调用域 OpsConnector（R-ENG-3 小概念仓，2026-11-27）。
//
// 定义与代码同仓（connector.md 规则 12）：objects/ 目录=WorkService/ConnectorOps/Provider
// 声明 YAML；本包=实现代码。依赖方向恒为本仓 → core_system_workservice 契约层（connectors
// 五方法接口），反向禁止。
//
// Ops 双通道（connector.md 规则 11，2026-11-27 用户裁决）：同一 op 语义、同一实现，两个
// 传输通道——
//   - cli  模式：本机 `gh api` 命令行（core_agent 默认）；
//   - http 模式：GitHub REST api.github.com + token（部署侧 k8s 部署默认）。
//
// 通道由 ConnectorOps/Provider 的 config.mode 声明决定，切通道零代码改动。
//
// op 集：issue-list / issue-get / issue-create / issue-comment / issue-label / issue-close /
// check-runs / release-create / release-list / workflow-dispatch / probe。
// gh-issue-trigger 与 agent-release 两条 workflow（core_design workflow.md §9c）即经本
// 连接器执行；业务 agent 运行报错默认走 issue-create 提 github issue。
//
// secret 口径（provider.md 规则 2/6）：token 一律引用式取值（env:GH_TOKEN 等），声明面永不
// 落明文；构建须可在无凭证下安全完成，真实取值推迟到 Invoke/Probe。
package gh

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/friddle-self-recursive-agent/core_system_workservice/connectors"
)

// TypeName 注册名（=ConnectorOps 对象名 connectops-gh）。
const TypeName = "connectops-gh"

// Version 实现版本（协议演进只加不改）。
const Version = "0.1.0"

// 超时纪律（issue #205：cored 进程内连拍超时——拍间隔误配小于 client 超时=拍间隔失效，
// 连拍堆积成超时假象）：缺省 30s；显式低于 5s 一律抬到 5s（0/负=缺省，不允许零超时挂死）。
const (
	defaultTimeout = 30
	minTimeout     = 5
)

// 默认 GitHub REST 入口（http 模式；可被 config.baseUrl 覆盖——GHE 部署同构）。
const defaultBaseURL = "https://api.github.com"

// Config 连接配置（来自 ConnectorOps spec.config / Provider config；全部声明值，零明文）。
type Config struct {
	Mode     string `json:"mode"`     // cli | http（缺省 cli——core_agent 默认；部署侧 k8s 部署显式 http）
	Owner    string `json:"owner"`    // 缺省 org（params 可逐调用覆盖）
	TokenEnv string `json:"tokenEnv"` // http 模式 token 环境变量名（缺省 GH_TOKEN——引用式取值）
	BaseURL  string `json:"baseUrl"`  // http 模式入口（缺省 https://api.github.com）
	Timeout  int    `json:"timeout"`  // 秒（缺省 30）
}

// Connector OpsConnector 实现（一个实例=一份通道绑定）。mu 护 cfg/hc（ApplyConfig 与
// Invoke 并发——装配层声明注入与 op 执行同进程共存）。
type Connector struct {
	mu  sync.Mutex
	cfg Config
	hc  *http.Client
}

// init 契约层自注册（codeaudit 同款——缺省实例=cli 模式零配置可用；部署侧声明值经
// ApplyConfig 注入：装配层 ConnectorOps spec.config 现读 → registry 可配置契约）。
func init() { connectors.RegisterOpsConnector(New(Config{})) }

// New 构建（无凭证安全：token 只在 Invoke/Probe 时从 env 解析）。
func New(cfg Config) *Connector {
	if cfg.Mode == "" {
		cfg.Mode = "cli" // core_agent 默认 cli（用户 2026-11-27 裁决）
	}
	if cfg.TokenEnv == "" {
		cfg.TokenEnv = "GH_TOKEN"
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = defaultBaseURL
	}
	normalize(&cfg)
	return &Connector{cfg: cfg, hc: &http.Client{Timeout: time.Duration(cfg.Timeout) * time.Second}}
}

// ApplyConfig registry 可配置契约（ConnectorOps spec.config 声明值注入——mode/owner/tokenEnv/
// baseUrl/timeout；零明文：token 只留 env 键名）。并发安全（mu 护 cfg/hc 原子换装）。
// 缺省填平与 New 同一单点（normalize）——声明缺席不产生零值字段（如 baseUrl 空=请求不可发）。
func (c *Connector) ApplyConfig(raw []byte) error {
	var cfg Config
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return fmt.Errorf("connectops-gh: config 不可解析: %w", err)
		}
	}
	normalize(&cfg)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cfg = cfg
	c.hc = &http.Client{Timeout: time.Duration(cfg.Timeout) * time.Second}
	return nil
}

// normalize Config 缺省填平（New/ApplyConfig 共用单点——零值字段不外泄）。
func normalize(cfg *Config) {
	if cfg.Mode == "" {
		cfg.Mode = "cli" // core_agent 默认 cli（用户 2026-11-27 裁决）
	}
	if cfg.TokenEnv == "" {
		cfg.TokenEnv = "GH_TOKEN"
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = defaultBaseURL
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = defaultTimeout
	}
	if cfg.Timeout < minTimeout {
		cfg.Timeout = minTimeout // 拍间隔与 client 超时失配防线（issue #205）
	}
}

// ConfigSnapshot 声明面只读快照（ghwatch 进程内诊断 #205：cored 进程 env 即连接器 env——
// mode/timeout 词形经注册表直接自证，诊断零跨进程探查；返回副本，调用方改动不回写 cfg）。
func (c *Connector) ConfigSnapshot() map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	return map[string]any{
		"mode":    c.cfg.Mode,
		"timeout": c.cfg.Timeout,
		"owner":   c.cfg.Owner,
		"baseUrl": c.cfg.BaseURL,
	}
}

// Type 契约实现（connectors.OpsConnector）。
func (c *Connector) Type() string { return TypeName }

// Version 契约实现。
func (c *Connector) Version() string { return Version }

// Ops op 集（⊆ WorkService gh.tools 声明——objects/workservice-gh.yaml 同源）。
// repo-push（2026-11-28）：git 域 op——批量修复分支交叉汇总并入基线+push（repopush.go，
// Invoke 前置分派不经 API 双通道）。
// issue-display（issue #213）：gh-issue 接口展示投影 op——Interface gh-issue/v1
// （core_design systems/builtin/connector/interfaces/gh-issue.yaml）四 op 覆盖闭包的最后一块：
// 本 ConnectorOps 经 objects/connectorops-connectops-gh.yaml spec.implements 标注实现该接口，
// ops 面 ⊇ interface.ops（R1 可多不可少）；展示面消费 issue-display 规范化词形，零直连 gh 私有字段。
func (c *Connector) Ops() []string {
	return []string{
		"issue-list", "issue-get", "issue-create", "issue-comment", "issue-label", "issue-close",
		"issue-display",
		"check-runs", "release-create", "release-list", "workflow-dispatch", "repo-push",
	}
}

// ghRequest 一次 GitHub API 调用的通道无关描述（两 transport 共用同一请求语义——双通道零耦合）。
type ghRequest struct {
	method string
	path   string // /repos/{owner}/{repo}/... 形态
	body   any    // nil=无请求体
}

// ghParams op params 声明形态（JSON；owner/repo 必带，其余按 op 可选）。
type ghParams struct {
	Owner    string          `json:"owner"`
	Repo     string          `json:"repo"`
	Number   int             `json:"number"`
	State    string          `json:"state"`
	Title    string          `json:"title"`
	Body     string          `json:"body"`
	Labels   []string        `json:"labels"`
	Tag      string          `json:"tag"`
	Workflow string          `json:"workflow"`
	Ref      string          `json:"ref"`
	Inputs   map[string]any  `json:"inputs"`
	Filter   json.RawMessage `json:"filter"` // issue-list 透传 search qualifier（如 label:needs-triage）
	Limit    int             `json:"limit"`  // issue-display 列表态页长（缺省 20，上限 100——gh-issue 契约词形）
}

// Invoke 执行一次 op（调用即效果）。通道分派：repo-push=git 域（本机检出执行——repopush.go）；
// 其余 cfg.Mode=http 走 REST、缺省走 gh CLI。
func (c *Connector) Invoke(ctx context.Context, op string, params []byte) ([]byte, error) {
	if !hasOp(c.Ops(), op) {
		return nil, fmt.Errorf("op %s 不在 %s 声明集", op, TypeName)
	}
	if op == "repo-push" {
		return repoPush(ctx, params) // git 域前置分派（API 双通道不适用——params.dir 本机检出）
	}
	var p ghParams
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, fmt.Errorf("params 不可解析: %w", err)
		}
	}
	c.mu.Lock()
	mode := c.cfg.Mode
	hc := c.hc
	c.mu.Unlock()
	if p.Owner == "" {
		p.Owner = c.cfgOwnerLocked()
	}
	req, err := c.route(op, p)
	if err != nil {
		return nil, err
	}
	var raw []byte
	if mode == "http" {
		raw, err = c.doHTTP(ctx, req, hc)
	} else {
		raw, err = c.doCLI(ctx, req)
	}
	if err != nil {
		return nil, err
	}
	if op == "issue-display" {
		return issueDisplay(raw) // 展示投影出口单点（双通道同词形——契约回执零漂移）
	}
	return raw, nil
}

// ghDisplay 接口规范化展示词形（concepts/ops-interface.md §4 / gh-issue-protocol.md：
// {number,title,state,body,url,labels[],author,updatedAt}——消费面只认本词形，
// 换仓后端（GitLab 等）实现同接口同词形，展示面零改）。
type ghDisplay struct {
	Number    int      `json:"number"`
	Title     string   `json:"title"`
	State     string   `json:"state"`
	Body      string   `json:"body"`
	URL       string   `json:"url"`
	Labels    []string `json:"labels"`
	Author    string   `json:"author"`
	UpdatedAt string   `json:"updatedAt"`
}

// issueDisplay gh 原始回执 → gh-issue 接口展示投影（单条对象或数组两态；数组按
// updatedAt 降序——协议文档词形；缺字段诚实缺席零值，不编造）。
func issueDisplay(raw []byte) ([]byte, error) {
	trim := bytes.TrimSpace(raw)
	if len(trim) > 0 && trim[0] == '[' {
		var src []struct {
			Number  int    `json:"number"`
			Title   string `json:"title"`
			State   string `json:"state"`
			Body    string `json:"body"`
			HTMLURL string `json:"html_url"`
			Labels  []struct {
				Name string `json:"name"`
			} `json:"labels"`
			User struct {
				Login string `json:"login"`
			} `json:"user"`
			UpdatedAt string `json:"updated_at"`
		}
		if err := json.Unmarshal(trim, &src); err != nil {
			return nil, fmt.Errorf("issue-display 回执不可解析: %w", err)
		}
		out := make([]ghDisplay, 0, len(src))
		for _, it := range src {
			out = append(out, projectDisplay(it.Number, it.Title, it.State, it.Body, it.HTMLURL, it.Labels, it.User.Login, it.UpdatedAt))
		}
		sort.SliceStable(out, func(i, j int) bool { return out[i].UpdatedAt > out[j].UpdatedAt })
		return json.Marshal(out)
	}
	var src struct {
		Number  int    `json:"number"`
		Title   string `json:"title"`
		State   string `json:"state"`
		Body    string `json:"body"`
		HTMLURL string `json:"html_url"`
		Labels  []struct {
			Name string `json:"name"`
		} `json:"labels"`
		User struct {
			Login string `json:"login"`
		} `json:"user"`
		UpdatedAt string `json:"updated_at"`
	}
	if err := json.Unmarshal(trim, &src); err != nil {
		return nil, fmt.Errorf("issue-display 回执不可解析: %w", err)
	}
	return json.Marshal(projectDisplay(src.Number, src.Title, src.State, src.Body, src.HTMLURL, src.Labels, src.User.Login, src.UpdatedAt))
}

// projectDisplay 单条投影（labels→名字数组、author=user.login——规范化词形映射单点）。
func projectDisplay(number int, title, state, body, htmlURL string, labels []struct {
	Name string `json:"name"`
}, author, updatedAt string) ghDisplay {
	d := ghDisplay{Number: number, Title: title, State: state, Body: body, URL: htmlURL, Author: author, UpdatedAt: updatedAt}
	if d.Labels == nil {
		d.Labels = []string{}
	}
	for _, l := range labels {
		d.Labels = append(d.Labels, l.Name)
	}
	return d
}

// cfgOwnerLocked owner 读取（调用方持 mu 或构造期——Invoke 内经 mu 快照面取值）。
func (c *Connector) cfgOwnerLocked() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cfg.Owner
}

// route op → 通道无关 GitHub API 请求（op 语义单点；两通道同源零漂移；owner 缺省已在
// Invoke 内经 cfgOwnerLocked 快照应用——本函数纯 p 派生零 cfg 读）。
func (c *Connector) route(op string, p ghParams) (ghRequest, error) {
	if p.Owner == "" || p.Repo == "" {
		return ghRequest{}, fmt.Errorf("op %s 缺 owner/repo（params 或 config.owner 至少一处声明）", op)
	}
	base := "/repos/" + p.Owner + "/" + p.Repo
	switch op {
	case "issue-list":
		return ghRequest{method: "GET", path: base + "/issues?state=" + queryState(p.State)}, nil
	case "issue-get":
		return ghRequest{method: "GET", path: base + "/issues/" + itoa(p.Number)}, nil
	case "issue-display":
		// 展示投影：number 在场=单条（同 issue-get 取数），缺席=列表（state=all 全态、
		// per_page=limit 缺省 20 上限 100）——投影规范化在 Invoke 出口 issueDisplay 单点。
		if p.Number > 0 {
			return ghRequest{method: "GET", path: base + "/issues/" + itoa(p.Number)}, nil
		}
		limit := p.Limit
		if limit <= 0 {
			limit = 20
		}
		if limit > 100 {
			limit = 100
		}
		return ghRequest{method: "GET", path: base + "/issues?state=all&per_page=" + itoa(limit)}, nil
	case "issue-create":
		return ghRequest{method: "POST", path: base + "/issues",
			body: map[string]any{"title": p.Title, "body": p.Body, "labels": p.Labels}}, nil
	case "issue-comment":
		return ghRequest{method: "POST", path: base + "/issues/" + itoa(p.Number) + "/comments",
			body: map[string]any{"body": p.Body}}, nil
	case "issue-label":
		return ghRequest{method: "POST", path: base + "/issues/" + itoa(p.Number) + "/labels",
			body: map[string]any{"labels": p.Labels}}, nil
	case "issue-close":
		return ghRequest{method: "PATCH", path: base + "/issues/" + itoa(p.Number),
			body: map[string]any{"state": "closed"}}, nil
	case "check-runs":
		sha := p.Ref
		if sha == "" {
			sha = "HEAD"
		}
		return ghRequest{method: "GET", path: base + "/commits/" + sha + "/check-runs"}, nil
	case "release-create":
		return ghRequest{method: "POST", path: base + "/releases",
			body: map[string]any{"tag_name": p.Tag, "name": p.Title, "body": p.Body}}, nil
	case "release-list":
		return ghRequest{method: "GET", path: base + "/releases"}, nil
	case "workflow-dispatch":
		ref := p.Ref
		if ref == "" {
			ref = "main"
		}
		// 2026-12-02 实证：GitHub 对 "inputs": null 直接 422（Invalid request —
		// For 'properties/inputs', nil is not an object）。无 inputs 时**不发该键**。
		body := map[string]any{"ref": ref}
		if p.Inputs != nil {
			body["inputs"] = p.Inputs
		}
		return ghRequest{method: "POST", path: base + "/actions/workflows/" + p.Workflow + "/dispatches",
			body: body}, nil
	}
	return ghRequest{}, fmt.Errorf("op %s 未路由（实现面缺口可见——不即兴）", op)
}

// doCLI cli 通道：本机 `gh api` 子进程（core_agent 默认；token 走 gh 自身登录态）。
// gh CLI 缺席=显式失败（issue #205：131 主机无 gh—— LookPath 失败即刻回通道词错误，
// 不落到 exec 环节再以含混的 exec.ErrNotFound 冒充其它故障；声明面 mode=cli 但二进制缺席
// 属装配缺口，文案指回 mode=http 或安装 gh，不猜不降级）。
func (c *Connector) doCLI(ctx context.Context, r ghRequest) ([]byte, error) {
	if _, err := exec.LookPath("gh"); err != nil {
		return nil, fmt.Errorf("cli 通道 gh CLI 缺席（PATH 内无可执行 gh——mode=cli 声明与主机能力失配；改 ConnectorOps config.mode=http 或安装 gh CLI）: %w", err)
	}
	args := []string{"api", r.method, r.path}
	if r.body != nil {
		args = append(args, "--input", "-")
	}
	cmd := exec.CommandContext(ctx, "gh", args...)
	if r.body != nil {
		b, err := json.Marshal(r.body)
		if err != nil {
			return nil, err
		}
		cmd.Stdin = bytes.NewReader(b)
	}
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("gh api %s %s: %w（%s）", r.method, r.path, err, strings.TrimSpace(errOut.String()))
	}
	return out.Bytes(), nil
}

// doHTTP http 通道：GitHub REST + bearer token（部署侧 k8s 默认；token 引用式取值 env）。
func (c *Connector) doHTTP(ctx context.Context, r ghRequest, hc *http.Client) ([]byte, error) {
	c.mu.Lock()
	tokenEnv := c.cfg.TokenEnv
	baseURL := c.cfg.BaseURL
	c.mu.Unlock()
	token := os.Getenv(tokenEnv)
	if token == "" {
		return nil, fmt.Errorf("http 模式缺 token（env %s 未设——引用式取值，声明面零明文）", tokenEnv)
	}
	url := strings.TrimRight(baseURL, "/") + r.path
	var body io.Reader
	if r.body != nil {
		b, err := json.Marshal(r.body)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, r.method, url, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	if r.body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("github REST %s %s: %w（timeout=%s，超时核对：拍间隔须大于 client 超时——issue #205）", r.method, r.path, err, hc.Timeout)
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		return out, fmt.Errorf("github REST %s %s: HTTP %d（%s）", r.method, r.path, resp.StatusCode, strings.TrimSpace(string(out)))
	}
	return out, nil
}

// Probe 通道可达性探测（不发送任何用户内容）：cli=gh auth status；http=GET /user。
func (c *Connector) Probe(ctx context.Context) error {
	c.mu.Lock()
	mode := c.cfg.Mode
	hc := c.hc
	c.mu.Unlock()
	if mode == "http" {
		out, err := c.doHTTP(ctx, ghRequest{method: "GET", path: "/user"}, hc)
		if err != nil {
			return err
		}
		if len(out) == 0 {
			return fmt.Errorf("github /user 空响应")
		}
		return nil
	}
	if _, err := exec.LookPath("gh"); err != nil {
		return fmt.Errorf("cli 通道 gh CLI 缺席（PATH 内无可执行 gh）: %w", err)
	}
	cmd := exec.CommandContext(ctx, "gh", "auth", "status")
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	return cmd.Run()
}

// hasOp op 集内判定（调用侧防御）。
func hasOp(ops []string, op string) bool {
	for _, o := range ops {
		if o == op {
			return true
		}
	}
	return false
}

// itoa int→string（零 strconv 依赖口味，保持 import 面最小）。
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

// queryState issue-list state 词形归一（缺省 open）。
func queryState(s string) string {
	if s == "" {
		return "open"
	}
	return s
}
