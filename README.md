# connectops-gh

GitHub 工具调用域 ConnectorOps（R-ENG-3 小概念仓）——**定义与实现代码同仓**（connector.md 规则 12）。

## 定位

- 服务对象：`gh-issue-trigger`（GitHub Issue 触发 → agent 判断 → 文档更新 → 发版 → issue 回评闭环）与 `agent-release`（代码编译后滚动更新 业务侧 agent）两条 workflow（core_design workflow.md §9c）。
- 业务 agent 运行报错默认走本连接器 `issue-create` 提 github issue，经 `GhIssueEvent` 回流 triage 工作流。

## Ops 双通道（connector.md 规则 11）

同一 op 语义、同一实现，两个传输通道，声明面改 `mode` 一个值即切，零代码耦合：

| mode | 传输 | 默认部署 |
|---|---|---|
| `cli` | 本机 `gh api` 命令行 | core_agent（部署机） |
| `http` | GitHub REST api.github.com + bearer token | 部署侧 k8s |

## watch 桥（GhIssueEvent 自产）

`cmd/gh-watch`（构建产物 `bin/gh-watch`）轮询 org 仓 Issue，经 `issue-list` 读取外部变化，
对新开/重开且带 `needs-triage` 的 Issue 自产 `GhIssueEvent`（dedupKey=`gh-issue:<repo>:<num>`
=scheme 声明形态），经 cored 注入面 `POST /v1/events` 进总线（类型注册闸门/去重/派发/归档零旁路）。
状态文件保证同 Issue 只产一次；`--once` 单拍验收、`--loop` 常驻。引擎零 gh 硬编码——
cored 只按 scheme.dispatch 路由，不认识 gh 语义（解释器原则）。

```
GH_TOKEN=<token> gh-watch --repos core_system_workservice \
  --cored http://127.0.0.1:45671 --state-file ./seen.json --once
```

## 目录

```
gh/            实现（go 包，实现 core_system_workservice/connectors.OpsConnector 五方法契约）
ghcred/        凭据面（secretRef → secrets-db 解析 + OpsWrapper REST 直连/owner 推导——#445 自主仓 internal/ghcred 迁入）
ghwatch/       内置 watch 事件源（EventSink 注入面——总线/注册表闸门由引擎装配层适配，零引擎 import；#445 自主仓 internal/ghwatch 迁入）
cmd/gh-watch/  watch 桥（GhIssueEvent 自产）
objects/       定义（WorkService/ConnectorOps/Provider 声明 YAML——apply 落 docsRoot 生效）
```

## op 集

`issue-list` `issue-get` `issue-create` `issue-comment` `issue-label` `issue-close`
`check-runs` `release-create` `release-list` `workflow-dispatch`

## secret 口径

token 一律引用式取值（`env:GH_TOKEN` / `secret:` 前缀），声明面零明文；构建无凭证安全，真实取值推迟到 Invoke/Probe。

## 生命周期（R-ENG-3）

声明（objects/ YAML）→ 仓库代码（gh/）→ **build 生效** → 运行时；每次变更必提交，未 build 生效=`execution=unbound` 可见。
