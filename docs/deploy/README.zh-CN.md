[English](README.md) · **简体中文** · [繁體中文](README.zh-TW.md) · [日本語](README.ja.md) · [한국어](README.ko.md)

# 使用 Ansible 部署 agent-homelab

本文档面向希望在自己的 Proxmox VE 主机上运行 agent-homelab 的部署者。Playbook 位于 [`deploy/ansible`](../../deploy/ansible)。

> **实机基准更新（2026-12-19）：** 维护者 homelab 当前在专用 KVM K3s 工作 VM 上运行 `k3s-pod` + Kueue（提供可选 `gVisor` `RuntimeClass` 清单 `deploy/k3s/runtimeclass-gvisor.yaml`，默认保持 `runc`）、来自 Hermes 的认证 TLS MCP 桥接（9 工具白名单，含只读 `list_tasks`）、托管 `ui/dist` 的只读 `codex-task-ui-bff` 控制台（PR #281 体验与响应头加固）、已对齐的 `deploy/ansible/roles/controller` 变量（`CODEX_CONTROLLER_STRONG_WORKER_MODEL`、`KUBERNETES_TOOLCHAIN_HOST_PATH`/`PATHS`、`KUBERNETES_RUNTIME_CLASS_NAME`、`CODEX_WORKFLOW_ALLOWLIST_FILE`）、统一部署的 `cmd/codex-publish` / `cmd/codex-custody` 运维 CLI（通过 `homelab_install_ops_clis` 与 `homelab_custody_check_enabled` / `homelab_custody_prom_out` 启用）、`tools/ops/sync-homelab-repos.sh`（支持 `--mirrors-only` 与全量 Worker 镜像刷新）、Hermes Kanban ↔ Controller + Telegram 闭环（`tools/ops/hermes-failure-retry-card.py`、`tools/ops/homelab-kanban-bridge.py`、`deploy/hermes/homelab-kanban-bridge.{service,timer}`），以及 `node_exporter` + Alertmanager + Grafana 监控（[`deploy/monitoring`](../../deploy/monitoring/README.zh-CN.md)、[`tools/ops`](../../tools/ops/homelab-healthcheck.sh)）。实机上线记录见 [`docs/CURRENT_STATE.md`](../CURRENT_STATE.md)；下方 2026-12-13 Ansible 角色审计说明仍适用于从零全自动拉起的边界提示。

> **状态（2026-12-13）：动手前请先阅读此说明框。**
>
> **已在全新嵌套环境中完整走通一次并修复问题；修复后的树尚待二次复跑。**
> 2026-12-13 的一次实测严格按本指南从零部署（Proxmox VE 9.3.1，提交 `3e163c53`），暴露并修复了 13 处缺陷、完善了 `verify.yml` 校验门禁以及 7 个前置手工步骤；所有安全不变量（拒绝未打标或伪造标签的容器、`--skip-tags always` / `--start-at-task` 不触碰任何节点、最小权限 Proxmox 令牌仅能操作专属资源池并对其余请求返回 403）均经实机验证。当前版本已包含全部修复及契约测试（123 项注入缺陷测试）。
>
> Session 运行时与 Hermes 调度器不在这些基础 Playbook 范围内。执行前请审阅变更并按实际环境调整变量。

## 核心保障：不收编、不删除

这些 Playbook 在 Proxmox 宿主机以 `root` 身份执行，因此设计上确保不会误伤现有容器/虚拟机：

- **所有权标记（Ownership marker）**：Playbook 创建的每个节点都会写入 Proxmox 标签（`homelab-managed` 与 `homelab-<component>`）、描述标记，并在节点内部写入 `/etc/homelab-managed`；后续变更必须同时匹配标签与内部标记。运行中的节点通过 `pct exec` 读取，已停止的节点或模板则用只读 `debugfs -c` 检查原始磁盘镜像。
- **每次变更前先校验身份**：Playbook 不将 guest 静态写入 inventory。每个 Playbook 先运行带 `always` 标签的身份校验 Play，按随机 nonce 临时注册 `verified_<component>_<nonce>`；未通过身份校验时目标组为 `all:!all`（不匹配任何主机），且写入任务的 `homelab_guest_proof` 与 VMID 均绑定当次 nonce，禁止使用 `--skip-tags always` 或通过 `-e` 伪造连接变量。
- **不隐式收编、不删除数据**：仅当显式列出于 `homelab_adopt_vmids` 时才允许操作外部节点；任何角色都不删除容器、磁盘、卷、数据库、备份、Proxmox 用户、令牌、角色或 ACL（仅在制作 worker 模板时清除其自身 SSH 主机密钥以便克隆后重建）。静态安全策略 `tests/provisioning/ansible_policy.py` 会扫描所有任务、条件、模板和 shell 命令，阻止破坏性命令、未校验证书的 HTTP/TLS 请求、禁用 SSH 主机密钥检查以及裸凭据输出。
- **不覆盖已有 Proxmox 访问控制，不可逆步骤需精确确认**：池、角色、用户与令牌仅在缺失时创建，绝不在重跑时轮换现有令牌；创建/转换模板等不可逆动作需在确认变量中传入精确的 VMID（及镜像摘要）。

## 部署拓扑与组件构成

- **Controller 节点（非特权 LXC）**：运行 `codex-controller-v3`（`:18080`）、`codex-mcp-gateway`（`:8090`）、`codex-task-ui-bff`（`:8081` / `:8080`）及受管 SQLite / Git custody。构建树安装于 `/usr/local/libexec/codex-homelab/<tree>/`，通过变量切换完成升级或回滚；可选安装 `cloudflared` 对接 Cloudflare Access。
- **K3s 服务端 / 工作节点与 Kueue**：运行固定校验版本的 K3s 与 Kueue。在 `k3s-pod` 模式下，Worker Job 直接在专用 KVM K3s 工作 VM 上作为短期隔离 Pod 调度，无需在运行期克隆动态 LXC；传统动态 LXC 模板路径保留了 VMID `3900–3902` 与克隆范围 `3000–3899`。
- **调度器（可选独立组件）**：Hermes Kanban 通过私有认证 TLS MCP 网关驱动 Controller（见[简体中文 Hermes 集成说明](../integrations/hermes.md)）。

## 前置条件与宿主机手工准备

| 项目 | 要求 |
| --- | --- |
| Proxmox VE | 9.x 单节点（验证版本 9.3.1） |
| 存储 | 需支持 `rootdir` 与 `images` 的**目录型**存储（传统模板克隆链路通过 `debugfs` 读取原始磁盘；建议至少 100 GB 可用空间）与宿主机只读归档目录 `homelab_pve_record_dir` |
| 网络 | 单网桥（`vmbr0`），持久化节点使用固定 IP，Worker/Controller 需可访问 K3s API（`6443`）与 Proxmox API（`8006`，如启用动态 LXC） |
| 控制节点（Control node） | Linux，Python >= 3.12（Pinned `ansible-core 2.21.7`）、`git`、固定了主机指纹的 root SSH 密钥；构建还需 Go 1.27.5、Node.js 22 / npm，制作镜像需 `bwrap`、`gpg`/`gpgv`、`xz`、`taskset` |
| 镜像 Template 与模型路由 | `vztmpl` 中的 Ubuntu 标准容器模板（如 24.04），以及兼容 Chat Completions 的模型网关与密钥 |

### Proxmox VE 宿主机一次性准备步骤

1. 切换无订阅软件源（如宿主机无订阅且需要 apt 安装）。
2. 配置支持 `rootdir,images` 的目录存储（`pvesm set local ...` 或 `pvesm add dir homelab-disks ...`）。
3. 准备带 DHCP/NAT 的私有网桥或局域网桥。
4. 通过 `pveam update && pveam download local ubuntu-24.04-standard_24.04-2_amd64.tar.zst` 下载容器模板。
5. 创建供 Ansible 使用的运维 API 令牌：`pveum user add ansible@pve`、`pveum acl modify / --users ansible@pve --roles Administrator`、`pveum user token add ansible@pve deploy --privsep 0`，将密钥写入 `vault_homelab_pve_operator_token_secret`。
6. 配置控制节点到 Proxmox `root` 的 SSH，并提前核对主机密钥指纹写入 `known_hosts`（Playbook 严格禁止关闭主机密钥校验）。
7. **Proxmox VE API 证书固定**：将 `homelab_pve_ca_file` 与 `homelab_pve_ca_fetch: true` 配置好后通过已校验 SSH 获取 `/etc/pve/pve-root-ca.pem`，再将指纹写入 `homelab_pve_ca_sha256`。

### Controller 的最小权限 Proxmox 身份

若启用动态 LXC 模式，Controller 使用权限分离（`privsep=1`）的 `codex-controller@pve!controller` 令牌，仅授予 4 个精确作用域角色（`HomelabCodexPool`、`HomelabCodexTemplate`、`HomelabCodexStorage`、`HomelabCodexBridge`），无任何 `/` 根权限；`proxmox.yml -e homelab_pve_prereqs_mode=apply -e homelab_pve_create_controller_token=true` 可自动创建并加密写入 `group_vars/all/pve_controller_token.vault.yml`（此时请勿在 `vault.yml` 中重复定义 `vault_homelab_pve_controller_token`）。

## 首次分步部署（在 `deploy/ansible` 目录执行）

所有命令均加 `-i inventory/<site>/hosts.yml` 与 `--ask-vault-pass`（或 `--vault-password-file <file>`）：

1. **控制节点准备**：`make venv && make collections`（全程校验 sha256）。
2. **复制并填写 inventory**：复制 `inventory/example` 为 `inventory/<site>`（Git 忽略），按表填好真实 IP、存储、镜像 digest、模型端点与 `vault.yml`（用 `ansible-vault encrypt` 加密，令牌可用 `secrets.token_urlsafe(48)` 生成）。
3. **Proxmox 前置资源**：`ansible-playbook proxmox.yml -e homelab_pve_prereqs_mode=apply -e homelab_pve_create_controller_token=true`。
4. **创建持久节点**：`ansible-playbook guests.yml -e homelab_pve_root_steps=true`（不开启 `homelab_pve_root_steps` 时可按指南先手工创建特权节点并写入 `/etc/homelab-managed`）。
5. **安装 K3s 与 Kueue**：`ansible-playbook k3s-server.yml`（自动置备固定校验版 K3s、`tools/provisioning/render_k3s_addons.py` 渲染的插件及 `deploy/kueue/codex-queues.yaml`）。
6. **编译构建产物**：`ansible-playbook build.yml`（从干净导出的 Git 树构建，写入 `manifest.json` 与 `<private dir>/release-receipt.json`）。第 3–6 步可合并为 `ansible-playbook site.yml`。
7. **制作并检验 Worker 镜像（可选，用于更新或自定义基镜像）**：准备 `linux/amd64` + Debian 12 + Codex CLI 的 OCI 布局基镜像，配置镜像仓与 `homelab_worker_mirror_commit`，执行 `ansible-playbook worker-image.yml` 完成离线自检（Gate G）并固定镜像 digest。
8. **创建 Worker 模板（仅传统动态 LXC 路径需要）**：`ansible-playbook worker-template.yml -e homelab_pve_root_steps=true -e homelab_confirm_create_template=<vmid> -e homelab_confirm_convert_template=<vmid>`。
9. **部署 Controller 栈**：`ansible-playbook controller.yml`（支持 `k3s-pod`、只读 UI、`homelab_install_ops_clis`、`homelab_custody_check_enabled`、`homelab_custody_prom_out`、`homelab_node_exporter_enabled` 及 `homelab_backup_enabled`）。
10. **只读整体验收**：`ansible-playbook verify.yml`，确认末尾输出 `VERIFIED: N of N expected checks ran, all PASS`。
11. **放行接收与首个测试任务（可选）**：`controller.yml --tags intake -e homelab_controller_intake_paused=false`，随后运行 `first-task.yml -e homelab_first_task_confirm=submit-one-task`。

支持阶段级 `--check --diff` 预演，并且所有构建与镜像步骤采用独占临时目录与独立 `.json` 完成回执，失败后可直接重跑而无需手动清理。

## `k3s-pod` 模式、只读控制台、TLS MCP 与监控/备份选项

`deploy/ansible/roles/controller/defaults/main.yml` 支持以下关键扩展变量：

- **`k3s-pod` 工作节点**：`homelab_capacity_mode: k3s-pod`、`homelab_worker_pod_hardening: true`、`homelab_worker_ephemeral_storage_limit: 8Gi`、`homelab_worker_active_deadline_seconds: "1800"`、`homelab_worker_node_selector: codex.homelab/role=worker`。
- **只读任务控制台与 Cloudflare Access**：`homelab_ui_read_only: true`、以及 `homelab_ui_access_enabled: true`（配合 `homelab_ui_access_team`、`homelab_ui_access_aud`、`homelab_ui_public_origin`、`homelab_cloudflared_sha256`、`vault_homelab_cloudflared_tunnel_token`）。
- **私有 TLS MCP 网关**：`homelab_gateway_principals_file`、`homelab_gateway_tls_cert`、`homelab_gateway_tls_key`。
- **运维 CLI、监控与备份**：`homelab_install_ops_clis`、`homelab_custody_check_enabled`、`homelab_custody_prom_out`、`homelab_node_exporter_enabled` / `homelab_node_exporter_bind_ip`、`homelab_backup_enabled` / `homelab_backup_dir` / `homelab_backup_retention_days`。

## 日常（Day-2）运维速查

| 场景 | 操作方法 |
| --- | --- |
| 升级 Controller / Gateway / UI | 拉取新版本后运行 `build.yml` 与 `controller.yml`，单元测试新目录并仅重启变更的服务 |
| 回滚版本 | `controller.yml -e homelab_release_tree=<上一版本目录>` |
| 暂停 / 恢复任务接收 | `controller.yml --tags intake -e homelab_controller_intake_paused=true`（或 `false`） |
| 轮换凭据 | 更新 `vault.yml` 后重新运行 `controller.yml` 或 `k3s-server.yml` |
| 备份与演练 | 使用 `tools/ops/homelab-backup.sh --verify-restore` 对 `controller.sqlite`、`custody` 与非敏感配置做在线热备并自动做 `PRAGMA integrity_check` 与 `git fsck` 校验；同时配合 Proxmox 定期备份 |
| 只读体检 | 在控制节点运行 `verify.yml`，或在 Proxmox 宿主机运行 `tools/ops/homelab-healthcheck.sh --k3s-vmid <vmid>` |

## 安全与贡献者校验规范

- 全部机密文件在节点上保持 `root` 所有、权限 `0600`；敏感任务全部启用 `no_log: true`。
- Proxmox API、Git/K3s/Go 下载包、Ansible Collections 与控制节点 Python 依赖均通过 SHA-256 或 GPG 指纹锁定。
- `tests/provisioning/test_ansible_deploy.py` 结合 `tests/provisioning/ansible_policy.py` 对 `deploy/ansible` 执行静态策略检查与 123 项注入缺陷测试，并验证所有模板渲染与二进制启动校验规则。
