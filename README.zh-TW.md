[English](README.md) · [简体中文](README.zh-CN.md) · **繁體中文** · [日本語](README.ja.md) · [한국어](README.ko.md)

# Agent Homelab

Agent Homelab 是一個實驗性的自架控制平面，用來執行無介面（headless）的程式開發代理程式。每個程式開發任務都在專用 KVM K3s 虛擬機上的短期 Kubernetes Pod 中執行（透過 `CODEX_CAPACITY_MODE=k3s-pod` 與 Kueue 准入排程，取代早期的動態 Proxmox LXC 工作節點），依照範圍嚴格限定、每次嘗試各自獨立的協定執行代理程式，以受管 Git bundle 的形式取回結果，再銷毀工作 Pod。排程與優先順序由 Hermes Kanban 負責；執行則僅由 Controller 負責。

> **狀態：** 已在維護者的家庭實驗室投入運作（於專用 KVM K3s 工作 VM 運行 `k3s-pod` + Kueue、透過認證 TLS MCP 連接 Hermes、唯讀任務主控台，以及 Prometheus/Grafana 託管監控）。驗證細節與部署邊界請參閱[專案狀態](#專案狀態)與 [docs/CURRENT_STATE.md](docs/CURRENT_STATE.md)。

## 架構

```mermaid
flowchart LR
    kanban["Hermes Kanban<br/>（排程）"] -->|"TLS MCP"| gateway["MCP gateway"]
    gateway --> controller["Controller<br/>（執行）"]
    console["任務主控台<br/>（位於 Cloudflare Access 之後）"] --> bff["任務 UI 後端<br/>（唯讀）"]
    bff --> controller
    controller -->|"Job + Kueue"| k3s["K3s server<br/>（KVM 工作 VM）"]
    k3s --> pod["短期 Worker Pod"]
    controller <-->|"worker 協定"| pod
    gateway -->|"list_tasks (15s)"| bridge["homelab-kanban-bridge"]
    bridge -->|"回寫與 D40 重試"| kanban
    bridge -->|"HTML 推播"| telegram["Telegram"]
    custody["codex-custody + node_exporter"] -->|"抓取（防火牆限制）"| monitor["Prometheus + Grafana"]
```

線上任務於專用 KVM K3s 工作 VM（`CODEX_CAPACITY_MODE=k3s-pod`）透過 Kueue 排程執行；Proxmox 主機保留映像更新與維運健檢腳本（`tools/ops/refresh-worker-image.sh`、`tools/ops/homelab-healthcheck.sh`）。請參閱[專案狀態](#專案狀態)。

## 專案狀態

目前已實作並在維護者環境實際驗證可用的項目：

- **Controller 與 K3s Pod 執行（`k3s-pod` + Kueue）**：在專用 KVM K3s 工作 VM 的短期 Kubernetes Pod 中執行任務（提供選配 `gVisor` `RuntimeClass` 清單 `deploy/k3s/runtimeclass-gvisor.yaml`，預設維持 `runc`）；預設 `muse` 多輪上限提升至 `32`；支援 Controller 執行中重啟恢復、行程群組取消（`cancel_task` -> `CANCELLED`）、`base_ref` 防 Git 選項注入驗證（`workflowcontract.ValidateBaseRef` + `--end-of-options`，PR #283）、Git 語意驗證失敗確定性結案為 `ErrResultInvalid` 並釋放預留配額（PR #284）、完成後自動清理 Pod/Job，並支援雙檔位模型路由（`worker` -> `glm-5.3-flash`，`worker-strong` -> `muse-ember-1.1` / `muse-spark-1.3-contributor` / `gpt-6.3-astra`）。
- **儲存庫 `WORKFLOW.md` 契約與唯讀主機工具鏈**：依 `CODEX_WORKFLOW_ALLOWLIST_FILE` 驗證儲存庫內建 `WORKFLOW.md`（MCP `dispatch_task` 可省略 `validation_command`），唯讀掛載主機工具鏈（`/opt/codex-toolchains`，經 `/v1/status` `toolchains` 呈現）並自動連接離線 `PUB_CACHE`/`FLUTTER_ROOT`，無需將 SDK 包進 Worker 映像檔。
- **Hermes TLS MCP、Kanban 閉環與 Telegram 推播**：`hermes-gateway` 透過私有認證 TLS（`https://<controller-guest>:8090/mcp`）連接 9 個執行工具白名單（新增唯讀 `list_tasks`）。`tools/ops/homelab-kanban-bridge.py`（`deploy/hermes/homelab-kanban-bridge.{service,timer}`，15s 輪詢）將終態自動回寫 Hermes Kanban（`SUCCEEDED` -> `review`，`FAILED`/`CANCELLED` -> `blocked` 並透過 `tools/ops/hermes-failure-retry-card.py` 建立關聯 D40 重試卡，`UNKNOWN` 僅阻斷不重放），並推播經跳脫的 HTML Telegram 通知。
- **唯讀任務主控台（`codex-task-ui-bff` + `ui/dist`）**：提供 React 任務主控台、`/ui/api/status`、嘗試 diff、已發佈 PR 連結檢視與唯讀 `RetryHandoffCard`（`UNKNOWN` 狀態不顯示），並拒絕寫入請求（`403 read_only_mode`）。已完成 PR #281 加固：終態不開 SSE、`/diff` 去重單次擷取、快捷鍵導覽（`/`、`j`、`k`、`Esc`）、桌面 Sticky 雙欄、檔案跳轉 Chip 與全部展開/摺疊，以及 `Permissions-Policy`/`COOP`/`Cache-Control` 回應標頭。
- **維運託管、發佈與監控**：`cmd/codex-publish`（`--confirm --draft` PR 流程及 SQLite `git_publications` 寫回）、`cmd/codex-custody`（JSON 配額檢視、`flock` 清理與 `--prom-out` Prometheus 指標輸出）、`tools/ops/`（`homelab-healthcheck.sh`、`refresh-worker-image.sh`、`sync-homelab-repos.sh`），以及 `deploy/monitoring/`（5 條告警規則與 Grafana 總覽儀表板，TCP `9100` 防火牆僅開放給監控節點）。

早期設計已凍結並保留作參考：沒有 Controller 的工作路徑（`homelab-ops-mcp`、`homelab-run-agent`）、動態 Proxmox LXC 工作節點及舊的 Session 工具。專案的規範狀態、設計決策與待決門檻請參閱 [docs/CURRENT_STATE.md](docs/CURRENT_STATE.md)。

## 需求

建置並測試原始碼不需要 homelab、服務商登入帳號或憑證：

- Go（`go.mod` 宣告為 1.25.0；CI 使用 1.27.5）
- Git、Bash 與標準 Unix 工具
- Python 3；部分契約測試還需要 [`tests/requirements.txt`](tests/requirements.txt) 中的 `PyYAML`
- OpenSSH `ssh-keygen`（本機測試假資料使用）
- Node.js 22 與 npm（用於建置與測試任務主控台）

僅限 Linux 的行為需要於 Linux 環境執行。實際運行完整系統還需要一台 Proxmox VE 主機、一台 K3s 工作 VM、建置好的 worker 映像以及私有部署設定（Ansible 角色與手動前置步驟請參閱 [docs/deploy/README.zh-TW.md](docs/deploy/README.zh-TW.md) 與 [`deploy/ansible`](deploy/ansible)）。

## 快速開始

### 建置與測試

從儲存庫根目錄執行合併門禁檢查：

```sh
go build ./...
go vet ./...
go test ./... -count=1
git diff --check
bash scripts/check-public-hygiene.sh
```

執行 Python 契約測試（請先安裝 [`tests/requirements.txt`](tests/requirements.txt)；完整執行需要數分鐘）：

```sh
go run ./cmd/contract-runner
```

變更 `scripts/` 底下的檔案時，還需執行 `bash scripts/test-check-scripts.sh`。先決條件、離線模組快取與暫存目錄設定說明見[原始碼引導指南](docs/development/bootstrap.md)。

### 任務主控台

```sh
npm --prefix ui ci --no-audit --no-fund
npm --prefix ui test -- --run
npm --prefix ui run build
npm --prefix ui run dev
```

開發伺服器監聽埠 4173，並將 `/ui/api` 代理至位於 `127.0.0.1:8081` 的任務 UI 後端。後端的 Cloudflare Access 設定位於自架 UI 指南的 [Cloudflare Access 模式](docs/integrations/self-hosted-ui.md#cloudflare-access-mode)一節。

## 儲存庫配置

| 路徑 | 內容 |
| --- | --- |
| `cmd/controller`、`internal/api`、`internal/orchestrator` | Controller：任務 API、執行狀態機與觀測迴圈 |
| `internal/capacity`、`internal/executor` | Worker 容量生命週期與 K3s + Kueue 上的 Kubernetes Job/Pod 執行 |
| `cmd/agentd`、`internal/workerprotocol`、`internal/workercontrol` | Worker 代理與 Controller-worker 協定 |
| `cmd/mcp-gateway`、`internal/mcp` | 認證 TLS MCP 閘道（9 個任務層級工具，含唯讀 `list_tasks`） |
| `cmd/task-ui-bff`、`ui/` | 唯讀任務 UI 後端與 React 任務主控台 |
| `cmd/codex-publish`、`cmd/codex-custody` | 經託管驗證的 Git/Draft PR 發佈與配額/指標/清理 CLI |
| `cmd/responses-bridge` | 經認證的獨立 Responses API 橋接器 |
| `cmd/homelab-ops-mcp`、`cmd/homelab-run-agent` | 不經 Controller 的凍結工作路徑（保留供參） |
| `deploy/`、`deploy/k3s/`、`deploy/hermes/`、`deploy/monitoring/` | Ansible 角色、systemd 單元、K3s/Kueue 與選配 `gVisor` `RuntimeClass` 清單、Hermes 橋接定時單元、Prometheus 告警與 Grafana 儀表板 |
| `tools/`、`tools/ops/`、`tests/` | 映像更新、鏡像同步、健檢、`hermes-failure-retry-card.py`、`homelab-kanban-bridge.py`、離線佈建工具與 Python 契約測試 |
| `docs/` | 架構、設計紀錄、維運手冊與[專案狀態板](docs/CURRENT_STATE.md) |

`cmd/`、`deploy/`、`tools/`、`tests/` 與 `docs/` 底下的元件 README 載有操作參考資料。

## 安全性模型

下列規則已於實機部署驗證並由自動化強制執行：

- 由平台而非代理程式提示詞限制接觸範圍：專用 KVM K3s 工作 VM 上的短期隔離 Pod、每次嘗試獨立的憑證、與工作區隔離的 Go/暫存快取，以及部署設定的上限。
- 不得向 Worker 提供 Proxmox 憑證、hypervisor SSH 金鑰、主機掛載或 Docker socket。就執行面而言，Hermes 僅持有 TLS MCP 閘道憑證，沒有 Proxmox 權杖、Kubernetes 憑證或 worker SSH 金鑰。
- 結果不明（`UNKNOWN`）的操作透過回讀權威紀錄結算，絕不直接重複執行（以 `--check-invariants` 檢查）。
- `node_exporter` 於 TCP `9100` 開放的指標埠由 `iptables` 限制僅允許監控主機與本機迴路存取。
- 憑證與真實主機名稱或位址絕不可進入儲存庫；範例統一使用 `192.0.2.0/24` 與 `example.invalid` 等文件保留值。

請依 [SECURITY.md](SECURITY.md) 所述方式私下回報安全性弱點，該文件同時列出嚴禁提交的內容。

## 參與貢獻

動手前請先閱讀 [CONTRIBUTING.zh-TW.md](CONTRIBUTING.zh-TW.md)。所有變更都需通過上述合併門禁，且每次提交均應使用 GitHub noreply 電子郵件位址。[AGENTS.md](AGENTS.md) 記載了維護者對開發代理程式的指引。

## 授權條款

依您的選擇，採用 [Apache-2.0](LICENSE) 或 [MIT](LICENSE-MIT) 雙重授權。
