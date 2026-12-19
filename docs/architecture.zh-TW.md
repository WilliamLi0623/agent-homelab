[English](architecture.md) · [简体中文](architecture.zh-CN.md) · **繁體中文** · [日本語](architecture.ja.md) · [한국어](architecture.ko.md)

# 架構說明

## D40 架構方向（實機基準）

Hermes Kanban 負責任務排程、卡片優先順序與控制（運行於 `<hermes-guest>` 的 `hermes-gateway`）。Controller（`<controller-guest>`）獨占執行權，負責啟動/取消執行、觀測進度並回收經校驗的 Git bundle 託管結果。Hermes 透過經認證的私有 TLS MCP 閘道（`https://<controller-guest>:8090/mcp`，9 工具執行白名單，含唯讀 `list_tasks`）於任務層級呼叫 Controller；`homelab-kanban-bridge`（`tools/ops/homelab-kanban-bridge.py`、`deploy/hermes/homelab-kanban-bridge.{service,timer}`，15s 輪詢）將終態回寫 Hermes Kanban（`SUCCEEDED` -> `review`，`FAILED`/`CANCELLED` -> `blocked` 並透過 `tools/ops/hermes-failure-retry-card.py` 建立關聯 D40 重試卡，`UNKNOWN` 拒絕自動重試）並推播轉義 HTML Telegram 通知。唯讀任務 UI（`codex-task-ui-bff` + 受 Cloudflare Access 保護的 React SPA）提供狀態、單次擷取 diff、已發佈 PR 連結、快捷鍵導覽、`RetryHandoffCard`（`UNKNOWN` 隱藏）與加固安全標頭，不開放寫入操作（PR #281）。實機工作節點運行於 `CODEX_CAPACITY_MODE=k3s-pod` 模式，在專用 KVM K3s 工作 VM 上執行受 Kueue 准入排程的短期隔離 Kubernetes Pod（附選配 `gVisor` `RuntimeClass` 清單 `deploy/k3s/runtimeclass-gvisor.yaml`，預設維持 `runc`）；Git 語意驗證確定性失敗結案為 `ErrResultInvalid` 並釋放預留配額（PR #284）；`WORKFLOW.md` 讀取透過 `ValidateBaseRef` 與 `--end-of-options` 防禦選項注入（PR #283）；`muse` 預設多輪上限為 `32` 並支援離線 `PUB_CACHE`/`FLUTTER_ROOT` 與 `fixed_ember`/`fixed_spark`/`gpt-6.3-astra` 雙檔位路由。主機維運 CLI（`cmd/codex-publish`、`cmd/codex-custody`）與 `tools/ops/sync-homelab-repos.sh` 處理受控分支 / Draft PR 發佈、映像與裸倉同步及配額/不變量/Prometheus textfile 指標匯出，並由 Prometheus + Alertmanager + Grafana（`deploy/monitoring`）進行蒐集與告警。請參閱[當前狀態](CURRENT_STATE.md)、[D40 決策](design/controller-kanban-boundary-owner-decision-20261110.md)與[映射草案](design/hermes-controller-card-task-mapping.md)。

## 已取代的歷史文件

下列頁面描述早期的 Controller / Session 部署或其安全態勢，僅保留作歷史參考；每頁頂部皆附狀態橫幅，不再作為新部署指南：

- [部署](deployment.md)、[維運](operations.md) 與 [復原](recovery.md) 指南、[安全快照](security.md) 與 [威脅模型](threat-model.md)；
- [ChatGPT MCP 應用整合](integrations/chatgpt-mcp-app.md)、[Hermes 整合文件的歷史章節](integrations/hermes.md#superseded-hermes-to-controller-integration-notes) 以及除 [Cloudflare Access 模式](integrations/self-hosted-ui.md#cloudflare-access-mode) 外的[自架任務 UI](integrations/self-hosted-ui.md) 內容。

該時期保留的材料包含 Session UI（`cmd/codex-session-ui`）、Session 產物安裝器（`cmd/codex-artifact-install`）、`deploy/systemd` 中的服務單元以及 `deploy/bootstrap` 中的引導腳本（含 V2 重建與 V3 遷移入口）。

## 已凍結的 D38 工作路徑

2026-10-12/13 的 D38 決策曾劃分下述職責；其後已被 D40 執行路徑取代。D38 工作路徑與 W12 現已凍結並封存保留。Ops MCP、原生執行代理程式與離線評分器均已完成原始碼實作，Hermes 設定仍屬範本形態，其存在並不證明已實機強制執行或完成端對端運行。各元件狀態與驗收門檻見[繁體中文總覽](../README.zh-TW.md)與[當前狀態](CURRENT_STATE.md)。

| 職責 | 歸屬 | 邊界 |
| --- | --- | --- |
| 排程 | Hermes Kanban（含 planner、scheduler/runner 與 `vm101-runner` 設定） | 拆解與排序卡片、選擇 harness 與 worker 設定檔、決定建立/復用/釋放時機。日常排程採 GLM 5.3 Flash，規劃與例外處理採 Claude planner 設定檔。 |
| 執行 | `homelab-ops-mcp` 工具與強制指令 `homelab-run-agent` | MCP 工具提供工作節點操作；強制指令執行器負責啟動、取消與回收結果。工作實例使用 VMID 3000–3899；VM101 保留為特殊執行器。 |
| 邊界強制 | 平台邊界 | `codex-workers` Proxmox 資源池與受限權杖、標籤檢查、SSH 強制指令、每次執行隔離及部署上限獨立於提示詞約束；Hermes 不直接呼叫 Proxmox 或 K3s。 |

`<controller-guest>` 與其資料庫予以保留。連線前僅由指定的 D39 復原通道操作 `<controller-guest>` 並提交測試任務。在凍結的 D38 路徑下，`UNKNOWN` 狀態僅能依原操作回執與平台權威紀錄（及所需實例/執行與託管觀測）結算，匹配標籤不足以取代遺失的生命週期回執，不確定性絕不允許重播變更操作。詳見[生命週期契約](../cmd/homelab-ops-mcp/README.md#lxc-lifecycle-contract-w4a-source-and-fakes)、[當前狀態](CURRENT_STATE.md)與 [Hermes 範本指南](../deploy/hermes/README.md)。

在凍結的 D38 原始碼中，Ops 伺服器透過私有路徑啟動原生執行：先檢查信任固定值、工作節點繫結與建立回執，再寫入持久化意圖並提交；直接呼叫匯出的 `ForcedSSH` 配接器會在傳輸前傳回 `ErrUnsupportedRunContract`。僅有原生終態觀測尚不足以結算日誌或清理節點，必須驗證獨立託管結果（見 [P3 整合與正式託管契約](../cmd/homelab-ops-mcp/README.md#p3-integration-and-production-custody-x5)）。

[離線預檢](provisioning/prerequisites.md) 檢查明確產物清單與位元組，[離線評分器](evals/noncontroller-scheduler/SCORING.md) 為結構化結果評分；兩者均不進行實機排程。[復原契約](runbooks/noncontroller-recovery.md) 維持啟用封鎖且 RC-1 至 RC-7 驗收項目仍保持開啟。CI 採用[受信任參與者工作閘門](ci-runner-hardening.md)、僅回報狀態的自架彙總與[執行器見證/出站/重設控制](runbooks/runner-reset-egress.md)。

## 歷史 V3 架構與程式碼快照

> **狀態：歷史 V3 快照。** 實機現況請參閱上方 D40 架構方向。
> Controller 與 agentd 預設拒絕啟動；維護者明確破窗開關說明見[凍結稽核處置](migration/frozen-audit-disposition-2026-10-14.md#legacy-go-executable-guard-n02)。以下保留正文描述的是舊架構線，並非現行建議部署。

Controller 決定**要做什麼**邏輯任務，模型路由器決定**由哪個**模型處理嘗試，執行代理決定**執行類別**。Capacity Manager 負責動態 LXC 增減，K3s 調度 Pod，Kueue 負責准入與配額。

## 持久角色（V3 歷史視角）

| 資源 | 角色 | 一般程式開發工作 |
| --- | --- | --- |
| `<control-guest>` `codex-control` | Controller API（`cmd/controller`）、SQLite、模型路由、執行代理、容量管理 | 禁止執行 |
| MCP gateway、task UI BFF | 獨立行程（`cmd/mcp-gateway`、`cmd/task-ui-bff`）；gateway 直接讀寫 Controller SQLite（`ReadWritePaths=/var/lib/codex-controller`） | 不適用 |
| `<k3s-control-guest>` `k3s-control` | 特權 K3s 伺服器與控制平面服務 | 由 taint 禁止 |
| `<runner-guest>` `codex-special-runner` | 例外相容性、復原與高風險負載 | 僅設計意圖 `vm-special` |
| LXC 3000–3899 | 專用或共享 K3s agent 容量 | 舊預設路徑 |

上述動態 LXC 角色在實機部署已被 PR #249（`CODEX_CAPACITY_MODE=k3s-pod`）取代：在 `k3s-pod` 模式下，Controller 直接在專用 KVM K3s 工作 VM 建立受 Kueue 配額准入的短期隔離安全強化 Kubernetes Pod，不再按次複製 Proxmox LXC（3000–3899），亦不需在執行期持有 Proxmox API 權杖；動態 LXC 配接器（`capacity_mode=dynamic-lxc`）仍保留於顯式設定背後。

## 任務路徑與不變量

`REST/MCP 閘道/Web UI → Controller（BFF 與閘道為獨立行程）→ 模型路由 → Execution Broker → Capacity Manager / K3s Pod → task Job → codex-agentd → Codex 或內建工具迴圈 → 驗證 → 本機提交 → 持久化完成紀錄與容量釋放`。

- 受控分支推送與 PR（含 `--draft`）集中於 `internal/publication` 與僅限維運主機執行的 `cmd/codex-publish`（預設 dry-run，須顯式 `--confirm`）；Controller 常駐程式與 worker Pod 自身絕不自動推送分支或開啟 PR。
- 每次嘗試均使用隔離工作區與獨立 `CODEX_HOME`：`codex-agentd` 啟動時強制要求 `CODEX_HOME` 末級目錄等於 `CODEX_ATTEMPT_ID`。
- 在現行 D40 Controller（schema v26+）中，所有 `/v1` 路由皆已強制要求 Bearer 主體權杖認證、主體任務歸屬檢查與閘道 TLS/速率限制（詳見[當前狀態](CURRENT_STATE.md)）。
- `UNKNOWN` 僅能作為對帳狀態，絕不可作為重放變更的授權依據；主機防火牆與網路隔離持續作為縱深防禦（見[安全說明](security.md)）。
