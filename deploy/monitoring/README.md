**English** · [简体中文](README.zh-CN.md) · [繁體中文](README.zh-TW.md) · [日本語](README.ja.md) · [한국어](README.ko.md)

# Controller & Custody Observability (`deploy/monitoring`)

Prometheus, Alertmanager, and Grafana artifacts for monitoring the Controller guest without opening direct `/v1` HTTP routes on the Controller itself:

1. **Controller guest**: run `prometheus-node-exporter` bound only to the private segment (`192.0.2.10:9100`, firewalled to allow only the monitoring guest `192.0.2.20` and loopback) with `--collector.textfile.directory=/var/lib/prometheus/node-exporter`.
2. **Metrics emitter**: `codex-custody --check-invariants --max-usage-pct 80 --prom-out /var/lib/prometheus/node-exporter/codex_homelab.prom` via `codex-custody-check.timer`.
3. **Prometheus server**: add a `codex-controller` scrape job (`targets: ['192.0.2.10:9100']`), include `prometheus-alerts.yml` under `rule_files`, and point `alerting.alertmanagers` at `127.0.0.1:9093`.
4. **Alertmanager**: install `prometheus-alertmanager` (bound to `127.0.0.1:9093`) and start from [`alertmanager.example.yml`](alertmanager.example.yml) with `bot_token_file` (`0640`, outside Git) and your Telegram numeric `chat_id`.
5. **Grafana**: copy `codex-homelab-dashboard.json` into your provisioned Grafana dashboard folder (uses the default Prometheus datasource).
