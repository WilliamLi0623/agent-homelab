[English](README.md) · [简体中文](README.zh-CN.md) · [繁體中文](README.zh-TW.md) · **日本語** · [한국어](README.ko.md)

# Controller とカストディの可観測性（`deploy/monitoring`）

Controller 上の `/v1` HTTP ルートを直接公開せずに、Prometheus・Alertmanager・Grafana で Controller ゲストを監視するための成果物です。

1. **Controller ゲスト**：`prometheus-node-exporter` をプライベートセグメントのみ（`192.0.2.10:9100`、ファイアウォールで監視ゲスト `192.0.2.20` とループバックのみ許可）で起動し、`--collector.textfile.directory=/var/lib/prometheus/node-exporter` を指定します。
2. **メトリクス出力**：`codex-custody-check.timer` から `codex-custody --check-invariants --max-usage-pct 80 --prom-out /var/lib/prometheus/node-exporter/codex_homelab.prom` を実行します。
3. **Prometheus サーバー**：`codex-controller` スクレイプジョブ（`targets: ['192.0.2.10:9100']`）を追加し、`rule_files` に `prometheus-alerts.yml`、`alerting.alertmanagers` に `127.0.0.1:9093` を設定します。
4. **Alertmanager**：`prometheus-alertmanager`（`127.0.0.1:9093` バインド）を導入し、[`alertmanager.example.yml`](alertmanager.example.yml) をひな形に `bot_token_file`（権限 `0640`、Git 外管理）と Telegram の数値 `chat_id` を設定します。
5. **Grafana**：`codex-homelab-dashboard.json` をプロビジョニング済みの Grafana ダッシュボードディレクトリへ配置します（既定の Prometheus データソースを参照）。
