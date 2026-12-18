[English](CONTRIBUTING.md) · [简体中文](CONTRIBUTING.zh-CN.md) · [繁體中文](CONTRIBUTING.zh-TW.md) · [日本語](CONTRIBUTING.ja.md) · **한국어**

# 기여하기

Agent Homelab은 단일 유지관리자가 운영하는 실험적 프로젝트입니다. Issue와 Pull Request는 언제든 환영하지만 지원 약정은 없으며 리뷰는 여건이 되는 대로 진행됩니다. 시작하기 전에 [공개 개요](README.ko.md)와 [보안 정책](SECURITY.md)을 먼저 읽어 주세요. 채택된 설계에서는 Hermes Kanban이 스케줄링을 맡으며, 보존된 초기 Controller 코드, 서비스 유닛, 부트스트랩 스크립트는 아카이브일 뿐 신규 설치 경로가 아닙니다.

홈랩 환경, 공급자 로그인, 개인 CLI 프로필 또는 배포 래퍼 없이도 소스를 빌드하고 테스트할 수 있습니다. 사전 요구 사항은 [소스 부트스트랩 가이드](docs/development/bootstrap.md)에 정리되어 있습니다. 소스 테스트 통과가 실운영 환경 적용, 인증된 도구 실행, 계정 격리 또는 설치 준비 완료를 증명하지는 않습니다.

## 포크에서 기여하기

1. 저장소를 포크하고 `main`에서 토픽 브랜치를 생성합니다.
2. 동작을 변경할 때는 실패하는 회귀 테스트를 먼저 추가한 뒤 수정하세요. `gofmt`는 변경한 Go 파일에만 실행합니다.
3. 저장소 루트에서 머지 게이트를 실행합니다:

   ```sh
   go build ./...
   go vet ./...
   go test ./... -count=1
   git diff --check
   bash scripts/check-public-hygiene.sh
   python3 -m venv .venv && .venv/bin/pip install --require-hashes -r tests/requirements.txt
   go run ./cmd/contract-runner -python .venv/bin/python
   ```

   계약 테스트에는 `tests/requirements.txt`에 고정된 패키지가 필요하며 CI도 같은 방식으로 설치합니다([docs/ci.md](docs/ci.md) 참고).

   UI 변경 시 `npm --prefix ui ci --no-audit --no-fund`, `npm --prefix ui test -- --run`, `npm --prefix ui run build`도 실행합니다. `scripts/` 아래 변경은 `bash scripts/test-check-scripts.sh`를 추가로 실행해야 합니다. Linux 전용 동작은 Linux에서 테스트해야 합니다.

   로컬 환경 참고 사항: `internal/sessionruntime` 테스트는 `PATH`의 OpenSSH `ssh-keygen`이 필요합니다. 일부 테스트는 임시 디렉터리 아래 약 100바이트 길이 제한이 있는 Unix 소켓을 생성하므로, 공백 없는 짧은 `TMPDIR`(예: `TMPDIR=/tmp/ah`, 권한 `0755`)을 사용하고 `umask 022`로 실행하세요. `AF_UNIX path too long` 또는 `ssh-keygen` 누락 오류는 제품 결함이 아니라 환경 문제입니다.
4. `main`을 대상으로 Pull Request를 열고, 변경 내용과 실행한 명령 및 결과(건너뜀 및 실패 포함)를 적어 주세요. 하나의 Pull Request에는 하나의 주제만 담습니다.

CI는 GitHub 호스팅 러너에서 실행됩니다. 포크의 Pull Request는 워크플로 시작 전에 유지관리자가 diff를 검토해 승인해야 하며, `.github/`, `scripts/`, 테스트 또는 빌드 입력을 바꾸는 PR은 승인 전까지 체크가 대기 상태로 표시되는 것이 정상입니다.

문서만 수정하는 경우 새 테스트는 필요하지 않지만, 정확성·상대 링크·문서용 플레이스홀더·언급한 명령의 실제 존재 여부를 확인하세요.

## 커밋 요구 사항

CI는 Pull Request의 모든 커밋에 대해 작성자(author)와 커미터(committer) 이메일 주소를 검사합니다(`scripts/check-commit-identity.sh`). 따라서 GitHub Settings > Emails에서 "Keep my email addresses private"를 켰을 때 제공되는 본인 숫자 ID와 로그인명이 담긴 GitHub noreply 주소를 사용해야 합니다:

```sh
git config user.email "12345678+your-login@users.noreply.github.com"
```

같은 검사가 커밋 메시지에 적힌 다른 이메일 주소도 거부하므로 `Signed-off-by`나 `Co-authored-by` 트레일러에 개인 주소를 넣지 마세요. 기존 커밋을 고치려면 noreply 주소로 amend 또는 rebase한 뒤 포크 브랜치에 강제 푸시하세요.

서명 커밋은 권장되지만 외부 기여자에게 필수는 아니며 DCO 서명도 요구하지 않습니다. Pull Request를 제출하면 추가 조건 없이 [Apache License, Version 2.0](LICENSE) 및 [MIT License](LICENSE-MIT) 모두에 따라 기여 내용이 이중 라이선스로 제공되는 데 동의하게 됩니다.

## 자격 증명 및 비공개 데이터

로컬 합성 테스트에는 운영 환경이나 모델 자격 증명이 필요하지 않습니다. `example.invalid`, `192.0.2.0/24`, `<user>`, `<home>`, `<repo-root>` 등 문서용 값을 사용하세요. 실제 토폴로지, 자격 증명 위치, 계정 이메일, 토큰, 디바이스 코드를 소스·로그·커밋 메시지·Pull Request 본문에 넣지 마세요. 유출이 의심될 때는 [SECURITY.md](SECURITY.md) 안내에 따라 위치와 유형만 비공개로 제보해 주세요.

## 유지관리자 및 에이전트 워크플로

유지관리자는 여러 AI 코딩 에이전트와 함께 이 프로젝트를 개발합니다. 에이전트 지침은 [AGENTS.md](AGENTS.md)에, 현재 상태·결정 사항·남은 게이트는 [프로젝트 보드](docs/CURRENT_STATE.md)에 기록됩니다. 외부 기여자가 Pull Request를 낼 때 이 문서를 따를 필요는 없으며, 일부 문서가 내부 기록처럼 보이는 배경을 설명하기 위한 것입니다.

워크플로 내 역할은 다음과 같습니다:

| 역할 | 책임 |
| --- | --- |
| Implementer | 별도 worktree에서 지정된 단일 범위를 담당하는 유일한 작성자로서 구현·검증 후 정확한 후보 커밋을 반환합니다. |
| Orchestrator | 겹치지 않는 작업 영역을 배정하고 의존성을 해소하며 인수인계를 검증하고 상태 보드를 관리합니다. |
| Independent reviewer | 다른 사람이 작성한 불변 SHA 또는 범위를 읽기 전용으로 검토하고 후보를 수정하지 않은 채 소견을 기록합니다. |
| Verifier / runtime operator | 명시적으로 승인된 환경에서 테스트나 설치 증적을 검토된 소스 및 아티팩트 해시에 연결합니다. |
| Owner | 아키텍처, 자격 증명, 권한을 결정하고 최종 머지·게시·실운영 게이트를 관리합니다. |

후보는 리뷰 전에 동결되며, 리뷰에는 전체 베이스/커밋 SHA·범위·변경 파일·명령·종료 코드·환경·알려진 공백이 명시됩니다. 후보가 변경되면 새로 리뷰해야 합니다. 리뷰어는 주 트리를 편집하지 않으며 파일을 쓰는 테스트는 별도 임시 사본에서 실행합니다. P0/P1 소견, 불변식 위반, 필수 게이트 실패는 통합을 차단하며 확보되지 않은 증적은 대기 상태로 남습니다. 인수인계·리뷰·검증 형식은 [AGENTS.md](AGENTS.md)에 있습니다. 유지관리자 커밋은 배포 설정의 서명자와 noreply 신원도 함께 사용합니다([커밋 서명 가이드](docs/development/git-signing.md) 참고).

소스 검증을 통과하거나 리뷰 승인을 받는 것만으로 게시 또는 배포 권한이 부여되지는 않으며, 별도의 증적과 소유자 게이트는 [릴리스 체크리스트](docs/release-checklist.md)에 기록되어 있습니다.
