[English](CONTRIBUTING.md) · [简体中文](CONTRIBUTING.zh-CN.md) · **繁體中文** · [日本語](CONTRIBUTING.ja.md) · [한국어](CONTRIBUTING.ko.md)

# 參與貢獻

Agent Homelab 是一個實驗性的單一維護者專案。歡迎提出 Issue 與 Pull Request，但不提供支援承諾，維護者將視時間安排進行審查。動手前請先閱讀[專案總覽](README.zh-TW.md)與[安全性政策](SECURITY.md)。在選定的架構設計中，Hermes Kanban 負責排程；歷史保留的早期 Controller 程式碼、服務單元與引導腳本僅供歸檔參考，不應用於全新安裝。

不需要 homelab 環境、服務商登入、個人 CLI 設定檔或部署包裝腳本，即可建置並測試原始碼。[原始碼引導指南](docs/development/bootstrap.md)列出了前置需求。原始碼測試通過並不代表已驗證實機強制執行、受認證工具使用、帳號隔離或安裝就緒度。

## 從 Fork 參與貢獻

1. Fork 本儲存庫並從 `main` 建立主題分支。
2. 涉及行為變更時，請先新增失敗的回歸測試，再撰寫修正。僅對您修改的 Go 檔案執行 `gofmt`。
3. 於儲存庫根目錄執行合併門禁檢查：

   ```sh
   go build ./...
   go vet ./...
   go test ./... -count=1
   git diff --check
   bash scripts/check-public-hygiene.sh
   python3 -m venv .venv && .venv/bin/pip install --require-hashes -r tests/requirements.txt
   go run ./cmd/contract-runner -python .venv/bin/python
   ```

   契約測試需要固定於 `tests/requirements.txt` 的套件，CI 以相同方式安裝（詳見 [docs/ci.md](docs/ci.md)）。

   UI 變更也需執行 `npm --prefix ui ci --no-audit --no-fund`、`npm --prefix ui test -- --run` 與 `npm --prefix ui run build`。`scripts/` 底下的變更還需執行 `bash scripts/test-check-scripts.sh`。僅限 Linux 的行為需在 Linux 環境執行。

   本機常見注意事項：`internal/sessionruntime` 測試需要 `PATH` 中有 OpenSSH `ssh-keygen`。部分測試會在暫存目錄建立路徑長度上限約 100 位元組的 Unix socket，因此請使用不含空格的簡短 `TMPDIR`（例如 `TMPDIR=/tmp/ah`，權限 `0755`）並以 `umask 022` 執行。出現 `AF_UNIX path too long` 或找不到 `ssh-keygen` 屬於環境問題而非產品錯誤。
4. 向 `main` 開啟 Pull Request，說明變更內容、執行的指令及完整結果（包含跳過與失敗項目）。每個 Pull Request 請維持單一主題。

CI 執行於 GitHub 代管執行器。對於來自 Fork 的 Pull Request，維護者必須先檢視 diff 並核准後才會啟動工作流程；在未獲核准前，涉及 `.github/`、`scripts/`、測試或建置輸入的 PR 顯示擱置狀態屬於正常現象。

純文件修改不需新增測試，但請檢查準確性、相對連結、預留位置及所提及的指令是否存在。

## 提交要求

CI 會檢查 Pull Request 中每筆提交的作者與提交者電子郵件位址（`scripts/check-commit-identity.sh`）。因此提交必須使用 GitHub noreply 位址（於 Settings > Emails 開啟 "Keep my email addresses private" 後顯示），格式如下（代入您的數字 ID 與登入帳號）：

```sh
git config user.email "12345678+your-login@users.noreply.github.com"
```

同一檢查也會拒絕提交訊息內出現任何其他電子郵件位址，因此請勿在 `Signed-off-by` 或 `Co-authored-by` 尾註中加入個人信箱。若需修正分支上的既有提交，請改用 noreply 位址 amend 或 rebase 後強制推送您的 Fork 分支。

歡迎（但不強制外部貢獻者）使用簽署提交，亦不要求 DCO 簽章。開啟 Pull Request 即表示您同意您的貢獻依據 [Apache License, Version 2.0](LICENSE) 與 [MIT License](LICENSE-MIT) 雙重授權，且不附帶額外條款或條件。

## 憑證與私有資料

本機合成測試不需要正式環境或模型憑證。請統一使用 `example.invalid`、`192.0.2.0/24`、`<user>`、`<home>` 與 `<repo-root>` 等文件保留值。嚴禁將真實拓樸、憑證路徑、帳號電子郵件、權杖或裝置碼寫入原始碼、日誌、提交訊息及 Pull Request 內容。若懷疑發生洩漏，請依 [SECURITY.md](SECURITY.md) 所述僅以位置與類別私下回報。

## 維護者與代理程式工作流程

維護者與多個 AI 程式開發代理程式協作開發本專案。[AGENTS.md](AGENTS.md) 為其工作規範，[專案狀態板](docs/CURRENT_STATE.md)記載維護者的最新狀態、決策與待決門檻。外部貢獻者提交 Pull Request 並不需使用這些流程，它們只是說明為何部分文件呈現內部紀錄風格。

該工作流程中的角色分工如下：

| 角色 | 職責 |
| --- | --- |
| Implementer | 在獨立 worktree 中負責單一指派範圍，採單一寫入者邊界；實作、驗證並回傳確切候選提交。 |
| Orchestrator | 指派互不重疊的修改面、解決相依性、驗證交接並維護狀態板。 |
| Independent reviewer | 唯讀審查他人建立的不可變 SHA 或範圍，在不編輯候選程式碼的前提下紀錄審查意見。 |
| Verifier / runtime operator | 於明確授權的環境中，將測試或安裝證據連結至經審查的原始碼與產物雜湊。 |
| Owner | 決定架構、憑證與權限；保留最終合併、發佈及實機操作門檻。 |

候選版本在審查前先行凍結：審查需載明完整基準與提交 SHA、範圍、變更檔案、指令、結束碼、環境與已知缺口。候選若有任何變動須重新審查。審查者不得編輯主目錄樹，會寫入檔案的測試須於獨立暫存副本中執行。P0/P1 問題、違反不變量及強制門檻失敗均會阻擋整合；無法取得的證據保持待定。交接、審查與驗證格式見 [AGENTS.md](AGENTS.md)。維護者提交另使用部署設定的簽署工具與 noreply 身分，詳見[提交簽署指南](docs/development/git-signing.md)。

通過原始碼檢查或取得審查核准均不賦予發佈或部署授權；各自獨立的證據與擁有者門檻載於[發佈檢查清單](docs/release-checklist.md)。
