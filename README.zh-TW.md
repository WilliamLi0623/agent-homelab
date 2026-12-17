[English](README.md) · [简体中文](README.zh-CN.md) · **繁體中文** · [日本語](README.ja.md) · [한국어](README.ko.md)

# Agent Homelab

Agent Homelab 是一個實驗性的自架控制平面，用來在單一 Proxmox VE 主機上執行無介面（headless）的程式開發代理程式。每個程式開發任務都在各自的短期容器中執行：Controller（控制器）從範本複製出一個工作節點，依照範圍嚴格限定、每次嘗試各自獨立的協定在其中執行代理程式，以 Git bundle 的形式取回結果，再釋放該工作節點。排程與優先順序由 Hermes Kanban 負責；執行則僅由 Controller 負責。

> **狀態：開發中。** 本專案還無法直接安裝使用，也沒有受支援的正式版本。目前哪些部分已經可以使用，請參閱[專案狀態](#專案狀態)。

本頁譯自英文版 README。`cmd/`、`deploy/`、`tools/`、`tests/` 與 `docs/` 底下的元件文件目前僅提供[英文版](README.md#repository-layout)。

## 架構

```mermaid
flowchart LR
    kanban["Hermes Kanban<br/>（排程）"] -->|"任務"| gateway["MCP 閘道"]
    gateway --> controller["Controller<br/>（執行）"]
    console["任務主控台<br/>（位於 Cloudflare Access 之後）"] --> bff["任務 UI 後端"]
    bff --> controller
    controller -->|"複製 / 釋放"| proxmox["Proxmox VE"]
    controller -->|"Kubernetes Job"| k3s["K3s 伺服器"]
    proxmox --> worker["工作節點容器<br/>（K3s agent）"]
    k3s --> worker
    controller <-->|"工作節點協定"| worker
```

目標設計：與 Hermes 的串接尚未建立（請參閱[專案狀態](#專案狀態)）。

- **Hermes Kanban** 記錄要做的事、其優先順序與歷程。它透過 MCP 閘道在任務層級與 Controller 互動：看板卡片的每一次嘗試對應一個 Controller 任務，卡片則同步呈現 Controller 中的執行狀態。
- **Controller**（[`cmd/controller`](cmd/controller/)）掌管執行狀態。只有它能建立與釋放工作節點、啟動與取消執行，以及收集結果。它不會推送分支，也不會建立 pull request。
- **工作節點**是從範本複製而來的短期 Proxmox LXC 容器。每個工作節點內部執行一個巢狀的 K3s agent 並加入叢集；接著 Controller 會在該節點上為這次嘗試啟動一個 Kubernetes Job。工作節點使用 3000–3899 範圍內的 VMID，範本則使用 3900–3902。
- **工作節點協定**（[`internal/workerprotocol`](internal/workerprotocol/)）會將每次嘗試繫結到一份附有版本號的執行規格（儲存庫、基準提交、分支、驗證指令）。控制要求依每次嘗試個別進行身分驗證，結果則以有大小上限的 Git bundle 傳回，由 Controller 檢查並保存。
- **任務主控台**（[`ui/`](ui/)）是供維運與診斷使用的介面，透過任務 UI 後端（[`cmd/task-ui-bff`](cmd/task-ui-bff/)）提供。依支援的設計，主控台位於身分感知代理（Cloudflare Access）之後：後端預設只監聽回送位址，並在 Access 模式下自行驗證 Access 權杖。

排程與執行之間的界線記錄在[擁有者的決定](docs/design/controller-kanban-boundary-owner-decision-20261110.md)與[卡片與任務的對應設計](docs/design/hermes-controller-card-task-mapping.md)中。更多細節以及早期設計中已被取代的文件清單，請參閱 [docs/architecture.md](docs/architecture.md)。

## 專案狀態

目前已有的部分：

- Controller、MCP 閘道、任務 UI 後端、工作節點代理程式與任務主控台皆已在本儲存庫中實作，並附有原始碼測試。
- 以 `main` 建置的版本正在維護者的家用實驗室中執行，並逐步投入使用。

尚未串接或尚未驗證的部分：

- 在目前的建置上，Controller 尚未端對端完成任何任務。
- Hermes Kanban 尚未與 Controller 串接。

早期設計已凍結並保留供參考：不經過 Controller 的工作節點路徑（`homelab-ops-mcp`、`homelab-run-agent`）以及舊版 Session 工具。專案的正式狀態、決定與尚未關閉的關卡記錄在 [docs/CURRENT_STATE.md](docs/CURRENT_STATE.md) 中。

## 環境需求

建置與測試原始碼不需要家用實驗室、模型提供者的登入或任何憑證：

- Go（`go.mod` 宣告 1.25.0；CI 使用 1.27.5）
- Git、Bash 與標準 Unix 工具
- Python 3；部分契約測試另需 [`tests/requirements.txt`](tests/requirements.txt) 中的 `PyYAML`
- OpenSSH `ssh-keygen`（供本機測試 fixture 使用）
- Node.js 22 與 npm，用於任務主控台

僅在 Linux 上才有的行為，需要在 Linux 上執行才能驗證。若要實際執行整個系統，還需要一台 Proxmox VE 主機、一個 K3s 叢集、一個工作節點範本以及私有的部署設定；本儲存庫目前尚未提供可重現的安裝方式。

## 快速開始

### 建置與測試

在儲存庫根目錄執行合併關卡中的檢查：

```sh
go build ./...
go vet ./...
go test ./... -count=1
git diff --check
bash scripts/check-public-hygiene.sh
```

執行 Python 契約測試（請先安裝 [`tests/requirements.txt`](tests/requirements.txt) 中的相依套件；完整執行需要數分鐘）：

```sh
python3 -B scripts/run-python-contracts.py
```

修改 `scripts/` 底下的檔案時，另需執行 `bash scripts/test-check-scripts.sh`。[原始碼初始設定指南](docs/development/bootstrap.md)說明了先決條件、離線模組快取與暫存目錄的設定。

### 任務主控台

```sh
npm --prefix ui ci --no-audit --no-fund
npm --prefix ui test -- --run
npm --prefix ui run build
npm --prefix ui run dev
```

開發伺服器監聽 4173 連接埠，並將 `/ui/api` 代理至 `127.0.0.1:8081` 上的任務 UI 後端。後端的 Cloudflare Access 設定請參閱自架 UI 指南中的「[Cloudflare Access 模式](docs/integrations/self-hosted-ui.md#cloudflare-access-mode)」一節。

## 儲存庫結構

| 路徑 | 內容 |
| --- | --- |
| `cmd/controller`、`internal/api`、`internal/orchestrator` | Controller：任務 API、執行狀態、觀察迴圈 |
| `internal/capacity`、`internal/executor` | 在 Proxmox 上建立工作節點，在 K3s 上執行 Kubernetes Job |
| `cmd/agentd`、`internal/workerprotocol`、`internal/workercontrol` | 工作節點代理程式，以及 Controller 與工作節點之間的協定 |
| `cmd/mcp-gateway`、`internal/mcp` | MCP 閘道（任務層級的工具） |
| `cmd/task-ui-bff`、`ui/` | 任務 UI 後端與以 React 打造的任務主控台 |
| `cmd/responses-bridge` | 具身分驗證的獨立 Responses API 橋接服務 |
| `cmd/homelab-ops-mcp`、`cmd/homelab-run-agent` | 已凍結、不經過 Controller 的工作節點路徑（保留） |
| `deploy/` | 服務單元、K3s、Hermes 與 CI 執行器相關資料 |
| `tools/`、`tests/` | 離線佈建工具與 Python 契約測試 |
| `docs/` | 架構、設計紀錄、維運手冊與[專案看板](docs/CURRENT_STATE.md) |

`cmd/`、`deploy/`、`tools/`、`tests/` 與 `docs/` 底下各元件的 README 提供給操作人員的參考資料（英文）。

## 安全模型

以下為設計規則；這些規則在實際運作的部署上是否確實落實，尚未經過驗證。

- 代理程式能存取哪些資源，是由平台而非代理程式的提示詞來限制：受限的 Proxmox 權杖與資源池、固定的工作節點 VMID 範圍、每次嘗試各自獨立的憑證與隔離，以及由部署設定的上限。
- 工作節點不得取得 Proxmox 憑證、虛擬化主機的 SSH 金鑰、主機掛載或 Docker socket。在執行方面，Hermes 只持有閘道的憑證，不持有 Proxmox 權杖、Kubernetes 憑證或工作節點的 SSH 金鑰。
- 結果不明（`UNKNOWN`）的操作，只能透過讀回作為依據的紀錄來確認，絕不以重複執行的方式處理。
- 憑證以及真實的主機名稱或位址絕不會進入儲存庫。範例使用 `192.0.2.0/24`、`example.invalid` 等文件專用值。

若發現安全性弱點，請依照 [SECURITY.md](SECURITY.md) 的說明私下回報；該檔案也列出了絕不可提交至儲存庫的內容。

## 參與貢獻

開始之前，請先閱讀 [CONTRIBUTING.md](CONTRIBUTING.md)。每項變更都必須通過上述的合併關卡，且每個提交都必須使用 GitHub 的 noreply 電子郵件地址。[AGENTS.md](AGENTS.md) 是維護者的程式開發代理程式所使用的指示檔案。

## 授權條款

採用 [Apache-2.0](LICENSE) 或 [MIT](LICENSE-MIT) 雙授權條款，可任選其一。
