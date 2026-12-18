[English](README.md) · [简体中文](README.zh-CN.md) · [繁體中文](README.zh-TW.md) · **日本語** · [한국어](README.ko.md)

# Agent Homelab

Agent Homelab は、ヘッドレスなコーディングエージェントを実行するための実験的なセルフホスト型コントロールプレーンです。各コーディングタスクは専用の KVM K3s 仮想マシン上の短命な Kubernetes Pod で実行され（従来の動的 Proxmox LXC ワーカーに代わり `CODEX_CAPACITY_MODE=k3s-pod` と Kueue アドミッションを使用）、試行ごとに範囲を絞ったプロトコルでエージェントを実行し、結果を検証済み Git bundle として回収したうえで Pod を削除します。スケジューリングと優先度付けは Hermes Kanban が担い、実行は Controller だけが担います。

> **ステータス：** メンテナのホームラボで実稼働中（専用 KVM K3s ワーカー VM 上の `k3s-pod` + Kueue、Hermes との認証済み TLS MCP ブリッジ、読み取り専用タスクコンソール、Prometheus/Grafana カストディ監視）。検証済みの機能とデプロイ境界は[プロジェクトの状況](#プロジェクトの状況)と [docs/CURRENT_STATE.md](docs/CURRENT_STATE.md) をご覧ください。

## アーキテクチャ

```mermaid
flowchart LR
    kanban["Hermes Kanban<br/>（スケジューリング）"] -->|"TLS MCP"| gateway["MCP gateway"]
    gateway --> controller["Controller<br/>（実行）"]
    console["タスクコンソール<br/>（Cloudflare Access 配下）"] --> bff["Task UI backend<br/>（読み取り専用）"]
    bff --> controller
    controller -->|"Job + Kueue"| k3s["K3s server<br/>（KVM ワーカー VM）"]
    k3s --> pod["短命 Worker Pod"]
    controller <-->|"worker プロトコル"| pod
    custody["codex-custody + node_exporter"] -->|"スクレイプ（FW 制限）"| monitor["Prometheus + Grafana"]
```

本番実行は専用 KVM K3s ワーカー VM（`CODEX_CAPACITY_MODE=k3s-pod`）上の Kueue スケジューリングで行われ、Proxmox ホスト側ではイメージ更新とヘルスチェック用スクリプト（`tools/ops/refresh-worker-image.sh`、`tools/ops/homelab-healthcheck.sh`）を保持しています。[プロジェクトの状況](#プロジェクトの状況)もあわせてご覧ください。

## プロジェクトの状況

実環境（メンテナのホームラボ）で動作確認済みの機能：

- **Controller と K3s Pod 実行（`k3s-pod` + Kueue）**：専用 KVM K3s ワーカー VM の短命 Kubernetes Pod 上でタスクを実行します（任意で `KUBERNETES_RUNTIME_CLASS_NAME` 分離に対応）。実行中の Controller 再起動からの復帰、プロセスグループ単位のキャンセル（`cancel_task` -> `CANCELLED`）、検証済み Git bundle カストディの回収、完了後の Pod/Job 自動削除、および 2 段階モデルルーティング（`worker` -> `glm-5.3-flash`、`worker-strong` -> `muse-ember-1.1` / `muse-spark-1.3-contributor` / `gpt-6.3-astra`）に対応しています。
- **リポジトリ `WORKFLOW.md` 契約と読み取り専用ホストツールチェーン**：`CODEX_WORKFLOW_ALLOWLIST_FILE` に基づきリポジトリ側の `WORKFLOW.md` を強制検証し（MCP `dispatch_task` で `validation_command` を省略可能）、ホスト側の読み取り専用ツールチェーン（`/opt/codex-toolchains`、`/v1/status` の `toolchains` に表示）とオフライン `PUB_CACHE`/`FLUTTER_ROOT` をイメージ肥大化なしに提供します。
- **Hermes TLS MCP 連携**：`hermes-gateway` がプライベート認証済み TLS（`https://<controller-guest>:8090/mcp`）経由で 8 ツールの許可リスト（`submit_task`、`start_attempt`、`dispatch_task`、`cancel_task`、`get_task`、`get_task_by_idempotency_key`、`list_task_attempts`、`get_task_events`）に接続しています。
- **読み取り専用タスクコンソール（`codex-task-ui-bff` + `ui/dist`）**：React コンソール、`/ui/api/status`、試行 diff および公開 PR リンクを配信し、書き込み操作は拒否します（`403 read_only_mode`）。
- **カストディ・公開・監視ツール**：`cmd/codex-publish`（`--confirm --draft` PR ワークフローと SQLite `git_publications` 書き戻し）、`cmd/codex-custody`（JSON クォータ照会、`flock` プルーニング、`--prom-out` Prometheus 出力）、`tools/ops/`（`homelab-healthcheck.sh`、`refresh-worker-image.sh`、`sync-homelab-repos.sh`）、`deploy/monitoring/`（5 つのアラートルールと Grafana 概要ダッシュボード、TCP `9100` は監視ゲストのみにファイアウォール制限）。

以前の設計は凍結され、参考として残されています：Controller を介さないワーカーパス（`homelab-ops-mcp`、`homelab-run-agent`）、動的 Proxmox LXC ワーカー、および旧 Session ツール。プロジェクトの公式な状況、設計判断、未解決ゲートは [docs/CURRENT_STATE.md](docs/CURRENT_STATE.md) にまとまっています。

## 要件

ソースのビルドとテストには、ホームラボ環境、プロバイダーへのログイン、認証情報のいずれも不要です：

- Go（`go.mod` は 1.25.0 を指定、CI は 1.27.5 を使用）
- Git、Bash、および標準的な Unix ユーティリティ
- Python 3。一部の契約テストには [`tests/requirements.txt`](tests/requirements.txt) の `PyYAML` が必要
- OpenSSH `ssh-keygen`（ローカルのテストフィクスチャで使用）
- Node.js 22 と npm（タスクコンソール用）

Linux 固有の挙動は Linux 上での実行が必要です。システム自体を稼働させるには、Proxmox VE ホスト、K3s ワーカー VM、ビルド済みワーカーイメージ、およびプライベートなデプロイ設定が必要です（Ansible ロールと手動前提条件は [docs/deploy/README.ja.md](docs/deploy/README.ja.md) と [`deploy/ansible`](deploy/ansible) を参照）。

## クイックスタート

### ビルドとテスト

リポジトリのルートからマージゲートを実行します：

```sh
go build ./...
go vet ./...
go test ./... -count=1
git diff --check
bash scripts/check-public-hygiene.sh
```

Python 契約テストを実行します（あらかじめ [`tests/requirements.txt`](tests/requirements.txt) をインストールしてください。全件の実行には数分かかります）：

```sh
go run ./cmd/contract-runner
```

`scripts/` 配下を変更した場合は `bash scripts/test-check-scripts.sh` も実行してください。前提条件、オフラインモジュールキャッシュ、一時ディレクトリの設定は[ソースブートストラップガイド](docs/development/bootstrap.md)で解説しています。

### タスクコンソール

```sh
npm --prefix ui ci --no-audit --no-fund
npm --prefix ui test -- --run
npm --prefix ui run build
npm --prefix ui run dev
```

開発サーバーはポート 4173 で待ち受け、`/ui/api` を `127.0.0.1:8081` の Task UI バックエンドへプロキシします。バックエンドの Cloudflare Access 設定はセルフホスト UI ガイドの [Cloudflare Access mode](docs/integrations/self-hosted-ui.md#cloudflare-access-mode) を参照してください。

## リポジトリ構成

| パス | 内容 |
| --- | --- |
| `cmd/controller`, `internal/api`, `internal/orchestrator` | Controller：タスク API、実行ステート、監視ループ |
| `internal/capacity`, `internal/executor` | ワーカー容量ライフサイクルおよび K3s + Kueue 上の Kubernetes Job/Pod 実行 |
| `cmd/agentd`, `internal/workerprotocol`, `internal/workercontrol` | ワーカーエージェントと Controller-worker プロトコル |
| `cmd/mcp-gateway`, `internal/mcp` | 認証済み TLS MCP ゲートウェイ（タスクレベル 8 ツール） |
| `cmd/task-ui-bff`, `ui/` | 読み取り専用 Task UI バックエンドと React タスクコンソール |
| `cmd/codex-publish`, `cmd/codex-custody` | カストディ検証済み Git/Draft PR 公開およびクォータ・メトリクス・整理 CLI |
| `cmd/responses-bridge` | 認証付きスタンドアロン Responses API ブリッジ |
| `cmd/homelab-ops-mcp`, `cmd/homelab-run-agent` | Controller を介さない凍結済みワーカーパス（保存版） |
| `deploy/`, `deploy/monitoring/` | Ansible ロール、systemd ユニット、K3s/Kueue マニフェスト、Prometheus アラート・Grafana ダッシュボード |
| `tools/`, `tools/ops/`, `tests/` | イメージ更新、ミラー同期、ヘルスチェック、オフラインプロビジョニングツールと Python 契約テスト |
| `docs/` | アーキテクチャ、設計記録、運用手順書、および[プロジェクトボード](docs/CURRENT_STATE.md) |

運用向けのリファレンスは `cmd/`、`deploy/`、`tools/`、`tests/`、`docs/` 配下の各コンポーネント README に記載しています。

## セキュリティモデル

以下の設計ルールは実機デプロイで検証され、自動化によって強制されています：

- エージェントへのプロンプトではなくプラットフォーム側で触れる範囲を制限します：専用 KVM K3s ワーカー VM 上の短命なエフェメラル Pod、試行ごとの認証情報と隔離、分離された Go/一時キャッシュ、およびデプロイ設定の上限値。
- ワーカーには Proxmox 認証情報、ハイパーバイザ SSH 鍵、ホストマウント、Docker ソケットを渡してはなりません。実行に関して Hermes が持つのは TLS MCP ゲートウェイ認証情報だけであり、Proxmox トークン、Kubernetes 認証情報、ワーカー SSH 鍵は持ちません。
- 結果が不明な操作（`UNKNOWN`）は、再試行するのではなく正規の記録を読み返して決着させます（`--check-invariants` で検証）。
- TCP `9100` 上の Prometheus `node_exporter` メトリクスは `iptables` により監視ホストとループバックのみに制限されています。
- 認証情報および実際のホスト名やアドレスをリポジトリに入れてはなりません。例示には `192.0.2.0/24` や `example.invalid` などのドキュメント用の値を使います。

脆弱性の報告は [SECURITY.md](SECURITY.md) に記載された非公開の手順に従ってください。同ファイルにはコミット禁止事項の一覧も記載されています。

## コントリビュート

作業を始める前に [CONTRIBUTING.ja.md](CONTRIBUTING.ja.md) をお読みください。すべての変更は上記のマージゲートを通過する必要があり、各コミットには GitHub の noreply メールアドレスを使用します。メンテナのコーディングエージェント向け指示は [AGENTS.md](AGENTS.md) にあります。

## ライセンス

選択により、[Apache-2.0](LICENSE) または [MIT](LICENSE-MIT) のデュアルライセンスで提供されます。
