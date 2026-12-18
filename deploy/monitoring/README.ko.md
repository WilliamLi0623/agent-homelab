[English](README.md) · [简体中文](README.zh-CN.md) · [繁體中文](README.zh-TW.md) · [日本語](README.ja.md) · **한국어**

# Controller 및 커스터디 관측성(`deploy/monitoring`)

Controller 게스트의 `/v1` HTTP 경로를 직접 열지 않고 Prometheus, Alertmanager, Grafana로 모니터링하기 위한 구성 파일입니다.

1. **Controller 게스트**: `prometheus-node-exporter`를 사설 대역(`192.0.2.10:9100`, 방화벽으로 모니터링 게스트 `192.0.2.20` 및 루프백만 허용)에만 바인딩하고 `--collector.textfile.directory=/var/lib/prometheus/node-exporter` 옵션으로 실행합니다.
2. **메트릭 생성**: `codex-custody-check.timer`를 통해 `codex-custody --check-invariants --max-usage-pct 80 --prom-out /var/lib/prometheus/node-exporter/codex_homelab.prom`을 주기적으로 실행합니다.
3. **Prometheus 서버**: `codex-controller` 스크랩 작업(`targets: ['192.0.2.10:9100']`)을 추가하고, `rule_files`에 `prometheus-alerts.yml`, `alerting.alertmanagers`에 `127.0.0.1:9093`을 지정합니다.
4. **Alertmanager**: `prometheus-alertmanager`(`127.0.0.1:9093` 바인딩)를 설치하고 [`alertmanager.example.yml`](alertmanager.example.yml)을 바탕으로 Git 외부의 `bot_token_file`(권한 `0640`)과 Telegram 숫자 `chat_id`를 설정합니다.
5. **Grafana**: `codex-homelab-dashboard.json`을 프로비저닝된 Grafana 대시보드 디렉터리에 복사합니다(기본 Prometheus 데이터 소스를 사용).
