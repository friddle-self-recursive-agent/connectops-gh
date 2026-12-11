// ops_wrapper.go —— connectops-gh 凭据面+REST 直连+owner/repo 推导适配层（issue #329）。
//
// 职责（不反向耦合 connectops-gh 外仓，装配期同型重注册覆盖）：
//  1. 凭据面去 env 化：scheme/ConnectorOps/Provider 声明的 secretRef → secrets-db 解析
//     → 内存持有 Bearer token（gh 读/评/关全 op 零进程 env GH_TOKEN 依赖）；声明缺席才走
//     env 降级兼容期（显式注记）；secretRef 缺失/解析失败=显式报错（R-ENG-15）。
//  2. REST 直连词形：mode=cli 声明下本机无 gh CLI 时显式走 secret/GH_TOKEN + GitHub REST
//     直连（不再因缺 gh 二进制直接失败）；http 与 cli 双通道保持同一 op 语义。
//  3. issue-list owner/repo 推导：params 与 config.owner 皆未声明时，自动从 ghwatch 的
//     repo 列表推导 owner（owner/repo 词形），不再因缺 owner/repo 空转。
package ghcred

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/friddle-self-recursive-agent/core_system_workservice/connectors"
)

const (
	defaultAPIBase = "https://api.github.com"
	defaultTimeout = 30
	minTimeout     = 5
)

// opsConfig ConnectorOps/global/connectops-gh spec.config 声明投影（零明文）。
type opsConfig struct {
	Mode      string `json:"mode"`      // cli | http（缺省 cli）
	Owner     string `json:"owner"`     // 缺省 org（params 可逐调用覆盖）
	TokenEnv  string `json:"tokenEnv"`  // 兼容期 env 降级键名（缺省 GH_TOKEN）
	SecretRef string `json:"secretRef"` // 引用式凭据（secret:cored-gh-token；优先于 scheme 缺省）
	TokenRef  string `json:"tokenRef"`  // 同义词形（secret:...）
	BaseURL   string `json:"baseUrl"`   // REST 基址（缺省 https://api.github.com）
	Timeout   int    `json:"timeout"`   // 秒（缺省 30，下限 5）
}

// OpsWrapper connectops-gh 注册表包装器（实现 connectors.OpsConnector + ApplyConfig）。
type OpsWrapper struct {
	inner        connectors.OpsConnector
	base         Resolver
	defaultOwner string
	defaultRepo  string

	mu       sync.Mutex
	cfg      opsConfig
	hc       *http.Client
	lookPath func(string) (string, error)
}

// WrapOpsConnector 包装已注册的 connectops-gh 连接器，注入统一凭据解析器与 ghwatch
// 推导出的缺省 owner/repo。
func WrapOpsConnector(inner connectors.OpsConnector, base Resolver, defaultOwner, defaultRepo string) *OpsWrapper {
	cfg := opsConfig{Mode: "cli", TokenEnv: EnvFallbackVar, BaseURL: defaultAPIBase, Timeout: defaultTimeout}
	return &OpsWrapper{
		inner:        inner,
		base:         base,
		defaultOwner: strings.TrimSpace(defaultOwner),
		defaultRepo:  strings.TrimSpace(defaultRepo),
		cfg:          cfg,
		hc:           &http.Client{Timeout: time.Duration(cfg.Timeout) * time.Second},
		lookPath:     exec.LookPath,
	}
}

// SetLookPath 注入可执行探测函数（测试模拟 gh CLI 在场/缺席；nil 恢复 exec.LookPath）。
func (w *OpsWrapper) SetLookPath(fn func(string) (string, error)) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if fn == nil {
		w.lookPath = exec.LookPath
		return
	}
	w.lookPath = fn
}

// Type 契约实现（connectors.OpsConnector）。
func (w *OpsWrapper) Type() string {
	if w.inner != nil {
		return w.inner.Type()
	}
	return "connectops-gh"
}

// Version 契约实现（connectors.OpsConnector）。
func (w *OpsWrapper) Version() string {
	if w.inner != nil {
		return w.inner.Version()
	}
	return "0.1.0"
}

// Ops 契约实现（connectors.OpsConnector）。
func (w *OpsWrapper) Ops() []string {
	if w.inner != nil {
		return w.inner.Ops()
	}
	return []string{
		"issue-list", "issue-get", "issue-create", "issue-comment", "issue-label", "issue-close",
		"issue-display",
		"check-runs", "release-create", "release-list", "workflow-dispatch", "repo-push",
	}
}

// ApplyConfig registry 可配置契约（由 applyConnectorConfigs 注入 ConnectorOps spec.config，
// 同时透传底层 connectops-gh 实例，两层配置同源）。
func (w *OpsWrapper) ApplyConfig(raw []byte) error {
	var cfg opsConfig
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return fmt.Errorf("connectops-gh: config 不可解析: %w", err)
		}
	}
	if cfg.Mode == "" {
		cfg.Mode = "cli"
	}
	if cfg.TokenEnv == "" {
		cfg.TokenEnv = EnvFallbackVar
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = defaultAPIBase
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = defaultTimeout
	} else if cfg.Timeout < minTimeout {
		cfg.Timeout = minTimeout
	}
	w.mu.Lock()
	w.cfg = cfg
	w.hc = &http.Client{Timeout: time.Duration(cfg.Timeout) * time.Second}
	w.mu.Unlock()
	if w.inner != nil {
		if ca, ok := w.inner.(interface{ ApplyConfig([]byte) error }); ok {
			if err := ca.ApplyConfig(raw); err != nil {
				return err
			}
		}
	}
	return nil
}

// flexInt 兼容整型与字符串数字（approvaldiff/ghops.go 传 "number":"329" 词形，REST 与 CLI 同收）。
type flexInt int

func (f *flexInt) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "" || s == "null" {
		*f = 0
		return nil
	}
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		s = strings.TrimSpace(s[1 : len(s)-1])
		if s == "" {
			*f = 0
			return nil
		}
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return err
	}
	*f = flexInt(n)
	return nil
}

type opsParams struct {
	Owner    string          `json:"owner"`
	Repo     string          `json:"repo"`
	Number   flexInt         `json:"number"`
	State    string          `json:"state"`
	Title    string          `json:"title"`
	Body     string          `json:"body"`
	Labels   []string        `json:"labels"`
	Tag      string          `json:"tag"`
	Workflow string          `json:"workflow"`
	Ref      string          `json:"ref"`
	Inputs   map[string]any  `json:"inputs"`
	Filter   json.RawMessage `json:"filter"`
	Limit    int             `json:"limit"`
}

type restRequest struct {
	method string
	path   string
	body   any
}

// effectiveSnapshot 并发安全快照（单次 Invoke/Probe 一致视图）。
func (w *OpsWrapper) effectiveSnapshot() (cfg opsConfig, hc *http.Client, r Resolver, useREST bool) {
	w.mu.Lock()
	cfg = w.cfg
	hc = w.hc
	lp := w.lookPath
	w.mu.Unlock()
	if lp == nil {
		lp = exec.LookPath
	}
	r = w.base
	if ref := firstNonEmpty(cfg.SecretRef, cfg.TokenRef); ref != "" {
		r.SecretRef = ref
	}
	if envVar := firstNonEmpty(cfg.TokenEnv, r.EnvVar); envVar != "" {
		r.EnvVar = envVar
	}
	hasCLI := false
	if _, err := lp("gh"); err == nil {
		hasCLI = true
	}
	// REST 直连条件（#329）：
	//  - mode=http：明确 REST 通道；
	//  - 声明了 secretRef：走 secrets-db 内存持有 token + REST 直连（去 env 化，不依赖进程 env 与 gh auth）；
	//  - mode=cli 且本机无 gh CLI：显式走 secret/GH_TOKEN + api.github.com REST 直连（双通道同 op 语义）。
	useREST = cfg.Mode == "http" || strings.TrimSpace(r.SecretRef) != "" || !hasCLI || w.inner == nil
	return cfg, hc, r, useREST
}

// Invoke 执行一次 op（connectors.OpsConnector）。
func (w *OpsWrapper) Invoke(ctx context.Context, op string, params []byte) ([]byte, error) {
	if !hasOpName(w.Ops(), op) {
		return nil, fmt.Errorf("op %s 不在 %s 声明集", op, w.Type())
	}
	if op == "repo-push" {
		if w.inner == nil {
			return nil, fmt.Errorf("connectops-gh repo-push 底层连接器缺席")
		}
		return w.inner.Invoke(ctx, op, params)
	}
	var p opsParams
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, fmt.Errorf("params 不可解析: %w", err)
		}
	}
	cfg, hc, r, useREST := w.effectiveSnapshot()
	derived := false
	// owner/repo 拆分与推导（#329：repo 词形自带 owner/repo 时自动归一；缺 owner 时按
	// config.owner → ghwatch repos 推导 owner；issue-list 缺 repo 时按 ghwatch 首个 repo 补齐）。
	if strings.Contains(p.Repo, "/") {
		parts := strings.SplitN(strings.TrimSpace(p.Repo), "/", 2)
		if p.Owner == "" && strings.TrimSpace(parts[0]) != "" {
			p.Owner = strings.TrimSpace(parts[0])
			derived = true
		}
		p.Repo = strings.TrimSpace(parts[1])
		derived = true
	}
	if p.Owner == "" {
		p.Owner = firstNonEmpty(cfg.Owner, w.defaultOwner)
		if p.Owner != "" {
			derived = true
		}
	}
	if p.Repo == "" && op == "issue-list" && w.defaultRepo != "" {
		p.Repo = w.defaultRepo
		derived = true
	}
	if !useREST {
		callParams := params
		if derived {
			callParams = patchOwnerRepo(params, p.Owner, p.Repo)
		}
		return w.inner.Invoke(ctx, op, callParams)
	}
	req, err := routeREST(op, p)
	if err != nil {
		return nil, err
	}
	raw, err := doREST(ctx, cfg, hc, r, req)
	if err != nil {
		return nil, err
	}
	if op == "issue-display" {
		return projectIssueDisplay(raw)
	}
	return raw, nil
}

// Probe 通道可达性探测（connectors.OpsConnector）。
func (w *OpsWrapper) Probe(ctx context.Context) error {
	cfg, hc, r, useREST := w.effectiveSnapshot()
	if !useREST {
		return w.inner.Probe(ctx)
	}
	out, err := doREST(ctx, cfg, hc, r, restRequest{method: http.MethodGet, path: "/user"})
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(out)) == 0 {
		return fmt.Errorf("github /user 空响应")
	}
	return nil
}

func routeREST(op string, p opsParams) (restRequest, error) {
	if p.Owner == "" || p.Repo == "" {
		return restRequest{}, fmt.Errorf("op %s 缺 owner/repo（params、config.owner 或 ghwatch repos 至少一处声明）", op)
	}
	base := "/repos/" + p.Owner + "/" + p.Repo
	switch op {
	case "issue-list":
		state := strings.TrimSpace(p.State)
		if state == "" {
			state = "open"
		}
		return restRequest{method: http.MethodGet, path: base + "/issues?state=" + state}, nil
	case "issue-get":
		return restRequest{method: http.MethodGet, path: base + "/issues/" + strconv.Itoa(int(p.Number))}, nil
	case "issue-display":
		if p.Number > 0 {
			return restRequest{method: http.MethodGet, path: base + "/issues/" + strconv.Itoa(int(p.Number))}, nil
		}
		limit := p.Limit
		if limit <= 0 {
			limit = 20
		}
		if limit > 100 {
			limit = 100
		}
		return restRequest{method: http.MethodGet, path: base + "/issues?state=all&per_page=" + strconv.Itoa(limit)}, nil
	case "issue-create":
		return restRequest{method: http.MethodPost, path: base + "/issues",
			body: map[string]any{"title": p.Title, "body": p.Body, "labels": p.Labels}}, nil
	case "issue-comment":
		return restRequest{method: http.MethodPost, path: base + "/issues/" + strconv.Itoa(int(p.Number)) + "/comments",
			body: map[string]any{"body": p.Body}}, nil
	case "issue-label":
		return restRequest{method: http.MethodPost, path: base + "/issues/" + strconv.Itoa(int(p.Number)) + "/labels",
			body: map[string]any{"labels": p.Labels}}, nil
	case "issue-close":
		return restRequest{method: http.MethodPatch, path: base + "/issues/" + strconv.Itoa(int(p.Number)),
			body: map[string]any{"state": "closed"}}, nil
	case "check-runs":
		sha := strings.TrimSpace(p.Ref)
		if sha == "" {
			sha = "HEAD"
		}
		return restRequest{method: http.MethodGet, path: base + "/commits/" + sha + "/check-runs"}, nil
	case "release-create":
		return restRequest{method: http.MethodPost, path: base + "/releases",
			body: map[string]any{"tag_name": p.Tag, "name": p.Title, "body": p.Body}}, nil
	case "release-list":
		return restRequest{method: http.MethodGet, path: base + "/releases"}, nil
	case "workflow-dispatch":
		ref := strings.TrimSpace(p.Ref)
		if ref == "" {
			ref = "main"
		}
		body := map[string]any{"ref": ref}
		if len(p.Inputs) > 0 {
			body["inputs"] = p.Inputs
		}
		return restRequest{method: http.MethodPost, path: base + "/actions/workflows/" + p.Workflow + "/dispatches", body: body}, nil
	}
	return restRequest{}, fmt.Errorf("op %s 未路由（实现面缺口可见——不即兴）", op)
}

func doREST(ctx context.Context, cfg opsConfig, hc *http.Client, r Resolver, reqSpec restRequest) ([]byte, error) {
	tok, credNote, err := r.Token()
	if err != nil {
		return nil, err
	}
	// 写操作或显式 http 模式在无凭据时直接显式报错（不发出注定 401/403 的请求）。
	if tok == "" && (reqSpec.method != http.MethodGet || cfg.Mode == "http") {
		return nil, fmt.Errorf("github REST %s %s 缺凭据（%s）", reqSpec.method, reqSpec.path, credNote)
	}
	baseURL := strings.TrimRight(firstNonEmpty(cfg.BaseURL, defaultAPIBase), "/")
	var body io.Reader
	if reqSpec.body != nil {
		b, err := json.Marshal(reqSpec.body)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, reqSpec.method, baseURL+reqSpec.path, body)
	if err != nil {
		return nil, err
	}
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	if reqSpec.body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("github REST %s %s: %w（%s；timeout=%s）", reqSpec.method, reqSpec.path, err, credNote, hc.Timeout)
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		return out, fmt.Errorf("github REST %s %s: HTTP %d（%s；%s）", reqSpec.method, reqSpec.path, resp.StatusCode, credNote, strings.TrimSpace(string(out)))
	}
	return out, nil
}

type ghDisplayRow struct {
	Number    int      `json:"number"`
	Title     string   `json:"title"`
	State     string   `json:"state"`
	Body      string   `json:"body"`
	URL       string   `json:"url"`
	Labels    []string `json:"labels"`
	Author    string   `json:"author"`
	UpdatedAt string   `json:"updatedAt"`
}

type ghRawIssue struct {
	Number    int    `json:"number"`
	Title     string `json:"title"`
	State     string `json:"state"`
	Body      string `json:"body"`
	HTMLURL   string `json:"html_url"`
	UpdatedAt string `json:"updated_at"`
	Labels    []struct {
		Name string `json:"name"`
	} `json:"labels"`
	User struct {
		Login string `json:"login"`
	} `json:"user"`
}

func projectIssueDisplay(raw []byte) ([]byte, error) {
	trim := bytes.TrimSpace(raw)
	toRow := func(it ghRawIssue) ghDisplayRow {
		labels := make([]string, 0, len(it.Labels))
		for _, l := range it.Labels {
			labels = append(labels, l.Name)
		}
		return ghDisplayRow{
			Number: it.Number, Title: it.Title, State: it.State, Body: it.Body,
			URL: it.HTMLURL, Labels: labels, Author: it.User.Login, UpdatedAt: it.UpdatedAt,
		}
	}
	if len(trim) > 0 && trim[0] == '[' {
		var src []ghRawIssue
		if err := json.Unmarshal(trim, &src); err != nil {
			return nil, fmt.Errorf("issue-display 回执不可解析: %w", err)
		}
		out := make([]ghDisplayRow, 0, len(src))
		for _, it := range src {
			out = append(out, toRow(it))
		}
		sort.SliceStable(out, func(i, j int) bool { return out[i].UpdatedAt > out[j].UpdatedAt })
		return json.Marshal(out)
	}
	var src ghRawIssue
	if err := json.Unmarshal(trim, &src); err != nil {
		return nil, fmt.Errorf("issue-display 回执不可解析: %w", err)
	}
	return json.Marshal(toRow(src))
}

func patchOwnerRepo(raw []byte, owner, repo string) []byte {
	m := map[string]any{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &m); err != nil {
			return raw
		}
	}
	if owner != "" {
		m["owner"] = owner
	}
	if repo != "" {
		m["repo"] = repo
	}
	out, err := json.Marshal(m)
	if err != nil {
		return raw
	}
	return out
}

func hasOpName(ops []string, op string) bool {
	for _, o := range ops {
		if o == op {
			return true
		}
	}
	return false
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
