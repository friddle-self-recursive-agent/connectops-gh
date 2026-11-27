// Command gh-ops —— connectops-gh op 一键调用（验收/调试面）：同一实现两通道。
//
//	gh-ops --op issue-comment --params '{"repo":"r","number":3,"body":"done"}'
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/friddle-self-recursive-agent/connectops-gh/gh"
)

func main() {
	var (
		owner    = flag.String("owner", "friddle-self-recursive-agent", "GitHub org")
		mode     = flag.String("mode", "http", "cli|http")
		tokenEnv = flag.String("token-env", "GH_TOKEN", "http 通道 token env")
		op       = flag.String("op", "", "op 名（必填）")
		params   = flag.String("params", "{}", "op params JSON")
	)
	flag.Parse()
	if *op == "" {
		fmt.Fprintln(os.Stderr, "gh-ops: --op 必填")
		os.Exit(2)
	}
	c := gh.New(gh.Config{Mode: *mode, Owner: *owner, TokenEnv: *tokenEnv})
	out, err := c.Invoke(context.Background(), *op, []byte(*params))
	if err != nil {
		fmt.Fprintf(os.Stderr, "gh-ops: %s: %v\n", *op, err)
		os.Exit(1)
	}
	var pretty any
	if json.Unmarshal(out, &pretty) == nil {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(pretty)
	} else {
		os.Stdout.Write(out)
	}
}
