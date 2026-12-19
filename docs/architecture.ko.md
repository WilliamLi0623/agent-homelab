[English](architecture.md) · [简体中文](architecture.zh-CN.md) · [繁體中文](architecture.zh-TW.md) · [日本語](architecture.ja.md) · **한국어**

# 아키텍처

## D40 방향성(실운영 기준선)

Hermes Kanban이 스케줄링, 카드 우선순위, 제어를 담당합니다(`<hermes-guest>`의 `hermes-gateway`). Controller(`<controller-guest>`)가 실행 권한을 단독으로 보유하며 작업 시작·취소, 진행 관측, 검증된 Git bundle 커스터디 회수를 처리합니다. Hermes는 인증된 비공개 TLS MCP 게이트웨이(`https://<controller-guest>:8090/mcp`, 읽기 전용 `list_tasks` 포함 9개 도구 허용 목록)를 통해 작업 수준으로 Controller에 접근하며, `homelab-kanban-bridge`(`tools/ops/homelab-kanban-bridge.py`, `deploy/hermes/homelab-kanban-bridge.{service,timer}`, 15초 주기)가 종료 상태를 Kanban에 역동기화(`SUCCEEDED` -> `review`, `FAILED`/`CANCELLED` -> `blocked` 및 `tools/ops/hermes-failure-retry-card.py` 기반 D40 재시도 카드 생성, `UNKNOWN` 자동 재시도 금지)하고 이스케이프된 HTML Telegram 알림을 전송합니다. 읽기 전용 작업 UI(`codex-task-ui-bff` + Cloudflare Access 뒤의 React SPA)는 상태, 단일 `/diff` 조회, 게시된 PR 링크, 키보드 내비게이션, `RetryHandoffCard`(`UNKNOWN` 숨김), 강화된 보안 헤더를 제공합니다(PR #281). 실운영 워커는 `CODEX_CAPACITY_MODE=k3s-pod` 모드에서 전용 KVM K3s 워커 VM 위의 Kueue 어드미션이 적용된 단기 격리 Kubernetes Pod(선택적 `gVisor` `RuntimeClass` 매니페스트 `deploy/k3s/runtimeclass-gvisor.yaml`, 기본값 `runc`)로 실행됩니다. 결정적 Git 의미 검증 실패는 `ErrResultInvalid`로 확정해 커스터디 예약을 해제하며(PR #284), `WORKFLOW.md`는 `ValidateBaseRef`와 `--end-of-options`로 옵션 주입을 차단하고(PR #283), `muse` 기본 턴 한도 `32`, 오프라인 `PUB_CACHE`/`FLUTTER_ROOT` 및 `fixed_ember`/`fixed_spark`/`gpt-6.3-astra` 이중 등급 라우팅을 지원합니다. 운영자 CLI(`cmd/codex-publish`, `cmd/codex-custody`)와 `tools/ops/sync-homelab-repos.sh`가 제어된 브랜치 / Draft PR 게시, 미러·이미지 동기화, 할당량·불변식·Prometheus textfile 내보내기를 맡고 Prometheus + Alertmanager + Grafana(`deploy/monitoring`)가 이를 수집·경보합니다. 자세한 내용은 [현재 상태](CURRENT_STATE.md), [D40 결정](design/controller-kanban-boundary-owner-decision-20261110.md), [매핑 초안](design/hermes-controller-card-task-mapping.md)을 참고하세요.

## 대체된 기존 문서

아래 문서는 초기 Controller / Session 배포 또는 과거 보안 상태를 설명한 것으로 참고용으로만 보존됩니다. 각 문서 상단에 상태 배너가 있으며 신규 구축 안내서가 아닙니다.

- [배포](deployment.md), [운영](operations.md), [복구](recovery.md) 가이드, [보안 스냅샷](security.md), [위협 모델](threat-model.md)
- [ChatGPT MCP 앱 통합](integrations/chatgpt-mcp-app.md), [Hermes 통합의 과거 메모 절](integrations/hermes.md#superseded-hermes-to-controller-integration-notes), 및 [Cloudflare Access 모드](integrations/self-hosted-ui.md#cloudflare-access-mode)를 제외한 [셀프 호스팅 작업 UI](integrations/self-hosted-ui.md) 내용

보존된 산출물에는 Session UI(`cmd/codex-session-ui`), Session 아티팩트 설치기(`cmd/codex-artifact-install`), `deploy/systemd` 유닛, `deploy/bootstrap` 스크립트가 포함됩니다.

## 동결된 D38 워커 경로

2026-10-12/13 D38 결정의 역할 분담은 현재 D40 실행 경로로 대체되었으며, D38 워커 경로와 W12는 동결·보존되었습니다. Ops MCP, 네이티브 실행 에이전트, 오프라인 채점기는 소스 구현이 있고 Hermes 설정도 템플릿 형태로 존재하지만, 그 존재 자체가 실운영 강제나 종단 간 실행을 증명하지는 않습니다(현재 상태는 [한국어 README](../README.ko.md) 및 [현재 상태](CURRENT_STATE.md) 참고).

| 책임 | 소유자 | 경계 |
| --- | --- | --- |
| 스케줄링 | Hermes Kanban(planner, scheduler/runner, `vm101-runner` 프로필) | 카드 분해·우선순위화, 하네스/워커 프로필 선택, 생성·재사용·해제 결정. 일상 스케줄링은 GLM 5.3 Flash, 계획·예외 처리는 Claude planner 프로필. |
| 실행 | `homelab-ops-mcp` 도구 및 강제 명령 `homelab-run-agent` | MCP 도구가 워커 작업을 제공하고 강제 명령 러너가 실행·취소·수집을 담당. VMID 3000–3899 및 특수 러너 VM101 사용. |
| 경계 강제 | 플랫폼 경계 | `codex-workers` Proxmox 풀과 제한된 토큰, 태그 검사, SSH 강제 명령, 시도별 격리 및 배포 상한이 프롬프트와 무관하게 동작을 제한하며, Hermes는 Proxmox나 K3s를 직접 호출하지 않음. |

동결된 D38 경로에서 `UNKNOWN`은 원래 작업의 영수증과 플랫폼 공식 기록(및 필수 게스트·커스터디 관측)으로만 정산하며, 태그 일치만으로 대체하거나 불확실한 변경을 재전송해서는 안 됩니다([생명주기 계약](../cmd/homelab-ops-mcp/README.md#lxc-lifecycle-contract-w4a-source-and-fakes), [P3 통합 계약](../cmd/homelab-ops-mcp/README.md#p3-integration-and-production-custody-x5), [Hermes 템플릿 가이드](../deploy/hermes/README.md) 참고). [오프라인 사전 점검](provisioning/prerequisites.md), [오프라인 채점기](evals/noncontroller-scheduler/SCORING.md), [복구 계약](runbooks/noncontroller-recovery.md), CI [신뢰된 러너 게이트](ci-runner-hardening.md) 및 [리셋/이그레스 통제](runbooks/runner-reset-egress.md)도 함께 보존됩니다.

## 과거 V3 아키텍처 스냅샷

> **상태: 과거 V3 스냅샷.** 현행 기준은 위의 D40 방향성을 참고하세요.
> Controller와 agentd는 기본적으로 시작을 거부하며, 명시적 브레이크글래스 설정은 [동결 감사 처분](migration/frozen-audit-disposition-2026-10-14.md#legacy-go-executable-guard-n02)에 정리되어 있습니다.

과거 V3 설계는 동적 Proxmox LXC(3000–3899)를 사용했으나, 실운영 환경은 PR #249(`CODEX_CAPACITY_MODE=k3s-pod`)를 통해 전용 KVM K3s 워커 VM 위의 Kueue 기반 단기 격리 Pod로 전환되어 동적 LXC 복제와 실행 시점 Proxmox 토큰이 불필요해졌습니다(`capacity_mode=dynamic-lxc`는 명시적 설정 뒤에만 보존됨).

## 작업 경로·인증 경계·불변식

`REST / MCP 게이트웨이 / Web UI → Controller → 모델 라우트 → Execution Broker → Capacity Manager / K3s Pod → task Job → codex-agentd → 검증 → 로컬 커밋 → 영구 완료 기록 및 용량 해제`.

- 제어된 브랜치 푸시 및 PR 생성(`--draft` 포함)은 `internal/publication`과 운영자 전용 호스트 바이너리 `cmd/codex-publish`(기본 dry-run, `--confirm` 필수)에만 존재하며, Controller나 워커 Pod는 자동으로 푸시하지 않습니다.
- 모든 시도는 격리된 작업 공간과 독립 `CODEX_HOME`(마지막 디렉터리 이름이 `CODEX_ATTEMPT_ID`와 일치해야 시작)을 사용합니다.
- 현행 D40 Controller(스키마 v26+)의 모든 `/v1` 경로는 Bearer 주체 토큰 인증, 주체별 작업 소유권 검증, 게이트웨이 TLS/속도 제한을 강제합니다([현재 상태](CURRENT_STATE.md), 호스트 방화벽 심층 방어는 [보안 상세](security.md) 참고).
- `UNKNOWN`은 대조 정산 상태이지 변경 재시도 허가가 아닙니다.
