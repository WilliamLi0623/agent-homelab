[English](README.md) · [简体中文](README.zh-CN.md) · [繁體中文](README.zh-TW.md) · **日本語** · [한국어](README.ko.md)

# Agent Homelab

Agent Homelab は、ヘッドレスなコーディングエージェントを 1 台の Proxmox VE ホスト上で動かすための、実験的なセルフホスト型コントロールプレーンです。コーディングタスクはそれぞれ専用の短命なコンテナーで実行されます。Controller（コントローラー）がテンプレートからワーカーをクローンし、試行ごとに範囲を絞ったプロトコルでエージェントを実行し、結果を Git bundle として回収してから、ワーカーを解放します。スケジューリングと優先度付けは Hermes Kanban が担い、実行は Controller だけが担います。

> **ステータス：開発中です。** すぐに使えるインストール手順はまだなく、サポート対象のリリースもありません。現在動作している範囲は[プロジェクトの状況](#プロジェクトの状況)をご覧ください。

このページは英語版 README の翻訳です。`cmd/`、`deploy/`、`tools/`、`tests/`、`docs/` 配下のコンポーネント文書は、現時点では[英語版](README.md#repository-layout)のみです。

## アーキテクチャ

```mermaid
flowchart LR
    kanban["Hermes Kanban<br/>（スケジューリング）"] -->|"タスク"| gateway["MCP ゲートウェイ"]
    gateway --> controller["Controller<br/>（実行）"]
    console["タスクコンソール<br/>（Cloudflare Access 経由）"] --> bff["タスク UI バックエンド"]
    bff --> controller
    controller -->|"クローン / 解放"| proxmox["Proxmox VE"]
    controller -->|"Kubernetes Job"| k3s["K3s サーバー"]
    proxmox --> worker["ワーカーコンテナー<br/>（K3s エージェント）"]
    k3s --> worker
    controller <-->|"ワーカープロトコル"| worker
```

目標とする設計です。Hermes との接続はまだ実現していません（[プロジェクトの状況](#プロジェクトの状況)を参照）。

- **Hermes Kanban** は、何を行うか、その優先度、そして記録を管理します。MCP ゲートウェイを通じてタスク単位で Controller とやり取りします。カードの 1 回の試行が Controller の 1 タスクに対応し、カードには Controller 側の実行状態が反映されます。
- **Controller**（[`cmd/controller`](cmd/controller/)）は実行状態を管理します。ワーカーの作成と解放、実行の開始とキャンセル、結果の回収を行えるのは Controller だけです。ブランチのプッシュやプルリクエストの作成は行いません。
- **ワーカー**は、テンプレートからクローンされる短命な Proxmox LXC コンテナーです。各ワーカーの中ではネストされた K3s エージェントが動いてクラスターに参加し、Controller はそのノード上で試行ごとに Kubernetes Job を 1 つ起動します。ワーカーは 3000–3899、テンプレートは 3900–3902 の範囲の VMID を使います。
- **ワーカープロトコル**（[`internal/workerprotocol`](internal/workerprotocol/)）は、各試行をバージョン付きの実行仕様（リポジトリ、ベースコミット、ブランチ、検証コマンド）に結び付けます。制御リクエストは試行ごとに認証され、結果はサイズ上限付きの Git bundle として返されます。Controller はこれを検証したうえで保管します。
- **タスクコンソール**（[`ui/`](ui/)）は運用と診断のための UI で、タスク UI バックエンド（[`cmd/task-ui-bff`](cmd/task-ui-bff/)）から配信されます。サポートする構成では、コンソールを ID 認識型プロキシ（Cloudflare Access）の背後に置きます。バックエンドはデフォルトでループバックでのみ待ち受け、Access モードでは Access トークンを自ら検証します。

スケジューリングと実行の境界は、[オーナーの決定](docs/design/controller-kanban-boundary-owner-decision-20261110.md)と[カードとタスクの対応付け](docs/design/hermes-controller-card-task-mapping.md)に記録されています。詳細と、以前の設計で置き換えられた文書の一覧は [docs/architecture.md](docs/architecture.md) をご覧ください。

## プロジェクトの状況

現在できていること：

- Controller、MCP ゲートウェイ、タスク UI バックエンド、ワーカーエージェント、タスクコンソールは、このリポジトリに実装済みで、ソースのテストも揃っています。
- `main` からビルドしたものがメンテナーのホームラボで動いており、段階的に本稼働へ移行しているところです。

まだ接続・検証されていないこと：

- 現在のビルドでは、Controller はまだタスクをエンドツーエンドで完了したことがありません。
- Hermes Kanban はまだ Controller に接続されていません。

以前の設計は凍結され、参考のために残されています。Controller を経由しないワーカー経路（`homelab-ops-mcp`、`homelab-run-agent`）と、旧来の Session 用ツールです。プロジェクトの正式な状況、決定事項、未完了のゲートは [docs/CURRENT_STATE.md](docs/CURRENT_STATE.md) にまとめられています。

## 必要な環境

ソースのビルドとテストには、ホームラボ、モデルプロバイダーへのログイン、認証情報のいずれも必要ありません。

- Go（`go.mod` の宣言は 1.25.0、CI では 1.27.5 を使用）
- Git、Bash、標準的な Unix ユーティリティ
- Python 3（一部の契約テストでは [`tests/requirements.txt`](tests/requirements.txt) の `PyYAML` も必要）
- OpenSSH の `ssh-keygen`（ローカルのテストフィクスチャで使用）
- Node.js 22 と npm（タスクコンソール用）

Linux 固有の動作は Linux 上で確認する必要があります。システム自体を動かすには、さらに Proxmox VE ホスト、K3s クラスター、ワーカーテンプレート、非公開のデプロイ設定が必要です。これらを再現可能な形でインストールする手順は、このリポジトリにはまだありません。

## クイックスタート

### ビルドとテスト

リポジトリのルートでマージゲートを実行します。

```sh
go build ./...
go vet ./...
go test ./... -count=1
git diff --check
bash scripts/check-public-hygiene.sh
```

Python の契約テストを実行します（先に [`tests/requirements.txt`](tests/requirements.txt) をインストールしてください。全体の実行には数分かかります）。

```sh
python3 -B scripts/run-python-contracts.py
```

`scripts/` 配下を変更した場合は、`bash scripts/test-check-scripts.sh` も実行してください。前提条件、オフライン用のモジュールキャッシュ、一時ディレクトリの設定については[ソースのブートストラップガイド](docs/development/bootstrap.md)をご覧ください。

### タスクコンソール

```sh
npm --prefix ui ci --no-audit --no-fund
npm --prefix ui test -- --run
npm --prefix ui run build
npm --prefix ui run dev
```

開発サーバーはポート 4173 で待ち受け、`/ui/api` を `127.0.0.1:8081` のタスク UI バックエンドへプロキシします。バックエンドの Cloudflare Access の設定は、セルフホスト UI ガイドの「[Cloudflare Access モード](docs/integrations/self-hosted-ui.md#cloudflare-access-mode)」の節をご覧ください。

## リポジトリ構成

| パス | 内容 |
| --- | --- |
| `cmd/controller`、`internal/api`、`internal/orchestrator` | Controller：タスク API、実行状態、観測ループ |
| `internal/capacity`、`internal/executor` | Proxmox 上でのワーカー作成と、K3s 上の Kubernetes Job |
| `cmd/agentd`、`internal/workerprotocol`、`internal/workercontrol` | ワーカーエージェントと、Controller とワーカーの間のプロトコル |
| `cmd/mcp-gateway`、`internal/mcp` | MCP ゲートウェイ（タスク単位のツール） |
| `cmd/task-ui-bff`、`ui/` | タスク UI バックエンドと React 製のタスクコンソール |
| `cmd/responses-bridge` | 認証付きの単体 Responses API ブリッジ |
| `cmd/homelab-ops-mcp`、`cmd/homelab-run-agent` | 凍結された、Controller を経由しないワーカー経路（参照用に保持） |
| `deploy/` | サービスユニット、K3s、Hermes、CI ランナー関連の資材 |
| `tools/`、`tests/` | オフラインのプロビジョニングツールと Python の契約テスト |
| `docs/` | アーキテクチャ、設計記録、ランブック、[プロジェクトボード](docs/CURRENT_STATE.md) |

オペレーター向けのリファレンスは、`cmd/`、`deploy/`、`tools/`、`tests/`、`docs/` 配下にある各コンポーネントの README（英語）にあります。

## セキュリティモデル

以下は設計上のルールです。稼働中のデプロイでこれらが実際に守られているかは、まだ検証されていません。

- エージェントが触れられる範囲を制限するのは、エージェントへのプロンプトではなくプラットフォームです。具体的には、権限を絞った Proxmox トークンとリソースプール、固定されたワーカーの VMID 範囲、試行ごとの認証情報と分離、デプロイ設定による上限です。
- ワーカーには Proxmox の認証情報、ハイパーバイザーの SSH 鍵、ホストのマウント、Docker ソケットのいずれも渡してはなりません。実行に関して Hermes が持つのはゲートウェイの認証情報だけで、Proxmox トークン、Kubernetes の認証情報、ワーカーの SSH 鍵は持ちません。
- 結果が不明（`UNKNOWN`）の操作は、正となる記録を読み戻して確定させます。操作を繰り返して解決することは決してありません。
- 認証情報や実際のホスト名・アドレスは、リポジトリに一切含めません。例には `192.0.2.0/24` や `example.invalid` などのドキュメント用の値を使います。

脆弱性は [SECURITY.md](SECURITY.md) に従って非公開で報告してください。このファイルには、決してコミットしてはならないものの一覧も載っています。

## コントリビューション

始める前に [CONTRIBUTING.md](CONTRIBUTING.md) をお読みください。すべての変更は上記のマージゲートを通過する必要があり、各コミットには GitHub の noreply メールアドレスを使う必要があります。[AGENTS.md](AGENTS.md) は、メンテナーのコーディングエージェント向けの指示ファイルです。

## ライセンス

[Apache-2.0](LICENSE) または [MIT](LICENSE-MIT) のデュアルライセンスで提供されており、いずれかを選択できます。
