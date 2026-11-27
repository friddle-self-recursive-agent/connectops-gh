// Command gh-watch —— connectops-gh watch 桥：轮询 GitHub Issue 自产 GhIssueEvent。
//
// 用法（一次性验收）：
//
//	GH_TOKEN=<token> gh-watch --repos core_system_workservice \
//	  --cored http://127.0.0.1:45671 --state-file ./seen.json --once
//
// 常驻（--loop）：每 --interval 一轮，同 issue 只产一次（状态文件幂等）。
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/friddle-self-recursive-agent/connectops-gh/gh"
)

func main() {
	var (
		owner     = flag.String("owner", "friddle-self-recursive-agent", "GitHub org（ConnectorOps config.owner）")
		repos     = flag.String("repos", "", "逗号分隔仓名（必填，如 core_system_workservice）")
		label     = flag.String("label", "needs-triage", "只产带此 label 的 Issue（空=不过滤）")
		state     = flag.String("issue-state", "open", "Issue 状态过滤")
		cored     = flag.String("cored", defaultEnv("CORED_ADDR", "http://127.0.0.1:45671"), "cored 地址")
		stateFile = flag.String("state-file", "./gh-watch-seen.json", "幂等状态文件")
		mode      = flag.String("mode", "http", "连接器通道 cli|http（http 须 GH_TOKEN）")
		tokenEnv  = flag.String("token-env", "GH_TOKEN", "http 通道 token 环境变量名")
		once      = flag.Bool("once", false, "只跑一轮后退出")
		interval  = flag.Duration("interval", time.Minute, "--loop 轮间隔")
	)
	flag.Parse()
	if *repos == "" {
		fmt.Fprintln(os.Stderr, "gh-watch: --repos 必填")
		os.Exit(2)
	}

	connector := gh.New(gh.Config{
		Mode: *mode, Owner: *owner, TokenEnv: *tokenEnv,
	})
	bridge := &gh.Bridge{
		Lister:    gh.NewConnectorLister(connector),
		Publisher: gh.NewCoredPublisher(*cored, nil),
		StateFile: *stateFile,
		Repos:     splitRepos(*repos),
		Label:     *label,
		State:     *state,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if *once {
		out, err := bridge.PollOnce(ctx)
		if err != nil {
			fmt.Fprintf(os.Stderr, "gh-watch: %v\n", err)
			os.Exit(1)
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(map[string]any{"published": out, "count": len(out)}); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if err := bridge.Run(ctx, *interval); err != nil && err != context.Canceled {
		fmt.Fprintf(os.Stderr, "gh-watch: %v\n", err)
		os.Exit(1)
	}
}

func splitRepos(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func defaultEnv(k, fallback string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return fallback
}
