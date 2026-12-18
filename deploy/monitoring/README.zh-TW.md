[English](README.md) · [简体中文](README.zh-CN.md) · **繁體中文** · [日本語](README.ja.md) · [한국어](README.ko.md)

# Controller 與託管可觀測性（`deploy/monitoring`）

用於在不對外部開放 Controller `/v1` HTTP 介面的前提下，對 Controller 節點進行 Prometheus、Alertmanager 與 Grafana 監控的設定檔：

1. **Controller 節點**：執行 `prometheus-node-exporter`，僅綁定私有網段位址（例如 `192.0.2.10:9100`，並以防火牆限制僅允許監控節點 `192.0.2.20` 與本機迴路存取），搭配 `--collector.textfile.directory=/var/lib/prometheus/node-exporter`。
2. **指標匯出**：透過 `codex-custody-check.timer` 定期執行 `codex-custody --check-invariants --max-usage-pct 80 --prom-out /var/lib/prometheus/node-exporter/codex_homelab.prom`。
3. **Prometheus 伺服器**：加入 `codex-controller` 抓取工作（`targets: ['192.0.2.10:9100']`），於 `rule_files` 載入 `prometheus-alerts.yml`，並將 `alerting.alertmanagers` 指向 `127.0.0.1:9093`。
4. **Alertmanager**：安裝 `prometheus-alertmanager`（綁定 `127.0.0.1:9093`），參考 [`alertmanager.example.yml`](alertmanager.example.yml) 設定 `bot_token_file`（權限 `0640`，置於版本庫外）與您的 Telegram 數字 `chat_id`。
5. **Grafana**：將 `codex-homelab-dashboard.json` 複製至已設定的 Grafana 儀表板佈建目錄（使用預設的 Prometheus 資料來源）。
