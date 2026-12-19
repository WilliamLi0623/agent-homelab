[English](architecture.md) · [简体中文](architecture.zh-CN.md) · [繁體中文](architecture.zh-TW.md) · **日本語** · [한국어](architecture.ko.md)

# アーキテクチャ

## D40 の方向性（実稼働ベースライン）

Hermes Kanban がスケジューリング・カード優先度・制御（`<hermes-guest>` 上の `hermes-gateway`）を担います。Controller（`<controller-guest>`）は実行権を単独で保持し、試行の開始とキャンセル、進捗監視、検証済み Git bundle カストディの回収を行います。Hermes は認証済みプライベート TLS MCP ゲートウェイ（`https://<controller-guest>:8090/mcp`、読み取り専用 `list_tasks` を含む 9 ツール許可リスト）経由でタスク単位に Controller へ接続し、`homelab-kanban-bridge`（`tools/ops/homelab-kanban-bridge.py`、`deploy/hermes/homelab-kanban-bridge.{service,timer}`、15 秒間隔）が終端状態を Kanban に書き戻し（`SUCCEEDED` -> `review`、`FAILED`/`CANCELLED` -> `blocked`＋`tools/ops/hermes-failure-retry-card.py` による D40 再試行カード作成、`UNKNOWN` は再試行拒否）、エスケープ済み HTML の Telegram 通知を送信します。読み取り専用タスク UI（`codex-task-ui-bff` + Cloudflare Access 配下の React SPA）が状態、単一取得 diff、公開 PR リンク、キーボード操作、`RetryHandoffCard`（`UNKNOWN` 非表示）、強化されたセキュリティヘッダーを提供します（PR #281）。実稼働ワーカーは `CODEX_CAPACITY_MODE=k3s-pod` で動作し、専用 KVM K3s ワーカー VM 上で Kueue アドミッション付き短命隔離 Kubernetes Pod（任意の `gVisor` `RuntimeClass` マニフェスト `deploy/k3s/runtimeclass-gvisor.yaml`、既定は `runc`）を起動します。Git 意味検証の決定的失敗は `ErrResultInvalid` として確定し予約を解放します（PR #284）。`WORKFLOW.md` は `ValidateBaseRef` と `--end-of-options` でオプション注入を防ぎ（PR #283）、`muse` 既定ターン上限は `32`、オフライン `PUB_CACHE`/`FLUTTER_ROOT` と `fixed_ember`/`fixed_spark`/`gpt-6.3-astra` 2 段階ルーティングに対応しています。運用 CLI（`cmd/codex-publish`、`cmd/codex-custody`）と `tools/ops/sync-homelab-repos.sh` が制御付きブランチ / Draft PR 公開、ミラー・イメージ同期、クォータ・不変条件・Prometheus textfile 出力を担い、Prometheus + Alertmanager + Grafana（`deploy/monitoring`）が監視・通知を行います。詳細は [現在の状況](CURRENT_STATE.md)、[D40 決定](design/controller-kanban-boundary-owner-decision-20261110.md)、[マッピング案](design/hermes-controller-card-task-mapping.md) を参照してください。

## 置き換えられた旧ドキュメント

以下のページは初期の Controller / Session デプロイや当時のセキュリティ前提を説明したもので、参照用としてのみ残しています。各ページ冒頭にステータスバナーがあり、新規構築の手順ではありません。

- [デプロイ](deployment.md)・[運用](operations.md)・[復旧](recovery.md) ガイド、[セキュリティスナップショット](security.md)、[脅威モデル](threat-model.md)
- [ChatGPT MCP アプリ連携](integrations/chatgpt-mcp-app.md)、[Hermes 連携の旧メモ節](integrations/hermes.md#superseded-hermes-to-controller-integration-notes)、および [Cloudflare Access モード](integrations/self-hosted-ui.md#cloudflare-access-mode) を除く [セルフホストタスク UI](integrations/self-hosted-ui.md)

この系譜から保存されている成果物として、Session UI（`cmd/codex-session-ui`）、Session アーティファクトインストーラー（`cmd/codex-artifact-install`）、`deploy/systemd` のユニット、`deploy/bootstrap` のブートストラップスクリプトがあります。

## 凍結された D38 ワーカーパス

2026-10-12/13 の D38 決定で定義された下記分担は、現在 D40 実行パスに置き換えられています。D38 ワーカーパスおよび W12 は凍結・保存されています。Ops MCP・ネイティブ実行エージェント・オフラインスコアラーにはソース実装があり、Hermes 設定もテンプレートとして存在しますが、存在自体は実機での強制や E2E 実行を証明するものではありません（最新状況は[日本語 README](../README.ja.md)と[現在の状況](CURRENT_STATE.md)を参照）。

| 責務 | 所有者 | 境界 |
| --- | --- | --- |
| スケジュール | Hermes Kanban（planner、scheduler/runner、`vm101-runner` プロファイル） | カード分解と優先度付け、ハーネス・プロファイル選択、作成・再利用・解放の判断。通常スケジュールは GLM 5.3 Flash、計画と例外処理は Claude planner。 |
| 実行 | `homelab-ops-mcp` と強制コマンド `homelab-run-agent` | MCP ツールがワーカー操作を提供し、強制コマンドランナーが起動・キャンセル・回収を行う。VMID 3000–3899 と特別ランナー VM101 を使用。 |
| 強制 | プラットフォーム境界 | `codex-workers` Proxmox プールと制限付きトークン、タグ検証、SSH 強制コマンド、試行ごと隔離と構成上限により、プロンプトとは独立に行動を制約。Hermes は Proxmox や K3s を直接呼ばない。 |

凍結された D38 パスでは、`UNKNOWN` の決着は元操作のレシートとプラットフォーム正規記録（および必要なゲスト・カストディ観測）からのみ行い、タグ一致のみで代替したり不確実な変更を再送したりしてはなりません（詳細は[ライフサイクル契約](../cmd/homelab-ops-mcp/README.md#lxc-lifecycle-contract-w4a-source-and-fakes)、[P3 統合契約](../cmd/homelab-ops-mcp/README.md#p3-integration-and-production-custody-x5)、[Hermes テンプレートガイド](../deploy/hermes/README.md)を参照）。[オフライン事前チェック](provisioning/prerequisites.md)、[オフラインスコアラー](evals/noncontroller-scheduler/SCORING.md)、[復旧契約](runbooks/noncontroller-recovery.md)、CI の[信頼済みランナーゲート](ci-runner-hardening.md)および[リセット/エグレス統制](runbooks/runner-reset-egress.md)も併せて保存されています。

## 履歴 V3 アーキテクチャスナップショット

> **ステータス：履歴 V3 スナップショット。** 現行ラインは上記 D40 を参照してください。
> Controller と agentd は既定で起動を拒否します（明示的ブレイクグラスは[凍結監査処分](migration/frozen-audit-disposition-2026-10-14.md#legacy-go-executable-guard-n02)を参照）。

旧 V3 構成では `<control-guest>`・`<k3s-control-guest>`・`<runner-guest>`・動的 LXC（3000–3899）を想定していましたが、実稼働環境は PR #249（`CODEX_CAPACITY_MODE=k3s-pod`）によって専用 KVM K3s ワーカー VM 上の Kueue 制御付きエフェメラル Pod へ移行済みであり、動的 LXC クローンや実行時 Proxmox トークンは不要です（`capacity_mode=dynamic-lxc` は明示設定として残存）。

## タスクパス・認証境界・不変条件

`REST / MCP ゲートウェイ / Web UI → Controller → モデルルート → Execution Broker → Capacity Manager / K3s Pod → task Job → codex-agentd → 検証 → ローカルコミット → 完了記録と容量解放`。

- 制御付きブランチプッシュと PR 作成（`--draft` 含む）は `internal/publication` とオペレーター専用 `cmd/codex-publish`（既定 dry-run、要 `--confirm`）に集約されており、Controller やワーカー Pod が自動プッシュすることはありません。
- 各試行は分離されたワークスペースと `CODEX_HOME`（末尾ディレクトリ名が `CODEX_ATTEMPT_ID` と一致することを起動時に検証）を使用します。
- 現行の D40 Controller（スキーマ v26+）では、すべての `/v1` ルートが Bearer プリンシパルトークン認証・タスク所有検証・TLS/レート制限を強制します（[現在の状況](CURRENT_STATE.md)、ホスト FW 防御は[セキュリティ詳細](security.md)を参照）。
- `UNKNOWN` は照合・解決状態であり、変異操作の再送許可ではありません。
