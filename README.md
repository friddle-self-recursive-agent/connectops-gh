# connectops-gh

GitHub 工具调用域 ConnectorOps（R-ENG-3 小概念仓）——**定义与实现代码同仓**（connector.md 规则 12）。

## 定位

- 服务对象：`gh-issue-triage`（定时整理 GitHub Issue → agent 判断 → 文档更新 → 发版 → github release）与 `sybran-agent-release`（代码编译后滚动更新 sybran agent）两条 workflow（core_design workflow.md §9c）。
- sybran-agent 运行报错默认走本连接器 `issue-create` 提 github issue，经 `GhIssueEvent` 回流 triage 工作流。

## Ops 双通道（connector.md 规则 11）

同一 op 语义、同一实现，两个传输通道，声明面改 `mode` 一个值即切，零代码耦合：

| mode | 传输 | 默认部署 |
|---|---|---|
| `cli` | 本机 `gh api` 命令行 | core_agent（CT116） |
| `http` | GitHub REST api.github.com + bearer token | sybran / k8s |

## 目录

```
gh/            实现（go 包，实现 core_system_workservice/connectors.OpsConnector 五方法契约）
objects/       定义（WorkService/ConnectorOps/Provider 声明 YAML——apply 落 docsRoot 生效）
```

## op 集

`issue-list` `issue-get` `issue-create` `issue-comment` `issue-label` `issue-close`
`check-runs` `release-create` `release-list` `workflow-dispatch`

## secret 口径

token 一律引用式取值（`env:GH_TOKEN` / `secret:` 前缀），声明面零明文；构建无凭证安全，真实取值推迟到 Invoke/Probe。

## 生命周期（R-ENG-3）

声明（objects/ YAML）→ 仓库代码（gh/）→ **build 生效** → 运行时；每次变更必提交，未 build 生效=`execution=unbound` 可见。
