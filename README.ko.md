[English](README.md) · [简体中文](README.zh-CN.md) · [繁體中文](README.zh-TW.md) · [日本語](README.ja.md) · **한국어**

# Agent Homelab

Agent Homelab은 헤드리스 코딩 에이전트를 Proxmox VE 호스트 한 대에서 실행하기 위한 실험적인 셀프 호스팅 컨트롤 플레인입니다. 각 코딩 작업은 수명이 짧은 전용 컨테이너에서 실행됩니다. Controller(컨트롤러)가 템플릿에서 워커를 복제하고, 시도마다 범위를 좁게 제한한 프로토콜로 그 안에서 에이전트를 실행한 뒤, 결과를 Git bundle로 회수하고 워커를 해제합니다. 스케줄링과 우선순위 결정은 Hermes Kanban이 맡고, 실행은 오직 Controller만 맡습니다.

> **상태: 개발 중입니다.** 바로 설치해 쓸 수 있는 형태가 아니며, 지원되는 릴리스도 없습니다. 현재 동작하는 부분은 [프로젝트 현황](#프로젝트-현황)을 참고하세요.

이 페이지는 영어 README를 번역한 것입니다. `cmd/`, `deploy/`, `tools/`, `tests/`, `docs/` 아래의 구성 요소 문서는 현재 [영어로만](README.md#repository-layout) 제공됩니다.

## 아키텍처

```mermaid
flowchart LR
    kanban["Hermes Kanban<br/>(스케줄링)"] -->|"작업"| gateway["MCP 게이트웨이"]
    gateway --> controller["Controller<br/>(실행)"]
    console["작업 콘솔<br/>(Cloudflare Access 뒤에 위치)"] --> bff["작업 UI 백엔드"]
    bff --> controller
    controller -->|"복제 / 해제"| proxmox["Proxmox VE"]
    controller -->|"Kubernetes Job"| k3s["K3s 서버"]
    proxmox --> worker["워커 컨테이너<br/>(K3s 에이전트)"]
    k3s --> worker
    controller <-->|"워커 프로토콜"| worker
```

목표 설계입니다. Hermes 연결은 아직 이루어지지 않았습니다([프로젝트 현황](#프로젝트-현황) 참고).

- **Hermes Kanban**은 해야 할 일, 그 우선순위와 기록을 관리합니다. MCP 게이트웨이를 통해 작업 단위로 Controller와 통신합니다. 카드의 시도 하나가 Controller 작업 하나에 대응하며, 카드는 Controller의 실행 상태를 그대로 반영합니다.
- **Controller**([`cmd/controller`](cmd/controller/))는 실행 상태를 관리합니다. 워커를 생성하고 해제하며, 실행을 시작하고 취소하고, 결과를 수집하는 일은 Controller만 할 수 있습니다. 브랜치를 푸시하거나 풀 리퀘스트를 열지는 않습니다.
- **워커**는 템플릿에서 복제되는, 수명이 짧은 Proxmox LXC 컨테이너입니다. 각 워커 안에서는 중첩된 K3s 에이전트가 실행되어 클러스터에 합류하고, Controller는 그 노드에서 시도마다 Kubernetes Job을 하나 시작합니다. 워커는 3000–3899, 템플릿은 3900–3902 범위의 VMID를 사용합니다.
- **워커 프로토콜**([`internal/workerprotocol`](internal/workerprotocol/))은 각 시도를 버전이 매겨진 실행 명세(저장소, 기준 커밋, 브랜치, 검증 명령)에 묶습니다. 제어 요청은 시도마다 따로 인증되며, 결과는 크기 제한이 있는 Git bundle로 반환되고 Controller가 이를 검증한 뒤 보관합니다.
- **작업 콘솔**([`ui/`](ui/))은 운영과 진단을 위한 UI로, 작업 UI 백엔드([`cmd/task-ui-bff`](cmd/task-ui-bff/))를 통해 제공됩니다. 지원되는 설계에서는 콘솔을 ID 인식 프록시(Cloudflare Access) 뒤에 둡니다. 백엔드는 기본적으로 루프백 주소에서만 수신하며, Access 모드에서는 Access 토큰을 직접 검증합니다.

스케줄링과 실행의 경계는 [소유자 결정](docs/design/controller-kanban-boundary-owner-decision-20261110.md)과 [카드-작업 매핑 설계](docs/design/hermes-controller-card-task-mapping.md)에 기록되어 있습니다. 자세한 내용과 이전 설계에서 대체된 문서 목록은 [docs/architecture.md](docs/architecture.md)를 참고하세요.

## 프로젝트 현황

현재 갖추어진 것:

- Controller, MCP 게이트웨이, 작업 UI 백엔드, 워커 에이전트, 작업 콘솔이 이 저장소에 구현되어 있으며 소스 테스트도 갖추고 있습니다.
- `main`에서 빌드한 버전이 유지 관리자의 홈랩에서 실행 중이며, 단계적으로 운영에 투입되고 있습니다.

아직 연결되지 않았거나 검증되지 않은 것:

- 현재 빌드에서 Controller가 작업을 엔드투엔드로 완료한 적은 아직 없습니다.
- Hermes Kanban은 아직 Controller에 연결되지 않았습니다.

이전 설계는 동결된 채 참고용으로 보존되어 있습니다. Controller를 거치지 않는 워커 경로(`homelab-ops-mcp`, `homelab-run-agent`)와 예전 Session 도구가 이에 해당합니다. 프로젝트의 공식 현황, 결정 사항, 아직 닫히지 않은 게이트는 [docs/CURRENT_STATE.md](docs/CURRENT_STATE.md)에 정리되어 있습니다.

## 요구 사항

소스를 빌드하고 테스트하는 데에는 홈랩, 모델 제공자 로그인, 자격 증명이 필요하지 않습니다.

- Go(`go.mod`는 1.25.0을 선언하며, CI는 1.27.5를 사용합니다)
- Git, Bash, 표준 Unix 유틸리티
- Python 3(일부 계약 테스트에는 [`tests/requirements.txt`](tests/requirements.txt)의 `PyYAML`도 필요합니다)
- OpenSSH `ssh-keygen`(로컬 테스트 픽스처에서 사용합니다)
- Node.js 22와 npm(작업 콘솔용)

Linux 전용 동작은 Linux에서 실행해 확인해야 합니다. 시스템 자체를 실행하려면 Proxmox VE 호스트, K3s 클러스터, 워커 템플릿, 비공개 배포 설정이 추가로 필요합니다. 이 저장소는 아직 이를 재현 가능한 방식으로 설치하는 방법을 제공하지 않습니다.

## 빠른 시작

### 빌드와 테스트

저장소 루트에서 병합 게이트를 실행합니다.

```sh
go build ./...
go vet ./...
go test ./... -count=1
git diff --check
bash scripts/check-public-hygiene.sh
```

Python 계약 테스트를 실행합니다([`tests/requirements.txt`](tests/requirements.txt)를 먼저 설치하세요. 전체 실행에는 몇 분이 걸립니다).

```sh
python3 -B scripts/run-python-contracts.py
```

`scripts/` 아래를 변경한 경우에는 `bash scripts/test-check-scripts.sh`도 실행합니다. 사전 요구 사항, 오프라인 모듈 캐시, 임시 디렉터리 설정은 [소스 부트스트랩 가이드](docs/development/bootstrap.md)에서 다룹니다.

### 작업 콘솔

```sh
npm --prefix ui ci --no-audit --no-fund
npm --prefix ui test -- --run
npm --prefix ui run build
npm --prefix ui run dev
```

개발 서버는 4173번 포트에서 수신하며, `/ui/api` 요청을 `127.0.0.1:8081`의 작업 UI 백엔드로 프록시합니다. 백엔드의 Cloudflare Access 설정은 셀프 호스팅 UI 가이드의 [Cloudflare Access 모드](docs/integrations/self-hosted-ui.md#cloudflare-access-mode) 절을 참고하세요.

## 저장소 구조

| 경로 | 내용 |
| --- | --- |
| `cmd/controller`, `internal/api`, `internal/orchestrator` | Controller: 작업 API, 실행 상태, 관찰 루프 |
| `internal/capacity`, `internal/executor` | Proxmox에서의 워커 생성과 K3s의 Kubernetes Job |
| `cmd/agentd`, `internal/workerprotocol`, `internal/workercontrol` | 워커 에이전트와 Controller–워커 간 프로토콜 |
| `cmd/mcp-gateway`, `internal/mcp` | MCP 게이트웨이(작업 단위 도구) |
| `cmd/task-ui-bff`, `ui/` | 작업 UI 백엔드와 React 기반 작업 콘솔 |
| `cmd/responses-bridge` | 인증을 거치는 독립형 Responses API 브리지 |
| `cmd/homelab-ops-mcp`, `cmd/homelab-run-agent` | 동결된, Controller를 거치지 않는 워커 경로(보존용) |
| `deploy/` | 서비스 유닛, K3s, Hermes, CI 러너 관련 자료 |
| `tools/`, `tests/` | 오프라인 프로비저닝 도구와 Python 계약 테스트 |
| `docs/` | 아키텍처, 설계 기록, 런북, [프로젝트 보드](docs/CURRENT_STATE.md) |

운영자용 참조 문서는 `cmd/`, `deploy/`, `tools/`, `tests/`, `docs/` 아래의 구성 요소별 README(영어)에 있습니다.

## 보안 모델

아래 내용은 설계 규칙이며, 실제 운영 중인 배포에서 이 규칙이 지켜지는지는 아직 검증되지 않았습니다.

- 에이전트가 접근할 수 있는 범위는 에이전트 프롬프트가 아니라 플랫폼이 제한합니다. 권한이 제한된 Proxmox 토큰과 리소스 풀, 고정된 워커 VMID 범위, 시도별 자격 증명과 격리, 배포 설정으로 정한 한도가 그것입니다.
- 워커에는 Proxmox 자격 증명, 하이퍼바이저 SSH 키, 호스트 마운트, Docker 소켓을 주어서는 안 됩니다. 실행과 관련해 Hermes가 가지는 것은 게이트웨이 자격 증명뿐이며, Proxmox 토큰, Kubernetes 자격 증명, 워커 SSH 키는 가지지 않습니다.
- 결과를 알 수 없는(`UNKNOWN`) 오퍼레이션은 기준이 되는 기록을 다시 읽어서 확정하며, 같은 오퍼레이션을 반복해서 해결하는 일은 절대 없습니다.
- 자격 증명과 실제 호스트 이름이나 주소는 저장소에 절대 포함하지 않습니다. 예시에는 `192.0.2.0/24`, `example.invalid` 같은 문서용 값을 사용합니다.

보안 취약점은 [SECURITY.md](SECURITY.md)에 안내된 대로 비공개로 보고하세요. 이 파일에는 절대 커밋해서는 안 되는 항목도 정리되어 있습니다.

## 기여하기

시작하기 전에 [CONTRIBUTING.md](CONTRIBUTING.md)를 읽어 주세요. 모든 변경은 위의 병합 게이트를 통과해야 하며, 모든 커밋에는 GitHub noreply 이메일 주소를 사용해야 합니다. [AGENTS.md](AGENTS.md)는 유지 관리자의 코딩 에이전트가 따르는 지침 파일입니다.

## 라이선스

[Apache-2.0](LICENSE) 또는 [MIT](LICENSE-MIT) 듀얼 라이선스로 제공되며, 둘 중 하나를 선택할 수 있습니다.
