[English](README.md) · [简体中文](README.zh-CN.md) · [繁體中文](README.zh-TW.md) · [日本語](README.ja.md) · **한국어**

# Ansible로 agent-homelab 배포하기

자체 Proxmox VE 호스트에서 agent-homelab을 실행하려는 사용자를 위한 시작 문서입니다. 플레이북은 [`deploy/ansible`](../../deploy/ansible)에 있습니다.

> **실운영 기준선 업데이트(2026-12-19):** 유지관리자 홈랩은 현재 전용 KVM K3s 워커 VM 위의 `k3s-pod` + Kueue(선택적 `gVisor` `RuntimeClass` 매니페스트 `deploy/k3s/runtimeclass-gvisor.yaml` 포함, 기본값 `runc`), Hermes의 인증된 TLS MCP 브리지(읽기 전용 `list_tasks` 포함 9개 도구), `ui/dist`를 제공하는 읽기 전용 `codex-task-ui-bff` 콘솔(PR #281 UX·헤더 강화), 동기화된 `deploy/ansible/roles/controller` 변수(`CODEX_CONTROLLER_STRONG_WORKER_MODEL`, `KUBERNETES_TOOLCHAIN_HOST_PATH`/`PATHS`, `KUBERNETES_RUNTIME_CLASS_NAME`, `CODEX_WORKFLOW_ALLOWLIST_FILE`), 통합 배포된 `cmd/codex-publish` / `cmd/codex-custody` 운영 CLI(`homelab_install_ops_clis`, `homelab_custody_check_enabled`, `homelab_custody_prom_out`), `tools/ops/sync-homelab-repos.sh`(`--mirrors-only` 및 전체 워커 이미지 갱신), Hermes Kanban ↔ Controller + Telegram 폐루프(`tools/ops/hermes-failure-retry-card.py`, `tools/ops/homelab-kanban-bridge.py`, `deploy/hermes/homelab-kanban-bridge.{service,timer}`), 그리고 `node_exporter` + Alertmanager + Grafana 모니터링([`deploy/monitoring`](../../deploy/monitoring/README.ko.md), [`tools/ops`](../../tools/ops/homelab-healthcheck.sh))을 실행 중입니다. 실운영 기록은 [`docs/CURRENT_STATE.md`](../CURRENT_STATE.md)를 참고하세요.

> **상태(2026-12-13): 시작하기 전에 반드시 읽어 보세요.**
>
> 2026-12-13에 신규 중첩 Proxmox VE 9.3.1 환경에서 전체 절차를 검증하며 13개 결함과 7개 수동 사전 단계를 보완했으며, 현재 버전은 정적 보안 정책 및 123개 주입 결함 계약 테스트로 검증됩니다. Session 런타임과 Hermes 스케줄러는 이 기본 플레이북 범위에 포함되지 않습니다.

## 보장 사항: 임의 편입 금지, 삭제 금지

이 플레이북들은 Proxmox 호스트에서 `root`로 실행되므로 기존 게스트를 손상시키지 않도록 설계되었습니다.

- **소유권 표식(Ownership marker)**: 플레이북이 생성한 게스트에는 Proxmox 태그(`homelab-managed`, `homelab-<component>`), 설명 표식, 게스트 내부 `/etc/homelab-managed` 파일이 기록되며 이후 변경 시 태그와 파일이 모두 일치해야 합니다(중지된 게스트는 읽기 전용 `debugfs -c`로 확인).
- **모든 변경 전 신원 확인(우회 불가)**: 게스트는 인벤토리에 정적으로 등록되지 않습니다. 매 실행마다 `always` 태그의 신원 확인 플레이가 무작위 nonce 기반 임시 그룹 `verified_<component>_<nonce>`를 기록하며, 확인을 통과하지 않으면 대상이 `all:!all`이 되고 `homelab_guest_proof`가 누락되어 즉시 실패합니다.
- **암묵적 편입 및 삭제 금지**: `homelab_adopt_vmids`에 명시되지 않은 게스트는 건드리지 않으며, 어떤 역할도 게스트·디스크·볼륨·DB·백업·Proxmox 계정/토큰/역할/ACL을 삭제하지 않습니다(워커 템플릿 생성 시 호스트 SSH 키 초기화만 예외). `tests/provisioning/ansible_policy.py`가 파괴적 명령, TLS 검증 해제, SSH 호스트 키 검사 우회 등을 정적으로 차단합니다.
- **기존 Proxmox 접근 제어 덮어쓰기 금지**: 풀·역할·사용자·토큰은 없을 때만 생성하고 재실행 시 토큰을 회전하지 않으며, 비가역 작업에는 정확한 VMID(및 이미지 다이제스트) 확인 변수를 요구합니다.

## 구성 요소 및 사전 요구 사항

- **Controller 게스트(비특권 LXC)**: `codex-controller-v3`(`:18080`), `codex-mcp-gateway`(`:8090`), `codex-task-ui-bff`(`:8081` / `:8080`) 및 SQLite / Git custody를 실행하며, `/usr/local/libexec/codex-homelab/<tree>/` 아래 빌드 트리 단위로 업그레이드 및 롤백합니다.
- **K3s + Kueue / 워커 실행**: `k3s-pod` 모드에서는 전용 KVM K3s 워커 VM 위의 Kueue 기반 단기 격리 Pod로 실행되므로 실행 시 동적 LXC 복제가 필요하지 않습니다(기존 동적 LXC 템플릿 3900–3902 / 클론 3000–3899 경로도 보존됨).
- **사전 준비**: Proxmox VE 9.x, `rootdir,images`를 허용하는 디렉터리 스토리지(최소 100 GB 여유 권장), 단일 브리지(`vmbr0`), 제어 노드(Linux, Python >= 3.12, `git`, 호스트 키가 고정된 root SSH, 빌드용 Go 1.27.5·Node.js 22·`bwrap`·`gpg`/`gpgv`·`xz`·`taskset`), Ansible용 Proxmox 관리자 토큰(`ansible@pve`) 및 모델 엔드포인트.

### Proxmox VE 호스트 1회 수동 준비

1. 필요 시 무구독 APT 저장소로 전환합니다.
2. `rootdir,images`를 허용하는 디렉터리 스토리지를 설정합니다(`pvesm set local ...` 또는 `pvesm add dir homelab-disks ...`).
3. DHCP/NAT이 구성된 브리지를 준비합니다.
4. `pveam update && pveam download local ubuntu-24.04-standard_24.04-2_amd64.tar.zst`로 컨테이너 템플릿을 받습니다.
5. `ansible@pve` 토큰을 발급해 `vault.yml`에 저장하고 제어 노드의 `known_hosts`에 Proxmox SSH 호스트 키를 등록합니다.
6. `homelab_pve_ca_file` / `homelab_pve_ca_fetch: true`로 검증된 SSH를 통해 `/etc/pve/pve-root-ca.pem`을 가져온 뒤 `homelab_pve_ca_sha256`를 고정합니다.

## 최초 단계별 배포(`deploy/ansible`에서 실행)

모든 명령에는 `-i inventory/<site>/hosts.yml`과 `--ask-vault-pass`(또는 `--vault-password-file <file>`)를 지정합니다.

1. **제어 노드 준비**: `make venv && make collections`(모두 sha256 검증).
2. **인벤토리 작성**: `inventory/example`을 `inventory/<site>`로 복사해 실제 값을 채우고 `vault.yml`을 `ansible-vault encrypt`로 암호화합니다.
3. **Proxmox 사전 설정**: `ansible-playbook proxmox.yml -e homelab_pve_prereqs_mode=apply -e homelab_pve_create_controller_token=true`.
4. **상시 게스트 생성**: `ansible-playbook guests.yml -e homelab_pve_root_steps=true`.
5. **K3s 및 Kueue 설치**: `ansible-playbook k3s-server.yml`.
6. **빌드**: `ansible-playbook build.yml`(3–6단계는 `ansible-playbook site.yml`로 일괄 실행 가능).
7. **워커 이미지 빌드(선택)**: `ansible-playbook worker-image.yml`로 오프라인 Gate G 통과 및 다이제스트 고정.
8. **워커 템플릿 생성(동적 LXC 경로 전용)**: `ansible-playbook worker-template.yml ...`.
9. **Controller 스택 배포**: `ansible-playbook controller.yml`(`k3s-pod`, 읽기 전용 UI, `homelab_install_ops_clis`, `homelab_custody_check_enabled`, `homelab_custody_prom_out`, `homelab_node_exporter_enabled`, `homelab_backup_enabled` 지원).
10. **읽기 전용 전체 검증**: `ansible-playbook verify.yml` 실행 후 마지막 줄 `VERIFIED: N of N expected checks ran, all PASS` 확인.
11. **접수 재개 및 첫 테스트 작업(선택)**: `controller.yml --tags intake -e homelab_controller_intake_paused=false` 후 `first-task.yml` 실행.

## 운영(Day-2)·모니터링·백업 및 보안 검증

- **업그레이드 / 롤백**: `build.yml` + `controller.yml` 또는 `-e homelab_release_tree=<이전 트리>`.
- **접수 일시 중지 / 재개**: `controller.yml --tags intake -e homelab_controller_intake_paused=true`(또는 `false`).
- **백업 및 복구 훈련**: `tools/ops/homelab-backup.sh --verify-restore`로 `controller.sqlite` 온라인 `.backup`, custody 아카이브, SHA-256 검증, `PRAGMA integrity_check`, `git fsck`까지 한 번에 수행·검증할 수 있습니다.
- **헬스체크 및 정책 검증**: Proxmox 호스트에서는 `tools/ops/homelab-healthcheck.sh --k3s-vmid <vmid>`를, 기여자 검증에서는 `tests/provisioning/test_ansible_deploy.py`를 실행하세요.
