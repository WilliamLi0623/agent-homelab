[English](README.md) · **简体中文** · [繁體中文](README.zh-TW.md) · [日本語](README.ja.md) · [한국어](README.ko.md)

# Agent Homelab

Agent Homelab 是一个实验性的自托管控制平面，用于在单台 Proxmox VE 主机上运行无界面（headless）的编程智能体。每个编程任务都在各自的短期容器中运行：Controller（控制器）从模板克隆出一个工作节点，按照范围严格限定、每次尝试独立的协议在其中运行智能体，以 Git bundle 的形式收回结果，然后释放该工作节点。调度和优先级由 Hermes Kanban 负责；执行则只由 Controller 负责。

> **状态：仍在开发中。** 本项目还不是开箱即用的安装方案，也没有受支持的发布版本。目前哪些部分已经可用，请参阅[项目状态](#项目状态)。

本页面翻译自英文版 README。`cmd/`、`deploy/`、`tools/`、`tests/` 和 `docs/` 下的组件文档目前只提供[英文版](README.md#repository-layout)。

## 架构

```mermaid
flowchart LR
    kanban["Hermes Kanban<br/>（调度）"] -->|"任务"| gateway["MCP 网关"]
    gateway --> controller["Controller<br/>（执行）"]
    console["任务控制台<br/>（位于 Cloudflare Access 之后）"] --> bff["任务 UI 后端"]
    bff --> controller
    controller -->|"克隆 / 释放"| proxmox["Proxmox VE"]
    controller -->|"Kubernetes Job"| k3s["K3s 服务端"]
    proxmox --> worker["工作节点容器<br/>（K3s agent）"]
    k3s --> worker
    controller <-->|"工作节点协议"| worker
```

目标设计：与 Hermes 的连接尚未建立（参见[项目状态](#项目状态)）。

- **Hermes Kanban** 记录要做什么、优先级如何以及任务的历史记录。它通过 MCP 网关在任务层面与 Controller 交互：看板卡片的每次尝试对应一个 Controller 任务，卡片同步显示 Controller 中的执行状态。
- **Controller**（[`cmd/controller`](cmd/controller/)）掌握执行状态。只有它可以创建和释放工作节点、启动和取消运行以及收集结果。它不会推送分支，也不会创建拉取请求（pull request）。
- **工作节点**是从模板克隆而来的短期 Proxmox LXC 容器。每个工作节点内部运行一个嵌套的 K3s agent 并加入集群；随后 Controller 在该节点上为本次尝试启动一个 Kubernetes Job。工作节点使用 3000–3899 范围内的 VMID，模板使用 3900–3902。
- **工作节点协议**（[`internal/workerprotocol`](internal/workerprotocol/)）将每次尝试绑定到一份带版本号的执行规范（仓库、基准提交、分支、验证命令）。控制请求按每次尝试单独认证，结果以有大小上限的 Git bundle 形式返回，由 Controller 校验并保存。
- **任务控制台**（[`ui/`](ui/)）是一个用于运维和诊断的界面，通过任务 UI 后端（[`cmd/task-ui-bff`](cmd/task-ui-bff/)）提供。按照受支持的设计，控制台位于身份感知代理（Cloudflare Access）之后：后端默认只监听回环地址，并在 Access 模式下自行验证 Access 令牌。

调度与执行之间的边界记录在[所有者决定](docs/design/controller-kanban-boundary-owner-decision-20261110.md)和[卡片与任务的映射设计](docs/design/hermes-controller-card-task-mapping.md)中。更多细节以及早期设计中已被取代的文档列表，请参阅 [docs/architecture.md](docs/architecture.md)。

## 项目状态

目前已有的部分：

- Controller、MCP 网关、任务 UI 后端、工作节点智能体和任务控制台均已在本仓库中实现，并附有源码测试。
- 基于 `main` 构建的版本正在维护者的家庭实验室中运行，并正逐步投入使用。

尚未接通或尚未验证的部分：

- 在当前构建上，Controller 尚未端到端地完成过任何任务。
- Hermes Kanban 尚未接入 Controller。

早期设计已冻结并保留供参考：不经过 Controller 的工作节点路径（`homelab-ops-mcp`、`homelab-run-agent`）以及旧版 Session 工具。项目的权威状态、决定和未关闭的关卡记录在 [docs/CURRENT_STATE.md](docs/CURRENT_STATE.md) 中。

## 环境要求

构建和测试源码不需要家庭实验室、模型提供方登录或任何凭据：

- Go（`go.mod` 声明 1.25.0；CI 使用 1.27.5）
- Git、Bash 和标准 Unix 工具
- Python 3；部分契约测试还需要 [`tests/requirements.txt`](tests/requirements.txt) 中的 `PyYAML`
- OpenSSH `ssh-keygen`（供本地测试夹具使用）
- Node.js 22 和 npm，用于任务控制台

仅在 Linux 上才有的行为需要在 Linux 上运行验证。若要真正运行整个系统，还需要一台 Proxmox VE 主机、一个 K3s 集群、一个工作节点模板以及私有的部署配置；本仓库目前还没有为这些提供可复现的安装方式。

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

运行 Python 契约测试（需先安装 [`tests/requirements.txt`](tests/requirements.txt) 中的依赖；完整运行需要几分钟）：

```sh
python3 -B scripts/run-python-contracts.py
```

修改 `scripts/` 下的文件时，还需运行 `bash scripts/test-check-scripts.sh`。[源码引导指南](docs/development/bootstrap.md)介绍了前置条件、离线模块缓存和临时目录的设置。

### 任务控制台

```sh
npm --prefix ui ci --no-audit --no-fund
npm --prefix ui test -- --run
npm --prefix ui run build
npm --prefix ui run dev
```

开发服务器监听 4173 端口，并把 `/ui/api` 代理到 `127.0.0.1:8081` 上的任务 UI 后端。后端的 Cloudflare Access 设置请参阅自托管 UI 指南中的 [Cloudflare Access 模式](docs/integrations/self-hosted-ui.md#cloudflare-access-mode)一节。

## 仓库结构

| 路径 | 内容 |
| --- | --- |
| `cmd/controller`、`internal/api`、`internal/orchestrator` | Controller：任务 API、执行状态、观察循环 |
| `internal/capacity`、`internal/executor` | 在 Proxmox 上创建工作节点，在 K3s 上运行 Kubernetes Job |
| `cmd/agentd`、`internal/workerprotocol`、`internal/workercontrol` | 工作节点智能体以及 Controller 与工作节点之间的协议 |
| `cmd/mcp-gateway`、`internal/mcp` | MCP 网关（任务层面的工具） |
| `cmd/task-ui-bff`、`ui/` | 任务 UI 后端和基于 React 的任务控制台 |
| `cmd/responses-bridge` | 带认证的独立 Responses API 桥接服务 |
| `cmd/homelab-ops-mcp`、`cmd/homelab-run-agent` | 已冻结的、不经过 Controller 的工作节点路径（保留） |
| `deploy/` | 服务单元、K3s、Hermes 和 CI 运行器相关材料 |
| `tools/`、`tests/` | 离线置备工具和 Python 契约测试 |
| `docs/` | 架构、设计记录、运维手册和[项目看板](docs/CURRENT_STATE.md) |

`cmd/`、`deploy/`、`tools/`、`tests/` 和 `docs/` 下各组件的 README 提供面向操作员的参考资料（英文）。

## 安全模型

以下是设计规则；它们在实际运行的部署中是否得到落实，尚未经过验证。

- 智能体能触及什么，由平台而非智能体提示词来限制：受限的 Proxmox 令牌和资源池、固定的工作节点 VMID 范围、每次尝试独立的凭据与隔离，以及由部署配置的限额。
- 工作节点不得获得 Proxmox 凭据、虚拟化主机的 SSH 密钥、主机挂载或 Docker 套接字。在执行方面，Hermes 只持有网关凭据，不持有 Proxmox 令牌、Kubernetes 凭据或工作节点的 SSH 密钥。
- 结果未知（`UNKNOWN`）的操作，只能通过回读权威记录来确认，绝不能通过重复执行来解决。
- 凭据以及真实的主机名或地址绝不会进入仓库。示例使用 `192.0.2.0/24`、`example.invalid` 等文档专用值。

如发现安全漏洞，请按照 [SECURITY.md](SECURITY.md) 中的说明私下报告；该文件还列出了绝不能提交到仓库的内容。

## 参与贡献

开始之前，请阅读 [CONTRIBUTING.md](CONTRIBUTING.md)。每项更改都须通过上面的合并门禁，并且每个提交都须使用 GitHub 的 noreply 邮箱地址。[AGENTS.md](AGENTS.md) 是维护者的编程智能体所使用的指令文件。

## 许可证

采用 [Apache-2.0](LICENSE) 或 [MIT](LICENSE-MIT) 双许可证授权，可任选其一。
