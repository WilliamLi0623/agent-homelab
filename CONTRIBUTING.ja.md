[English](CONTRIBUTING.md) · [简体中文](CONTRIBUTING.zh-CN.md) · [繁體中文](CONTRIBUTING.zh-TW.md) · **日本語** · [한국어](CONTRIBUTING.ko.md)

# コントリビュートガイド

Agent Homelab は 1 名のメンテナによって開発されている実験的なプロジェクトです。Issue や Pull Request は歓迎しますが、サポートの保証はなく、レビューは時間の許す範囲で行われます。着手前に[公開概要](README.ja.md)と[セキュリティポリシー](SECURITY.md)をお読みください。採用されている設計では Hermes Kanban がスケジューリングを担い、保存されている初期の Controller コード、サービスユニット、ブートストラップスクリプトはアーカイブであり、新規構築の経路ではありません。

ホームラボ環境、プロバイダーへのログイン、個人 CLI プロファイル、デプロイラッパーのいずれも使わずにソースのビルドとテストを行えます。前提条件は[ソースブートストラップガイド](docs/development/bootstrap.md)にまとめています。ソーステストの合格は、実機での強制適用、認証付きツール利用、アカウント隔離、または導入準備完了を証明するものではありません。

## フォークからのコントリビュート手順

1. リポジトリをフォークし、`main` からトピックブランチを作成します。
2. 振る舞いを変更する場合は、先に失敗する回帰テストを追加してから修正してください。`gofmt` は変更した Go ファイルのみに実行してください。
3. リポジトリのルートからマージゲートを実行します：

   ```sh
   go build ./...
   go vet ./...
   go test ./... -count=1
   git diff --check
   bash scripts/check-public-hygiene.sh
   python3 -m venv .venv && .venv/bin/pip install --require-hashes -r tests/requirements.txt
   go run ./cmd/contract-runner -python .venv/bin/python
   ```

   契約テストには `tests/requirements.txt` に固定されたパッケージが必要であり、CI も同じ手順で導入します（[docs/ci.md](docs/ci.md) を参照）。

   UI を変更した場合は `npm --prefix ui ci --no-audit --no-fund`、`npm --prefix ui test -- --run`、`npm --prefix ui run build` も実行してください。`scripts/` 配下を変更した場合は `bash scripts/test-check-scripts.sh` も必要です。Linux 固有の挙動は Linux 上でテストしてください。

   ローカル環境での注意点：`internal/sessionruntime` テストは `PATH` 上の OpenSSH `ssh-keygen` を必要とします。一部のテストは一時ディレクトリ配下に約 100 バイト制限のある Unix ソケットを作成するため、スペースを含まない短い `TMPDIR`（例：`TMPDIR=/tmp/ah`、モード `0755`）を指定し、`umask 022` で実行してください。`AF_UNIX path too long` や `ssh-keygen` 不在のエラーは製品不具合ではなく環境側の問題です。
4. `main` 宛に Pull Request を作成し、変更内容、実行コマンドと結果（スキップや失敗を含む）を記載してください。1 つの Pull Request に 1 つのトピックを保ってください。

CI は GitHub ホストランナー上で動作します。フォークからの Pull Request は、開始前にメンテナが diff を確認して承認する必要があり、`.github/`、`scripts/`、テスト、ビルド入力を含む変更は承認されるまでチェックが pending になりますが想定どおりの動作です。

ドキュメントのみの変更では新規テストは不要ですが、正確性、相対リンク、プレースホルダー、記載したコマンドの実在を必ず確認してください。

## コミット要件

CI は Pull Request 内の全コミットの author と committer のメールアドレスを検証します（`scripts/check-commit-identity.sh`）。そのためコミットには GitHub の noreply アドレス（Settings > Emails で "Keep my email addresses private" を有効にすると表示）を自身の数値 ID とログイン名で設定してください：

```sh
git config user.email "12345678+your-login@users.noreply.github.com"
```

同じチェックはコミットメッセージ本文内の他のメールアドレスも拒否するため、`Signed-off-by` や `Co-authored-by` トレーラーに個人アドレスを含めないでください。既存コミットを直す場合は noreply アドレスで amend または rebase し、フォークのブランチへ強制プッシュしてください。

署名付きコミットは歓迎しますが外部コントリビューターに必須ではなく、Developer Certificate of Origin のサインオフも不要です。Pull Request を開くことで、追加条件なしに [Apache License, Version 2.0](LICENSE) と [MIT License](LICENSE-MIT) の双方に基づく貢献ライセンスに同意したものとみなされます。

## 認証情報とプライベート情報

ローカルの合成テストには本番・モデル認証情報は不要です。`example.invalid`、`192.0.2.0/24`、`<user>`、`<home>`、`<repo-root>` などのドキュメント用の値を使ってください。実際のトポロジー、認証情報の配置場所、アカウントメール、トークン、デバイスコードはソース・ログ・コミットメッセージ・Pull Request 本文に入れないでください。漏洩の疑いがある場合は [SECURITY.md](SECURITY.md) に従い、場所と分類のみを非公開で報告してください。

## メンテナとエージェントのワークフロー

メンテナは複数の AI コーディングエージェントを用いて本プロジェクトを開発しています。エージェント向けの作業指示は [AGENTS.md](AGENTS.md) に、メンテナの状況・判断・オープンゲートは[プロジェクトボード](docs/CURRENT_STATE.md)に記載しています。外部からの Pull Request にこれらを使う必要はありませんが、一部ドキュメントが内部記録のような文体である理由の背景となっています。

ワークフロー内の役割は以下のとおりです：

| 役割 | 責務 |
| --- | --- |
| Implementer | 専用の worktree で割り当て範囲を担当する単一ライター。実装・検証し、正確な候補コミットを返す。 |
| Orchestrator | 重複しない作業面の割り当て、依存解消、引き継ぎ検証、ボード維持を担う。 |
| Independent reviewer | 他者が作成した不変の SHA または範囲を読み取り専用でレビューし、候補を編集せずに所見を記録する。 |
| Verifier / runtime operator | 明示的に許可された環境内で、レビュー済みソースと成果物ハッシュにテストまたは導入証跡を紐づける。 |
| Owner | アーキテクチャ、認証情報、権限を決定し、最終マージ・公開・実機操作ゲートを保持する。 |

候補はレビュー前に凍結され、レビューには完全なベースおよびコミット SHA、範囲、変更ファイル、コマンド、終了コード、環境、既知のギャップを明記します。候補が変更された場合は再レビューが必要です。レビュアーは主ツリーを編集せず、ファイル書き込みを伴うテストは別の一時コピーで実行します。P0/P1 所見、不変条件違反、必須ゲートの失敗は統合をブロックし、取得不能な証跡は pending のまま残ります。引き継ぎ・レビュー・検証書式は [AGENTS.md](AGENTS.md) にあります。メンテナのコミットはデプロイ設定の署名者と noreply アイデンティティも併用します（[コミット署名ガイド](docs/development/git-signing.md)参照）。

ソースチェックの通過やレビュー承認だけでは公開・デプロイ権限は付与されません。別個の証跡およびオーナーゲートは[リリースチェックリスト](docs/release-checklist.md)に記録されています。
