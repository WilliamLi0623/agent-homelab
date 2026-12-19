[English](README.md) · [简体中文](README.zh-CN.md) · **繁體中文** · [日本語](README.ja.md) · [한국어](README.ko.md)

# 使用 Ansible 部署 agent-homelab

本文為希望於自有 Proxmox VE 主機執行 agent-homelab 的部署入口。Playbook 位於 [`deploy/ansible`](../../deploy/ansible)。

> **實機基準更新（2026-12-19）：** 維護者 homelab 目前於專用 KVM K3s 工作 VM 執行 `k3s-pod` + Kueue（提供選配 `gVisor` `RuntimeClass` 清單 `deploy/k3s/runtimeclass-gvisor.yaml`，預設維持 `runc`）、來自 Hermes 的經認證 TLS MCP 橋接（9 工具白名單，含唯讀 `list_tasks`）、託管 `ui/dist` 的唯讀 `codex-task-ui-bff` 主控台（PR #281 體驗與標頭加固）、已對齊的 `deploy/ansible/roles/controller` 變數（`CODEX_CONTROLLER_STRONG_WORKER_MODEL`、`KUBERNETES_TOOLCHAIN_HOST_PATH`/`PATHS`、`KUBERNETES_RUNTIME_CLASS_NAME`、`CODEX_WORKFLOW_ALLOWLIST_FILE`）、統一部署的 `cmd/codex-publish` / `cmd/codex-custody` 維運 CLI（透過 `homelab_install_ops_clis` 與 `homelab_custody_check_enabled` / `homelab_custody_prom_out` 啟用）、`tools/ops/sync-homelab-repos.sh`（支援 `--mirrors-only` 與全量 Worker 映像更新）、Hermes Kanban ↔ Controller + Telegram 閉環（`tools/ops/hermes-failure-retry-card.py`、`tools/ops/homelab-kanban-bridge.py`、`deploy/hermes/homelab-kanban-bridge.{service,timer}`），以及 `node_exporter` + Alertmanager + Grafana 監控（[`deploy/monitoring`](../../deploy/monitoring/README.zh-TW.md)、[`tools/ops`](../../tools/ops/homelab-healthcheck.sh)）。實機紀錄見 [`docs/CURRENT_STATE.md`](../CURRENT_STATE.md)；下方 2026-12-13 Ansible 角色稽核說明仍適用於從零全自動建置之邊界提示。

> **狀態（2026-12-13）：開始前請先閱讀此說明框。**
>
> **已在全新嵌套環境完整走通一次並修正問題；修正後的樹尚待二次實機重跑。**
> 2026-12-13 曾以外部部署者身分於 Proxmox VE 9.3.1（提交 `3e163c53`）嚴格依本指南實測，發現並修正了 13 項缺陷、補足 `verify.yml` 與 7 項前置手動步驟；所有安全性不變量（拒絕未標記或偽造標籤容器、`--skip-tags always` / `--start-at-task` 不觸及任何節點、最小權限 Proxmox 權杖對非授權資源回傳 403）皆獲實機證明。現行版本已納入全部修復與 123 項注入缺陷契約測試。
>
> Session 執行期與 Hermes 排程器不在這組基礎 Playbook 範圍內。執行前請審閱變更檔案並依實機環境調整設定。

## 核心保證：絕不擅自收編、絕不刪除

這組 Playbook 以 `root` 身分在 Proxmox 主機執行，為避免影響並存的既有容器與虛擬機，設計上採取下列保護措施：

- **所有權標記（Ownership marker）**：Playbook 建立的每個節點均帶上 Proxmox 標籤（`homelab-managed`、`homelab-<component>`）、描述標記，以及節點內的 `/etc/homelab-managed`；後續異動必須同時符合標籤與內部標記。執行中節點以 `pct exec` 讀取，已停止節點或範本則以唯讀 `debugfs -c` 檢查原始磁碟檔。
- **每次變更前必驗身分**：節點不會靜態寫入 inventory。每個 Playbook 皆先於 Proxmox 主機執行帶 `always` 標籤的身分驗證 Play，依當次隨機 nonce 暫時註冊 `verified_<component>_<nonce>`；驗證未通過時目標群組為 `all:!all`（不匹配任何主機），且變更任務使用的 `homelab_guest_proof` 與 VMID 皆綁定當次 nonce，禁止使用 `--skip-tags always` 或以 `-e` 覆寫連線變數。
- **不隱式收編、不刪除資源**：僅當顯式列於 `homelab_adopt_vmids` 時才會接觸既有節點；角色本身不會刪除任何節點、磁碟、資料卷、資料庫、備份、Proxmox 使用者、權杖、角色或 ACL（唯一例外為建立 worker 範本時清除其自身 SSH 主機金鑰以利複製後重新產生）。靜態安全策略 `tests/provisioning/ansible_policy.py` 會檢查所有任務、條件、範本與指令。
- **不覆寫既有 Proxmox 權限，不可逆操作須精確確認**：資源池、角色、使用者與權杖僅於缺漏時建立，絕不於重跑時輪換現有權杖；不可逆操作須在確認變數填入精確 VMID（及映像摘要）。

## 部署架構與元件組成

- **Controller 節點（非特權 LXC）**：執行 `codex-controller-v3`（`:18080`）、`codex-mcp-gateway`（`:8090`）、`codex-task-ui-bff`（`:8081` / `:8080`）與受管 SQLite / Git custody。每次建置安裝於 `/usr/local/libexec/codex-homelab/<tree>/`，透過變數切換升級或回滾；可選安裝 `cloudflared` 對接 Cloudflare Access。
- **K3s 伺服器 / 工作節點與 Kueue**：執行固定校驗版本的 K3s 與 Kueue。在 `k3s-pod` 模式下，Worker Job 直接在專用 KVM K3s 工作 VM 上作為短期隔離 Pod 排程執行，不再於執行期複製動態 LXC；傳統動態 LXC 範本路徑保留 VMID `3900–3902` 與複製範圍 `3000–3899`。
- **排程器（可選獨立元件）**：Hermes Kanban 透過私有認證 TLS MCP 閘道驅動 Controller（見 [Hermes 整合指南](../integrations/hermes.md)）。

## 前置需求與主機手動準備

| 項目 | 需求 |
| --- | --- |
| Proxmox VE | 9.x 單一節點（實測版本 9.3.1） |
| 儲存空間 | 支援 `rootdir` 與 `images` 的**目錄型**儲存區（建議至少 100 GB 可用空間）以及主機唯讀紀錄目錄 `homelab_pve_record_dir` |
| 網路 | 單一橋接器（`vmbr0`），常駐節點配置固定 IP，Controller 與工作節點須可連線 K3s API（`6443`） |
| 控制節點（Control node） | Linux，Python >= 3.12（`ansible-core 2.21.7`）、`git`、已固定指紋的 root SSH 金鑰；建置需 Go 1.27.5、Node.js 22 / npm，建置映像需 `bwrap`、`gpg`/`gpgv`、`xz`、`taskset` |
| 容器範本與模型端點 | `vztmpl` 中的 Ubuntu 標準範本（如 24.04），以及相容 Chat Completions 的模型端點與金鑰 |

### Proxmox VE 主機一次性準備

1. 若無訂閱且需以 apt 安裝套件，先切換至 no-subscription 套件庫。
2. 設定允許 `rootdir,images` 的目錄儲存區（`pvesm set local ...` 或 `pvesm add dir homelab-disks ...`）。
3. 備妥具備 DHCP/NAT 的私有或區域網橋。
4. 執行 `pveam update && pveam download local ubuntu-24.04-standard_24.04-2_amd64.tar.zst`。
5. 建立供 Ansible 使用的維運 API 權杖（`ansible@pve`），並將 secret 填入 `vault_homelab_pve_operator_token_secret`。
6. 設定控制節點至 Proxmox `root` 的 SSH，並人工比對指紋寫入 `known_hosts`（Playbook 禁止關閉主機金鑰檢查）。
7. **固定 Proxmox VE API CA 憑證**：設定 `homelab_pve_ca_file` 與 `homelab_pve_ca_fetch: true` 經已固定指紋的 SSH 取得 `/etc/pve/pve-root-ca.pem`，再記錄 `homelab_pve_ca_sha256`。

## 首次分步部署（於 `deploy/ansible` 目錄執行）

所有指令均須搭配 `-i inventory/<site>/hosts.yml` 與 `--ask-vault-pass`（或 `--vault-password-file <file>`）：

1. **控制節點準備**：`make venv && make collections`。
2. **建立 inventory**：複製 `inventory/example` 至 `inventory/<site>`，替換文件保留值，建立並以 `ansible-vault encrypt` 加密 `vault.yml`。
3. **Proxmox 前置項目**：`ansible-playbook proxmox.yml -e homelab_pve_prereqs_mode=apply -e homelab_pve_create_controller_token=true`。
4. **建立常駐節點**：`ansible-playbook guests.yml -e homelab_pve_root_steps=true`。
5. **部署 K3s 與 Kueue**：`ansible-playbook k3s-server.yml`。
6. **建置產物**：`ansible-playbook build.yml`（第 3–6 步亦可直接執行 `ansible-playbook site.yml`）。
7. **建置並驗證 Worker 映像（選用）**：設定基礎 OCI 映像、鏡像來源與 `homelab_worker_mirror_commit`，執行 `ansible-playbook worker-image.yml` 通過離線 Gate G 檢查。
8. **建立 Worker 範本（僅傳統動態 LXC 需要）**：`ansible-playbook worker-template.yml -e homelab_pve_root_steps=true -e homelab_confirm_create_template=<vmid> -e homelab_confirm_convert_template=<vmid>`。
9. **部署 Controller 服務棧**：`ansible-playbook controller.yml`。
10. **唯讀整體驗證**：`ansible-playbook verify.yml`，確認結尾輸出 `VERIFIED: N of N expected checks ran, all PASS`。
11. **開啟接收與首個測試任務（選用）**：`controller.yml --tags intake -e homelab_controller_intake_paused=false` 後執行 `first-task.yml -e homelab_first_task_confirm=submit-one-task`。

## `k3s-pod` 模式、唯讀主控台、TLS MCP 與監控/備份選項

`deploy/ansible/roles/controller/defaults/main.yml` 支援下列選用能力：

- **`k3s-pod` 工作節點**：`homelab_capacity_mode: k3s-pod`、`homelab_worker_pod_hardening: true`、`homelab_worker_ephemeral_storage_limit: 8Gi`、`homelab_worker_active_deadline_seconds: "1800"`、`homelab_worker_node_selector: codex.homelab/role=worker`。
- **唯讀任務主控台與 Cloudflare Access**：`homelab_ui_read_only: true`、`homelab_ui_access_enabled: true` 等設定。
- **私有 TLS MCP 閘道**：`homelab_gateway_principals_file`、`homelab_gateway_tls_cert`、`homelab_gateway_tls_key`。
- **維運 CLI、監控與備份**：`homelab_install_ops_clis`、`homelab_custody_check_enabled`、`homelab_custody_prom_out`、`homelab_node_exporter_enabled` / `homelab_node_exporter_bind_ip`、`homelab_backup_enabled` / `homelab_backup_dir` / `homelab_backup_retention_days`。

## 日常維運（Day-2）與安全查驗

- 升級與回滾：透過 `build.yml` + `controller.yml` 或 `-e homelab_release_tree=<舊目錄>` 切換。
- 備份與還原演練：透過 `tools/ops/homelab-backup.sh --verify-restore` 執行 `controller.sqlite` 線上熱備與還原 `PRAGMA integrity_check` / `git fsck` 驗證，並搭配 Proxmox 主機備份。
- 靜態安全驗證：`tests/provisioning/test_ansible_deploy.py` 搭配 `tests/provisioning/ansible_policy.py` 對 Playbook 與範本執行策略檢查與 123 項注入缺陷驗證。
