# Controller & Custody Observability (`deploy/monitoring`)

Prometheus and Grafana artifacts for monitoring the Controller guest without opening direct `/v1` HTTP routes on the Controller itself:

1. **Controller guest**: run `prometheus-node-exporter` bound only to the private segment (`192.0.2.10:9100`, firewalled to allow only the monitoring guest `192.0.2.20`) with `--collector.textfile.directory=/var/lib/prometheus/node-exporter`.
2. **Metrics emitter**: `codex-custody --check-invariants --max-usage-pct 80 --prom-out /var/lib/prometheus/node-exporter/codex_homelab.prom` via `codex-custody-check.timer`.
3. **Prometheus server**: add a `codex-controller` scrape job (`targets: ['192.0.2.10:9100']`) and include `prometheus-alerts.yml` under `rule_files`.
4. **Grafana**: copy `codex-homelab-dashboard.json` into your provisioned Grafana dashboard folder (uses the default Prometheus datasource).
