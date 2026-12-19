[English](architecture.md) · **简体中文** · [繁體中文](architecture.zh-TW.md) · [日本語](architecture.ja.md) · [한국어](architecture.ko.md)

# 架构说明

## D40 架构方向（实机基准）

Hermes Kanban 负责任务调度、卡片优先级与控制（运行于 `<hermes-guest>` 上的 `hermes-gateway`）。Controller（`<controller-guest>`）独占执行权，负责启停与取消运行、观测执行进度并回收经校验的 Git bundle 托管结果。Hermes 通过带认证的私有 TLS MCP 网关（`https://<controller-guest>:8090/mcp`，9 工具执行白名单，含只读 `list_tasks`）在任务层面调用 Controller；`homelab-kanban-bridge`（`tools/ops/homelab-kanban-bridge.py`、`deploy/hermes/homelab-kanban-bridge.{service,timer}`，15s 轮询）将终态回写 Hermes Kanban（`SUCCEEDED` -> `review`，`FAILED`/`CANCELLED` -> `blocked` 并经 `tools/ops/hermes-failure-retry-card.py` 创建关联 D40 重试卡，`UNKNOWN` 拒绝自动重试）并发送转义 HTML Telegram 通知。只读任务 UI（`codex-task-ui-bff` + Cloudflare Access 保护的 React SPA）提供状态、单次拉取 diff、已发布 PR 链接、快捷键导航、`RetryHandoffCard`（`UNKNOWN` 隐藏）及加固安全响应头，不开放写入操作（PR #281）。实机工作节点运行在 `CODEX_CAPACITY_MODE=k3s-pod` 模式下，作为专用 KVM K3s 工作 VM 上受 Kueue 准入调度的短期隔离 Kubernetes Pod（附带可选 `gVisor` `RuntimeClass` 清单 `deploy/k3s/runtimeclass-gvisor.yaml`，默认保持 `runc`）；Git 语义验证的确定性失败结案为 `ErrResultInvalid` 并释放托管预留配额（PR #284）。宿主机运维 CLI（`cmd/codex-publish`、`cmd/codex-custody`）与 `tools/ops/sync-homelab-repos.sh` 负责受控分支 / Draft PR 发布、镜像与裸仓同步以及配额/不变量/Prometheus textfile 指标导出，并由 Prometheus + Alertmanager + Grafana（`deploy/monitoring`）采集与告警。参阅 [当前状态](CURRENT_STATE.md)、[D40 决策](design/controller-kanban-boundary-owner-decision-20261110.md) 与 [映射草案](design/hermes-controller-card-task-mapping.md)。

## 已取代的历史文档

下列页面描述更早期的 Controller / Session 部署或其安全态势，仅保留作历史参考；每篇顶部均带有状态横幅，不再作为新部署指南：

- [部署](deployment.md)、[运维](operations.md) 与 [恢复](recovery.md) 指南、[安全快照](security.md) 与 [威胁模型](threat-model.md)；
- [ChatGPT MCP 应用集成](integrations/chatgpt-mcp-app.md)、[Hermes 集成文档的历史节](integrations/hermes.md#superseded-hermes-to-controller-integration-notes) 以及除 [Cloudflare Access 模式](integrations/self-hosted-ui.md#cloudflare-access-mode) 外的 [自托管任务 UI](integrations/self-hosted-ui.md) 内容。

该时期保留下来的材料包括 Session UI（`cmd/codex-session-ui`）、Session 产物安装器（`cmd/codex-artifact-install`）、`deploy/systemd` 中的服务单元以及 `deploy/bootstrap` 中的引导脚本（含 V2 重建与 V3 迁移入口）。

## 已冻结的 D38 工作路径

2026-10-12/13 的 D38 决策曾划分如下职责；随后已被 D40 执行路径取代。D38 工作路径与 W12 现已冻结并归档保留。Ops MCP、原生运行代理和离线评分器均已有源码实现，Hermes 配置仍为模板形态，它们的存在本身并不证明已上线强制执行或完成端到端运行。各组件状态与验收门禁见[简体中文总览](../README.zh-CN.md)与[当前状态](CURRENT_STATE.md)。

| 职责 | 归属 | 边界 |
| --- | --- | --- |
| 调度 | Hermes Kanban（含规划器、调度/运行器与 `vm101-runner` 配置） | 拆解并排序卡片、选择 harness 与 worker 配置档、决定何时创建/复用/释放实例。常规调度用 GLM 5.3 Flash，规划与异常处理用 Claude planner 配置档。 |
| 执行 | `homelab-ops-mcp` 工具与强制命令 `homelab-run-agent` | MCP 工具提供工作节点操作；强制命令运行器负责启动、取消与收集运行结果。工作实例使用 VMID 3000–3899；VM101 保留作特殊运行器。 |
| 边界强制 | 平台约束 | `codex-workers` Proxmox 资源池与受限令牌、标签检查、SSH 强制命令、按次运行隔离及部署配置上限独立于提示词约束行为；Hermes 不直接调用 Proxmox 或 K3s。 |

`<controller-guest>` 及其数据库予以保留。接入完成前，仅由指定的 D39 恢复通道操作 `<controller-guest>` 并提交测试任务。在冻结的 D38 路径中，`UNKNOWN` 状态只能依据原操作的回执与平台权威记录（及所需实例/运行和托管观测）进行结算，匹配标签不足以替代缺失的生命周期回执，不确定性绝不允许重放变更操作。参见[生命周期契约](../cmd/homelab-ops-mcp/README.md#lxc-lifecycle-contract-w4a-source-and-fakes)、[当前状态](CURRENT_STATE.md)与 [Hermes 模板指南](../deploy/hermes/README.md)。

在冻结的 D38 源码中，Ops 服务端通过私有路径启动原生运行：先校验信任固定值、工作节点绑定与创建回执，再记录持久化意图并提交；直接调用导出的 `ForcedSSH` 适配器会在传输前返回 `ErrUnsupportedRunContract`。服务端将观测绑定到完整请求，并通过 `tail_run` 投影带版本的原生事件；仅有原生终态观测还不足以结算日志或清理节点，必须先验证独立托管结果（见 [P3 集成与生产托管契约](../cmd/homelab-ops-mcp/README.md#p3-integration-and-production-custody-x5)）。

[离线预检](provisioning/prerequisites.md) 检查显式产物清单与字节，[离线评分器](evals/noncontroller-scheduler/SCORING.md) 为结构化提交结果打分；两者都不负责实际调度或证明实机动作。[恢复契约](runbooks/noncontroller-recovery.md) 保持激活锁定且 RC-1 至 RC-7 验收单元处于未关闭状态。CI 使用[可信参与者工作门禁](ci-runner-hardening.md)、仅回报状态的自托管汇总与[运行器见证/出站/重置控制](runbooks/runner-reset-egress.md)。

## 历史 V3 架构与代码快照

> **状态：历史 V3 快照。** 实机现状请参阅上方 D40 架构方向。
> Controller 与 agentd 默认拒绝启动；维护者显式破窗开关说明见[冻结审计处置](migration/frozen-audit-disposition-2026-10-14.md#legacy-go-executable-guard-n02)。下方保留正文描述的是旧架构线，而非当前推荐部署方式。

Controller 决定**做什么**逻辑任务，模型路由器决定**由哪个**模型执行某次尝试，执行代理负责决定**哪一执行类别**（当时所有任务均为 `dedicated-lxc`）。Capacity Manager 负责动态 LXC 增删，K3s 负责调度 Pod，Kueue 负责准入与配额。

## 持久角色（V3 历史视图）

| 资源 | 角色 | 普通编程任务 |
| --- | --- | --- |
| `<control-guest>` `codex-control` | Controller API（`cmd/controller`）、SQLite、模型路由、执行代理、容量管理 | 禁止运行 |
| MCP gateway、task UI BFF | 独立进程（`cmd/mcp-gateway`、`cmd/task-ui-bff`）；gateway 直接读写 Controller SQLite（`ReadWritePaths=/var/lib/codex-controller`） | 不适用 |
| `<k3s-control-guest>` `k3s-control` | 特权 K3s 服务端与控制平面服务 | 由污点禁止 |
| `<runner-guest>` `codex-special-runner` | 例外兼容性、恢复与高风险负载 | 仅设计意图 `vm-special` |
| LXC 3000–3899 | 专用或共享 K3s agent 容量 | 旧默认路径 |

上述动态 LXC 角色在实机环境中已被 PR #249（`CODEX_CAPACITY_MODE=k3s-pod`）取代：在 `k3s-pod` 模式下，Controller 直接在专用 KVM K3s 工作 VM 上创建通过 Kueue 配额准入的短期安全加固 Kubernetes Pod，不再按次克隆 Proxmox LXC（3000–3899），也不再要求运行时持有 Proxmox API 令牌；传统动态 LXC 适配器（`capacity_mode=dynamic-lxc`）仍作为显式配置路径保留在代码中。

## 任务流转路径

`REST/MCP 网关/Web UI → Controller（BFF 与网关为独立进程）→ 模型路由 → Execution Broker → Capacity Manager / K3s Pod → task Job → codex-agentd → Codex 或内置工具循环 → 校验 → 本地提交 → 持久化完成记录与容量释放`。

- REST 由 Controller 自身提供（`internal/api/server.go:244-265`），UI BFF 按固定白名单转发（`cmd/task-ui-bff/main.go:134-165`）。
- MCP 网关并非对所有工具都走 HTTP：`submit_task`、`get_task`、`list_tasks`、`send_message`、`cancel_task` 与 `get_task_events` 直接读写 Controller SQLite（`internal/mcp/server.go:213-392`），仅在设置 `MCP_GATEWAY_CONTROLLER_URL` 时通过 Controller HTTP API 执行 `start_attempt`、`retry_task`、`dispatch_task` 与 `continue_task`。
- Controller 后台循环每 5 秒观测已派发尝试并执行结算；`POST /v1/tasks/{id}/attempts/{attemptID}/complete` 可手动触发完成步骤，并在写入托管 ref 后释放容量。
- 受控分支推送与 PR（含 `--draft`）由 `internal/publication` 与宿主机运维二进制 `cmd/codex-publish`（默认 dry-run，需显式 `--confirm`）完成；Controller 守护进程与 worker Pod 自身从不自动推送分支或创建 PR。

每次尝试均使用隔离工作区与独立的 `CODEX_HOME`：`codex-agentd` 在启动时会校验 `CODEX_HOME` 末级目录必须等于 `CODEX_ATTEMPT_ID`。

## 模型路由与认证边界

每个尝试的路由在创建时解析并冻结在尝试记录中；默认 `worker` 档位运行 `glm-5.3-flash`（`muse` 默认多轮上限 `32`），`worker-strong` 可路由至 `muse-ember-1.1`（`fixed_ember`）、`muse-spark-1.3-contributor`（`fixed_spark`）或 `gpt-6.3-astra`（`medium`）。宿主机只读工具链支持离线 `PUB_CACHE` 软链与 `FLUTTER_ROOT` 自动解析。仓库 `WORKFLOW.md` 通过 `ValidateBaseRef` 与 `--end-of-options` 防御 Git 选项注入（PR #283）。在现行 D40 Controller（schema v26+）中，所有 `/v1` 路由均已强制要求 Bearer 主体令牌认证、主体任务归属校验及网关 TLS/速率限制（详见 [当前状态](CURRENT_STATE.md)）。宿主机防火墙与网络隔离仍作为纵深防御保留（见[安全说明](security.md)）。

## 核心不变量

- `UNKNOWN` 只能作为对账结算状态，绝不允许作为重放变更操作的依据。
- 动态/临时 worker 在认领前不包含模型密钥、Proxmox 凭据、GitHub 令牌、私钥或历史任务数据。
- 可观测事件仅记录命令与模型摘要，绝不暴露隐藏思维链。
