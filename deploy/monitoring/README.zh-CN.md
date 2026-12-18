[English](README.md) · **简体中文** · [繁體中文](README.zh-TW.md) · [日本語](README.ja.md) · [한국어](README.ko.md)

# Controller 与托管可观测性（`deploy/monitoring`）

用于在无需向外部开放 Controller `/v1` HTTP 接口的前提下，对 Controller 节点进行 Prometheus、Alertmanager 与 Grafana 监控的配置文件：

1. **Controller 节点**：运行 `prometheus-node-exporter`，仅监听内网私有地址（例如 `192.0.2.10:9100`，通过防火墙仅放行监控节点 `192.0.2.20` 与本机回环），并启用 `--collector.textfile.directory=/var/lib/prometheus/node-exporter`。
2. **指标导出**：通过 `codex-custody-check.timer` 定期执行 `codex-custody --check-invariants --max-usage-pct 80 --prom-out /var/lib/prometheus/node-exporter/codex_homelab.prom`。
3. **Prometheus 服务端**：新增 `codex-controller` 抓取任务（`targets: ['192.0.2.10:9100']`），在 `rule_files` 中引入 `prometheus-alerts.yml`，并在 `alerting.alertmanagers` 中指向 `127.0.0.1:9093`。
4. **Alertmanager**：安装 `prometheus-alertmanager`（绑定 `127.0.0.1:9093`），以 [`alertmanager.example.yml`](alertmanager.example.yml) 为模板配置 `bot_token_file`（权限 `0640`，置于仓库外）与 Telegram 数字 `chat_id`。
5. **Grafana**：将 `codex-homelab-dashboard.json` 放入 Grafana 自动置备的看板目录（默认使用主 Prometheus 数据源）。
