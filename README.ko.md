[English](README.md) · [简体中文](README.zh-CN.md) · [繁體中文](README.zh-TW.md) · [日本語](README.ja.md) · **한국어**

# Agent Homelab

Agent Homelab은 헤드리스 코딩 에이전트를 격리된 워커에서 실행하기 위한 실험적인 셀프 호스팅 컨트롤 플레인입니다. 각 코딩 작업은 전용 KVM K3s VM 위의 수명이 짧은 Kubernetes Pod에서 실행되며(`CODEX_CAPACITY_MODE=k3s-pod` 및 Kueue 어드미션 스케줄링을 사용하여 기존 동적 Proxmox LXC 워커를 대체), 시도마다 범위를 좁게 제한한 프로토콜로 에이전트를 실행한 뒤 결과를 검증된 Git bundle로 회수하고 Pod를 삭제합니다. 스케줄링과 우선순위 결정은 Hermes Kanban이 맡고, 실행은 오직 Controller만 맡습니다.

> **상태:** 유지관리자 홈랩에서 실운영 중입니다(전용 KVM K3s 워커 VM의 `k3s-pod` + Kueue, Hermes 인증 TLS MCP 브리지, 읽기 전용 작업 콘솔, Prometheus/Grafana 커스터디 모니터링). 검증된 기능과 배포 경계는 [프로젝트 현황](#프로젝트-현황) 및 [docs/CURRENT_STATE.md](docs/CURRENT_STATE.md)를 참고하세요.

## 아키텍처

```mermaid
flowchart LR
    kanban["Hermes Kanban<br/>(스케줄링)"] -->|"TLS MCP"| gateway["MCP gateway"]
    gateway --> controller["Controller<br/>(실행)"]
    console["작업 콘솔<br/>(Cloudflare Access 뒤)"] --> bff["Task UI 백엔드<br/>(읽기 전용)"]
    bff --> controller
    controller -->|"Job + Kueue"| k3s["K3s 서버<br/>(KVM 워커 VM)"]
    k3s --> pod["단기 Worker Pod"]
    controller <-->|"worker 프로토콜"| pod
    gateway -->|"list_tasks (15s)"| bridge["homelab-kanban-bridge"]
    bridge -->|"동기화·D40 재시도"| kanban
    bridge -->|"HTML 알림"| telegram["Telegram"]
    custody["codex-custody + node_exporter"] -->|"스크랩(방화벽 제한)"| monitor["Prometheus + Grafana"]
```

실제 실행은 전용 KVM K3s 워커 VM(`CODEX_CAPACITY_MODE=k3s-pod`) 위에서 Kueue 스케줄링으로 처리되며, Proxmox 호스트는 이미지 갱신 및 헬스체크 운영 스크립트(`tools/ops/refresh-worker-image.sh`, `tools/ops/homelab-healthcheck.sh`)를 담당합니다. [프로젝트 현황](#프로젝트-현황)을 참고하세요.

## 프로젝트 현황

실운영 홈랩 환경에서 검증되어 동작 중인 항목:

- **Controller 및 K3s Pod 실행(`k3s-pod` + Kueue)**: 전용 KVM K3s 워커 VM의 단기 Kubernetes Pod에서 작업을 실행합니다(선택적 `gVisor` `RuntimeClass` 매니페스트 `deploy/k3s/runtimeclass-gvisor.yaml` 제공, 기본값 `runc`). `muse` 기본 턴 한도를 `32`로 상향했으며, 실행 중 Controller 재시작 복구, 프로세스 그룹 단위 취소(`cancel_task` -> `CANCELLED`), `base_ref` Git 옵션 주입 방지 검증(`workflowcontract.ValidateBaseRef` + `--end-of-options`, PR #283), 결정적 Git 의미 검증 실패의 `ErrResultInvalid` 확정 및 실시간 커스터디 예약 해제(PR #284), 완료 후 Pod/Job 자동 정리 및 이중 등급 모델 라우팅(`worker` -> `glm-5.3-flash`, `worker-strong` -> `muse-ember-1.1` / `muse-spark-1.3-contributor` / `gpt-6.3-astra`)을 지원합니다.
- **저장소 `WORKFLOW.md` 계약 및 읽기 전용 호스트 툴체인**: `CODEX_WORKFLOW_ALLOWLIST_FILE`을 기준으로 저장소의 `WORKFLOW.md` 계약을 강제 검증하고(MCP `dispatch_task`에서 `validation_command` 생략 가능), 워커 이미지 비대화 없이 호스트 읽기 전용 툴체인(`/opt/codex-toolchains`, `/v1/status` `toolchains` 노출)과 오프라인 `PUB_CACHE`/`FLUTTER_ROOT`를 연결합니다.
- **Hermes TLS MCP, Kanban 폐루프 및 Telegram 알림**: `hermes-gateway`가 비공개 인증 TLS(`https://<controller-guest>:8090/mcp`)를 통해 9개 실행 도구 허용 목록(읽기 전용 `list_tasks` 추가)으로 연결됩니다. `tools/ops/homelab-kanban-bridge.py`(`deploy/hermes/homelab-kanban-bridge.{service,timer}`, 15초 주기)가 종료 상태를 Hermes Kanban에 역동기화(`SUCCEEDED` -> `review`, `FAILED`/`CANCELLED` -> `blocked` 및 `tools/ops/hermes-failure-retry-card.py` 기반 D40 재시도 카드 생성, `UNKNOWN`은 자동 재시도 금지)하고 이스케이프된 HTML Telegram 알림을 전송합니다.
- **읽기 전용 작업 콘솔(`codex-task-ui-bff` + `ui/dist`)**: React 콘솔, `/ui/api/status`, 시도 diff, 게시된 PR 링크 및 읽기 전용 `RetryHandoffCard`(`UNKNOWN`에서는 숨김)를 제공하며 모든 쓰기 요청을 차단합니다(`403 read_only_mode`). PR #281에서 단일 `/diff` 요청, 종료 작업 SSE 차단, 키보드 내비게이션(`/` / `j` / `k` / `Esc`), 데스크톱 Sticky 2단 레이아웃, 파일 이동 칩·모두 펼치기/접기 및 `Permissions-Policy`/`COOP`/`Cache-Control` 헤더가 반영되었습니다.
- **운영자 커스터디, 게시 및 모니터링**: `cmd/codex-publish`(`--confirm --draft` PR 워크플로 및 SQLite `git_publications` 기록), `cmd/codex-custody`(JSON 할당량 조회, `flock` 정리, `--prom-out` Prometheus 메트릭), `tools/ops/`(`homelab-healthcheck.sh`, `refresh-worker-image.sh`, `sync-homelab-repos.sh`), `deploy/monitoring/`(경보 규칙 5개 및 Grafana 대시보드, TCP `9100` 방화벽은 모니터링 게스트만 허용).

이전 설계는 동결되어 참고용으로 남아 있습니다: Controller가 없는 워커 경로(`homelab-ops-mcp`, `homelab-run-agent`), 동적 Proxmox LXC 워커, 이전 Session 도구들. 프로젝트의 공식 현황, 설계 결정 및 남은 게이트는 [docs/CURRENT_STATE.md](docs/CURRENT_STATE.md)에 정리되어 있습니다.

## 요구 사항

소스를 빌드하고 테스트하는 데에는 홈랩 환경, 공급자 로그인, 자격 증명이 필요하지 않습니다:

- Go(`go.mod`는 1.25.0을 선언하며 CI는 1.27.5를 사용)
- Git, Bash 및 표준 Unix 유틸리티
- Python 3; 일부 계약 테스트에는 [`tests/requirements.txt`](tests/requirements.txt)의 `PyYAML`도 필요함
- OpenSSH `ssh-keygen`(로컬 테스트 픽스처에 사용)
- Node.js 22 및 npm(작업 콘솔용)

Linux 전용 동작은 Linux 환경에서 실행해야 합니다. 시스템 전체를 실행하려면 Proxmox VE 호스트, K3s 워커 VM, 빌드된 워커 이미지, 비공개 배포 설정이 필요합니다(Ansible 역할 및 수동 사전 조건은 [docs/deploy/README.ko.md](docs/deploy/README.ko.md) 및 [`deploy/ansible`](deploy/ansible) 참고).

## 빠른 시작

### 빌드 및 테스트

저장소 루트에서 머지 게이트를 실행합니다:

```sh
go build ./...
go vet ./...
go test ./... -count=1
git diff --check
bash scripts/check-public-hygiene.sh
```

Python 계약 테스트를 실행합니다(먼저 [`tests/requirements.txt`](tests/requirements.txt)를 설치하세요. 전체 실행에는 몇 분이 걸립니다):

```sh
go run ./cmd/contract-runner
```

`scripts/` 아래 내용을 변경했다면 `bash scripts/test-check-scripts.sh`도 함께 실행해야 합니다. 사전 요구 사항, 오프라인 모듈 캐시, 임시 디렉터리 설정은 [소스 부트스트랩 가이드](docs/development/bootstrap.md)에서 다룹니다.

### 작업 콘솔

```sh
npm --prefix ui ci --no-audit --no-fund
npm --prefix ui test -- --run
npm --prefix ui run build
npm --prefix ui run dev
```

개발 서버는 포트 4173에서 대기하며 `/ui/api`를 `127.0.0.1:8081`의 Task UI 백엔드로 프록시합니다. 백엔드의 Cloudflare Access 설정은 셀프 호스팅 UI 가이드의 [Cloudflare Access 모드](docs/integrations/self-hosted-ui.md#cloudflare-access-mode) 절을 참고하세요.

## 저장소 구조

| 경로 | 내용 |
| --- | --- |
| `cmd/controller`, `internal/api`, `internal/orchestrator` | Controller: 작업 API, 실행 상태, 관측 루프 |
| `internal/capacity`, `internal/executor` | 워커 용량 수명 주기 및 K3s + Kueue 기반 Kubernetes Job/Pod 실행 |
| `cmd/agentd`, `internal/workerprotocol`, `internal/workercontrol` | 워커 에이전트와 Controller-워커 프로토콜 |
| `cmd/mcp-gateway`, `internal/mcp` | 인증 TLS MCP 게이트웨이(작업 수준 9개 도구, 읽기 전용 `list_tasks` 포함) |
| `cmd/task-ui-bff`, `ui/` | 읽기 전용 Task UI 백엔드와 React 작업 콘솔 |
| `cmd/codex-publish`, `cmd/codex-custody` | 커스터디 검증 Git/Draft PR 게시 및 할당량·메트릭·정리 CLI |
| `cmd/responses-bridge` | 인증된 독립형 Responses API 브리지 |
| `cmd/homelab-ops-mcp`, `cmd/homelab-run-agent` | Controller 없는 동결된 워커 경로(보존) |
| `deploy/`, `deploy/k3s/`, `deploy/hermes/`, `deploy/monitoring/` | Ansible 역할, systemd 유닛, K3s/Kueue 및 선택적 `gVisor` `RuntimeClass` 매니페스트, Hermes 브리지 타이머, Prometheus 경보 및 Grafana 대시보드 |
| `tools/`, `tools/ops/`, `tests/` | 이미지 갱신, 미러 동기화, 헬스체크, `hermes-failure-retry-card.py`, `homelab-kanban-bridge.py`, 오프라인 프로비저닝 도구 및 Python 계약 테스트 |
| `docs/` | 아키텍처, 설계 기록, 런북 및 [프로젝트 보드](docs/CURRENT_STATE.md) |

`cmd/`, `deploy/`, `tools/`, `tests/`, `docs/` 아래의 구성 요소 README에 운영 참고 자료가 담겨 있습니다.

## 보안 모델

다음 규칙은 실운영 배포에서 검증되었으며 자동화로 강제됩니다:

- 에이전트 프롬프트가 아니라 플랫폼이 접근 범위를 제한합니다: 전용 KVM K3s 워커 VM 위의 일회용 단기 Pod, 시도별 자격 증명 및 격리, 작업 공간과 분리된 Go/임시 캐시, 배포 설정 기반 제한.
- 워커에는 Proxmox 자격 증명, 하이퍼바이저 SSH 키, 호스트 마운트, Docker 소켓을 제공해서는 안 됩니다. 실행과 관련해 Hermes는 TLS MCP 게이트웨이 자격 증명만 보유하며 Proxmox 토큰, Kubernetes 자격 증명, 워커 SSH 키는 갖지 않습니다.
- 결과를 알 수 없는 작업(`UNKNOWN`)은 다시 시도하지 않고 공식 기록을 다시 읽어 확정합니다(`--check-invariants`로 검증).
- TCP `9100`의 Prometheus `node_exporter` 메트릭은 `iptables`로 모니터링 호스트와 루프백에만 허용됩니다.
- 자격 증명과 실제 호스트 이름 또는 주소는 저장소에 커밋할 수 없습니다. 예시에는 `192.0.2.0/24`, `example.invalid` 같은 문서용 값을 사용합니다.

보안 취약점은 [SECURITY.md](SECURITY.md)에 안내된 대로 비공개로 제보해 주세요. 이 문서에는 커밋해서는 안 되는 항목 목록도 함께 정리되어 있습니다.

## 기여하기

시작하기 전에 [CONTRIBUTING.ko.md](CONTRIBUTING.ko.md)를 읽어 주세요. 모든 변경 사항은 위의 머지 게이트를 통과해야 하며, 모든 커밋에는 GitHub noreply 이메일 주소를 사용해야 합니다. [AGENTS.md](AGENTS.md)에는 유지관리자의 코딩 에이전트를 위한 지침이 정리되어 있습니다.

## 라이선스

선택에 따라 [Apache-2.0](LICENSE) 또는 [MIT](LICENSE-MIT) 라이선스 아래 이중 라이선스로 제공됩니다.
