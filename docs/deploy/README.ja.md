[English](README.md) · [简体中文](README.zh-CN.md) · [繁體中文](README.zh-TW.md) · **日本語** · [한국어](README.ko.md)

# Ansible を使った agent-homelab のデプロイ

手元の Proxmox VE ホスト上で agent-homelab を稼働させるための導入ガイドです。Playbook 一式は [`deploy/ansible`](../../deploy/ansible) にあります。

> **実機ベースライン更新（2026-12-19）：** メンテナ環境では現在、専用 KVM K3s ワーカー VM 上の `k3s-pod` + Kueue（任意の `gVisor` `RuntimeClass` マニフェスト `deploy/k3s/runtimeclass-gvisor.yaml` を同梱、既定は `runc`）、Hermes からの認証済み TLS MCP ブリッジ（読み取り専用 `list_tasks` を含む 9 ツール）、`ui/dist` を配信する読み取り専用 `codex-task-ui-bff`（PR #281 UX・ヘッダー強化）、同期済みの `deploy/ansible/roles/controller` 変数（`CODEX_CONTROLLER_STRONG_WORKER_MODEL`、`KUBERNETES_TOOLCHAIN_HOST_PATH`/`PATHS`、`KUBERNETES_RUNTIME_CLASS_NAME`、`CODEX_WORKFLOW_ALLOWLIST_FILE`）、統合配置された `cmd/codex-publish` / `cmd/codex-custody` 運用 CLI（`homelab_install_ops_clis`・`homelab_custody_check_enabled`・`homelab_custody_prom_out` で有効化）、`tools/ops/sync-homelab-repos.sh`（`--mirrors-only` と全量イメージ更新）、Hermes Kanban ↔ Controller + Telegram 閉ループ（`tools/ops/hermes-failure-retry-card.py`、`tools/ops/homelab-kanban-bridge.py`、`deploy/hermes/homelab-kanban-bridge.{service,timer}`）、および `node_exporter` + Alertmanager + Grafana 監視（[`deploy/monitoring`](../../deploy/monitoring/README.ja.md)、[`tools/ops`](../../tools/ops/homelab-healthcheck.sh)）が稼働しています。最新実績は [`docs/CURRENT_STATE.md`](../CURRENT_STATE.md) を参照してください。

> **ステータス（2026-12-13）：開始前にお読みください。**
>
> 2026-12-13 に新規ネスト環境（Proxmox VE 9.3.1）で初期構築手順を実機検証し、13 件の不具合と 7 件の事前手動手順を本手順書と Playbook に反映しました（123 件の注入欠陥テストを含む静的・オフライン契約テストで検証済み）。Session ランタイムと Hermes スケジューラーは本 Playbook 群の範囲外です。

## 保証：既存の構成を無断で取り込まず、削除もしない

これらの Playbook は Proxmox ホスト上で `root` として実行されるため、既存ゲストを傷つけない仕組みを組み込んでいます。

- **所有権マーカー**：Playbook が作成したゲストには Proxmox タグ（`homelab-managed`、`homelab-<component>`）、説明マーカー、ゲスト内 `/etc/homelab-managed` を付与し、以後の変更ではタグとファイルの両方の一致を必須とします（停止中は `debugfs -c` で読み取り専用検査）。
- **変更前の本人確認（スキップ不可）**：ゲストはインベントリに静的に記述せず、`always` タグ付きの本人確認 Play が実行ごとのランダム nonce に紐づく一時グループ `verified_<component>_<nonce>` を生成します。確認を通らない場合の対象は `all:!all` となり、`homelab_guest_proof` も未定義のまま失敗します。
- **暗黙の取り込み禁止・削除禁止**：`homelab_adopt_vmids` に明示した VMID 以外は変更せず、ゲスト・ディスク・データベース・バックアップ・Proxmox 権限を削除しません（ワーカーテンプレート作成時のホスト SSH 鍵初期化のみ例外）。`tests/provisioning/ansible_policy.py` が破壊的コマンドや証明書検証無効化、SSH ホスト鍵検証無効化などを静的に拒否します。
- **既存アクセス制御の上書き禁止**：ロール・プール・ユーザー・トークンは不在時のみ作成し、再実行でトークンをローテーションしません。不可逆手順には対象 VMID（およびイメージダイジェスト）を明記した確認変数が必要です。

## 構成概要と前提条件

- **Controller ゲスト（非特権 LXC）**：`codex-controller-v3`（`:18080`）、`codex-mcp-gateway`（`:8090`）、`codex-task-ui-bff`（`:8081` / `:8080`）、SQLite・Git custody を配置します（リリースツリー `/usr/local/libexec/codex-homelab/<tree>/` によりアップグレードとロールバックが可能）。
- **K3s + Kueue / ワーカー実行**：`k3s-pod` モードでは専用 KVM K3s ワーカー VM 上で Kueue 制御付きのエフェメラル Pod として実行します（従来型の動的 LXC テンプレート 3900–3902 / クローン 3000–3899 経路も保持）。
- **前提環境**：Proxmox VE 9.x、ディレクトリ型ストレージ（`rootdir,images`、100 GB 以上の空き推奨）、管理ノード（Linux + Python 3.12 以上 + `git` + ホスト鍵を固定した root SSH、ビルド用 Go 1.27.5・Node.js 22・`bwrap`・`gpg`/`gpgv`・`xz`・`taskset`）、Proxmox 管理者トークン（`ansible@pve`）およびモデルルート。

### Proxmox ホストでの初回手動準備

1. 必要に応じて no-subscription APT リポジトリへ切り替える。
2. `rootdir,images` を許可したディレクトリストレージを用意する（`pvesm set local ...` または `pvesm add dir homelab-disks ...`）。
3. DHCP/NAT 付きブリッジを用意する。
4. `pveam update && pveam download local ubuntu-24.04-standard_24.04-2_amd64.tar.zst` でコンテナテンプレートを取得する。
5. Ansible 用オペレータートークン（`ansible@pve`）を発行して `vault.yml` へ格納し、管理ノードの `known_hosts` に Proxmox ホスト鍵を登録する。
6. `homelab_pve_ca_file` / `homelab_pve_ca_fetch: true` で検証済み SSH 越しに `/etc/pve/pve-root-ca.pem` を取得し、`homelab_pve_ca_sha256` を固定する。

## 初回ステップバイステップ手順（`deploy/ansible` で実行）

各コマンドには `-i inventory/<site>/hosts.yml` と Vault パスワード指定を付与します。

1. **管理ノード環境構築**：`make venv && make collections`（すべて sha256 検証）。
2. **インベントリ設定**：`inventory/example` を `inventory/<site>` にコピーして環境値を設定し、`vault.yml` を `ansible-vault encrypt` で暗号化。
3. **Proxmox 事前設定**：`ansible-playbook proxmox.yml -e homelab_pve_prereqs_mode=apply -e homelab_pve_create_controller_token=true`。
4. **常駐ゲスト作成**：`ansible-playbook guests.yml -e homelab_pve_root_steps=true`。
5. **K3s & Kueue 構築**：`ansible-playbook k3s-server.yml`。
6. **ビルド**：`ansible-playbook build.yml`（ステップ 3–6 は `ansible-playbook site.yml` でも一括実行可）。
7. **ワーカーイメージ作成（任意）**：`ansible-playbook worker-image.yml`（オフライン Gate G を自動検証）。
8. **ワーカーテンプレート（動的 LXC 経路のみ）**：`ansible-playbook worker-template.yml ...`。
9. **Controller スタック配置**：`ansible-playbook controller.yml`（`k3s-pod`、読み取り専用 UI、`homelab_install_ops_clis`、`homelab_custody_check_enabled`、`homelab_custody_prom_out`、`homelab_node_exporter_enabled`、`homelab_backup_enabled` に対応）。
10. **読み取り専用検証**：`ansible-playbook verify.yml` で `VERIFIED: N of N expected checks ran, all PASS` を確認。
11. **インテーク再開とテストタスク（任意）**：`controller.yml --tags intake -e homelab_controller_intake_paused=false` 後に `first-task.yml` を実行。

## 日次運用・`k3s-pod` / 監視 / バックアップ・検証

- **アップグレード / ロールバック**：`build.yml` + `controller.yml` または `-e homelab_release_tree=<旧ツリー>`。
- **インテーク一時停止 / 再開**：`controller.yml --tags intake -e homelab_controller_intake_paused=true`（または `false`）。
- **バックアップと復旧リハーサル**：`tools/ops/homelab-backup.sh --verify-restore` により `controller.sqlite` のオンライン `.backup`、custody アーカイブ、SHA-256 検証、`PRAGMA integrity_check`、`git fsck` を実施できます。
- **ヘルスチェックとコントラクトテスト**：Proxmox ホストでは `tools/ops/homelab-healthcheck.sh --k3s-vmid <vmid>` を、コントリビューター検証では `tests/provisioning/test_ansible_deploy.py` を実行してください。
