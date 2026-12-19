[English](README.md) · **简体中文** · [繁體中文](README.zh-TW.md) · [日本語](README.ja.md) · [한국어](README.ko.md)

# Agent Homelab

Agent Homelab 是一个实验性的自托管控制平面，用于运行无界面（headless）的编程智能体。每个编程任务都在专用 KVM K3s 虚拟机上的短期 Kubernetes Pod 中运行（基于 `CODEX_CAPACITY_MODE=k3s-pod` 与 Kueue 准入调度，取代了早期的动态 Proxmox LXC 工作节点），按照范围严格限定、每次尝试独立的协议执行智能体，以受管 Git bundle 的形式收回结果，并销毁工作 Pod。调度和优先级由 Hermes Kanban 负责；执行则只由 Controller 负责。

> **状态：** 已在维护者家庭实验室投入运行（基于专用 KVM K3s 工作 VM 上的 `k3s-pod` + Kueue、来自 Hermes 的双向/令牌认证 TLS MCP 桥接、只读任务控制台，以及 Prometheus/Grafana 托管监控）。验证详情与部署边界请参阅[项目状态](#项目状态)与 [docs/CURRENT_STATE.md](docs/CURRENT_STATE.md)。

## 架构

```mermaid
flowchart LR
    kanban["Hermes Kanban<br/>（调度）"] -->|"TLS MCP"| gateway["MCP gateway"]
    gateway --> controller["Controller<br/>（执行）"]
    console["任务控制台<br/>（位于 Cloudflare Access 之后）"] --> bff["任务 UI 后端<br/>（只读）"]
    bff --> controller
    controller -->|"Job + Kueue"| k3s["K3s server<br/>（KVM 工作 VM）"]
    k3s --> pod["短期 Worker Pod"]
    controller <-->|"worker 协议"| pod
    gateway -->|"list_tasks (15s)"| bridge["homelab-kanban-bridge"]
    bridge -->|"回写与 D40 重试"| kanban
    bridge -->|"HTML 推送"| telegram["Telegram"]
    custody["codex-custody + node_exporter"] -->|"抓取（防火墙限制）"| monitor["Prometheus + Grafana"]
```

在线任务在专用 KVM K3s 工作 VM（`CODEX_CAPACITY_MODE=k3s-pod`）通过 Kueue 调度执行；Proxmox 宿主机则承担镜像构建与运维巡检脚本（`tools/ops/refresh-worker-image.sh`、`tools/ops/homelab-healthcheck.sh`）。请参阅[项目状态](#项目状态)。

## 项目状态

当前已实现并在维护者环境实际验证可用的部分：

- **Controller 与 K3s Pod 执行（`k3s-pod` + Kueue）**：在专用 KVM K3s 工作 VM 上的短期 Kubernetes Pod 中执行编程任务（提供可选 `gVisor` `RuntimeClass` 清单 `deploy/k3s/runtimeclass-gvisor.yaml`，默认保持 `runc`）；默认 `muse` 多轮上限提升至 `32`；支持 Controller 运行中重启恢复、进程组取消（`cancel_task` -> `CANCELLED`）、`base_ref` 防 Git 选项注入校验（`workflowcontract.ValidateBaseRef` + `--end-of-options`，PR #283）、Git 语义失败确定性结案为 `ErrResultInvalid` 并释放预留配额（PR #284）、完成后自动清理 Pod/Job，并支持双档位模型路由（`worker` -> `glm-5.3-flash`，`worker-strong` -> `muse-ember-1.1` / `muse-spark-1.3-contributor` / `gpt-6.3-astra`）。
- **仓库 `WORKFLOW.md` 契约与只读宿主机工具链**：依据 `CODEX_WORKFLOW_ALLOWLIST_FILE` 校验仓库内置 `WORKFLOW.md`（MCP `dispatch_task` 可省略 `validation_command`），以只读方式挂载宿主机工具链（`/opt/codex-toolchains`，经 `/v1/status` `toolchains` 暴露）并自动配置离线 `PUB_CACHE`/`FLUTTER_ROOT`，无需把 SDK 打入 Worker 镜像。
- **Hermes TLS MCP、Kanban 闭环与 Telegram 推送**：`hermes-gateway` 通过私有认证 TLS（`https://<controller-guest>:8090/mcp`）接入 9 个执行工具白名单（新增只读 `list_tasks`）。`tools/ops/homelab-kanban-bridge.py`（`deploy/hermes/homelab-kanban-bridge.{service,timer}`，15s 轮询）将终态自动回写 Hermes Kanban（`SUCCEEDED` -> `review`，`FAILED`/`CANCELLED` -> `blocked` 并经 `tools/ops/hermes-failure-retry-card.py` 创建关联 D40 重试卡，`UNKNOWN` 仅阻塞不重放），并推送转义后的 HTML Telegram 通知。
- **只读任务控制台（`codex-task-ui-bff` + `ui/dist`）**：提供 React 任务控制台、`/ui/api/status`、尝试 diff、已发布 PR 回执浏览及只读 `RetryHandoffCard`（`UNKNOWN` 态隐藏），并拦截所有写入请求（`403 read_only_mode`）。已完成 PR #281 加固：终态不开 SSE、`/diff` 去重单次拉取、快捷键导航（`/`、`j`、`k`、`Esc`）、桌面 Sticky 双栏、文件跳转 Chip 与全部展开/折叠，以及 `Permissions-Policy`/`COOP`/`Cache-Control` 响应头。
- **运维托管、发布与监控**：`cmd/codex-publish`（`--confirm --draft` PR 流程及 SQLite `git_publications` 持久化写回）、`cmd/codex-custody`（JSON 配额统计、`flock` 清理与 `--prom-out` Prometheus 指标输出）、`tools/ops/`（`homelab-healthcheck.sh`、`refresh-worker-image.sh`、`sync-homelab-repos.sh`），以及 `deploy/monitoring/`（5 条告警规则与 Grafana 总览看板，TCP `9100` 防火墙仅向监控节点开放）。

更早期的设计已冻结并保留作参考：无 Controller 的工作节点路径（`homelab-ops-mcp`、`homelab-run-agent`）、动态 Proxmox LXC 工作节点及旧的 Session 工具。项目的规范状态、设计决策与未决门禁请参阅 [docs/CURRENT_STATE.md](docs/CURRENT_STATE.md)。

## 运行要求

构建和测试源码无需 homelab 环境、外部模型服务商登录或凭据：

- Go（`go.mod` 声明为 1.25.0；CI 使用 1.27.5）
- Git、Bash 和常见 Unix 工具
- Python 3；部分契约测试需要 [`tests/requirements.txt`](tests/requirements.txt) 中的 `PyYAML`
- OpenSSH `ssh-keygen`（本地测试固件使用）
- Node.js 22 与 npm（用于构建与测试任务控制台）

仅限 Linux 的行为需要在 Linux 环境下运行。实际部署完整系统还需要一台 Proxmox VE 主机、一台 K3s 工作 VM、构建好的 worker 镜像以及私有部署配置（Ansible 角色与手动前置步骤请参阅 [docs/deploy/README.zh-CN.md](docs/deploy/README.zh-CN.md) 与 [`deploy/ansible`](deploy/ansible)）。

## 快速开始

### 构建与测试

在仓库根目录运行合并门禁检查：

```sh
go build ./...
go vet ./...
go test ./... -count=1
git diff --check
bash scripts/check-public-hygiene.sh
```

运行 Python 契约测试（先安装 [`tests/requirements.txt`](tests/requirements.txt)；完整运行需数分钟）：

```sh
go run ./cmd/contract-runner
```

若修改了 `scripts/`，还需运行 `bash scripts/test-check-scripts.sh`。前置条件、离线模块缓存与临时目录设置详见[源码引导指南](docs/development/bootstrap.md)。

### 任务控制台

```sh
npm --prefix ui ci --no-audit --no-fund
npm --prefix ui test -- --run
npm --prefix ui run build
npm --prefix ui run dev
```

开发服务器默认监听端口 4173，并将 `/ui/api` 代理至 `127.0.0.1:8081` 的任务 UI 后端。后端的 Cloudflare Access 配置请参阅自托管 UI 指南中的 [Cloudflare Access 模式](docs/integrations/self-hosted-ui.md#cloudflare-access-mode)。

## 仓库结构

| 路径 | 内容 |
| --- | --- |
| `cmd/controller`、`internal/api`、`internal/orchestrator` | Controller：任务 API、执行状态机与观测循环 |
| `internal/capacity`、`internal/executor` | Worker 容量生命周期与 K3s + Kueue 上的 Kubernetes Job/Pod 执行 |
| `cmd/agentd`、`internal/workerprotocol`、`internal/workercontrol` | Worker 代理与 Controller-worker 协议 |
| `cmd/mcp-gateway`、`internal/mcp` | 认证 TLS MCP 网关（9 个任务级工具，含只读 `list_tasks`） |
| `cmd/task-ui-bff`、`ui/` | 只读任务 UI 后端与 React 任务控制台 |
| `cmd/codex-publish`、`cmd/codex-custody` | 受托管校验的 Git/Draft PR 发布与配额/指标/清理运维 CLI |
| `cmd/responses-bridge` | 带认证的独立 Responses API 桥接器 |
| `cmd/homelab-ops-mcp`、`cmd/homelab-run-agent` | 无 Controller 的早期路径（已冻结保留） |
| `deploy/`、`deploy/k3s/`、`deploy/hermes/`、`deploy/monitoring/` | Ansible 角色、systemd 单元、K3s/Kueue 与可选 `gVisor` `RuntimeClass` 清单、Hermes 桥接定时单元、Prometheus 告警与 Grafana 看板 |
| `tools/`、`tools/ops/`、`tests/` | 镜像刷新、镜像同步、健康检查、`hermes-failure-retry-card.py`、`homelab-kanban-bridge.py`、离线置备工具与 Python 契约测试 |
| `docs/` | 架构说明、设计决策、运维手册与[项目状态板](docs/CURRENT_STATE.md) |

各组件目录（`cmd/`、`deploy/`、`tools/`、`tests/` 与 `docs/`）下的 README 包含更详细的运维参考。

## 安全模型

以下安全规则已在实机部署中验证并由自动化保障：

- 由平台而非智能体提示词限制访问边界：基于专用 KVM K3s 工作 VM 的短期临时 Pod、按次尝试隔离的凭据、与仓库目录隔离的 Go/临时缓存，以及部署级资源限制。
- Worker 不得接收 Proxmox 凭据、宿主机 SSH 密钥、宿主机挂载或 Docker socket。在执行路径上，Hermes 仅持有 TLS MCP 网关凭据，不持有 Proxmox 令牌、Kubernetes 凭据或 worker SSH 密钥。
- 状态未知（`UNKNOWN`）的操作通过回读权威状态结算，而非盲目重试（通过 `--check-invariants` 核验）。
- `node_exporter` 暴露于 TCP `9100` 的指标端口通过 `iptables` 限制仅允许监控节点与本机回环访问。
- 凭据与真实主机名或 IP 地址不得进入仓库；文档示例统一使用 `192.0.2.0/24` 与 `example.invalid`。

请按 [SECURITY.md](SECURITY.md) 中的说明私下报告安全漏洞，该文件也列出了严禁提交的内容清单。

## 参与贡献

动手前请先阅读 [CONTRIBUTING.zh-CN.md](CONTRIBUTING.zh-CN.md)。所有变更须通过上方合并门禁检查，且每次提交须使用 GitHub noreply 邮箱。[AGENTS.md](AGENTS.md) 包含维护者对编程智能体的协作规范。

## 许可证

按您选择的条款，在 [Apache-2.0](LICENSE) 或 [MIT](LICENSE-MIT) 协议下双重许可。
