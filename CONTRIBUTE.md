# Contributing to Shoka

Shoka へのコントリビューションガイドです。

## プルリクエストとマージのルール

- `main` ブランチは保護されており直接 push できません。トピックブランチを作成し、Pull Request 経由で変更を提出してください。
- マージ前に CI の必須チェック (`lint`, `test`, `smb`, `docker`) がすべて通過している必要があります。
- マージは **Squash and merge** を前提としています。

## コミットメッセージと PR タイトル (Conventional Commits)

本リポジトリは [Release Please](https://github.com/googleapis/release-please) を用いて、バージョン採番・`CHANGELOG.md` の更新・リリース作成を自動化しています。

Squash and merge 時は **PR タイトルが `main` のコミットメッセージになる** ため、**PR タイトルとコミットメッセージは必ず [Conventional Commits](https://www.conventionalcommits.org/) 形式にしてください**。

```text
<type>(<optional scope>): <description>
```

例:
- `feat(opds): add CORS support for browser-based readers`
- `fix(meta): handle empty cover image in EPUB`
- `docs: add CONTRIBUTE.md`

### タイプとリリースへの影響

`release-please-config.json` の設定に基づき、各タイプは以下のように扱われます。

| タイプ | 用途 | バージョンへの影響 | CHANGELOG 掲載 |
| --- | --- | --- | --- |
| `feat` | 新機能追加 | マイナー (0.x → 0.y.0) | Features |
| `fix` | バグ修正 | パッチ (0.x.y → 0.x.z) | Bug Fixes |
| `perf` | パフォーマンス改善 | パッチ | Performance Improvements |
| `security` | セキュリティ修正 | パッチ | Security |
| `deps` | 依存関係の更新 | パッチ | Dependencies |
| `revert` | 変更のリバート | パッチ | Reverts |
| `docs` | ドキュメントのみの変更 | なし | 非掲載 |
| `refactor` | 仕様変更を伴わないリファクタリング | なし | 非掲載 |
| `test` | テストの追加・修正 | なし | 非掲載 |
| `ci` | CI / ワークフロー設定の変更 | なし | 非掲載 |
| `chore` | その他の雑務・ビルド設定など | なし | 非掲載 |

※ 1.0 未満の破壊的変更 (`feat!:` / `BREAKING CHANGE:`) は `bump-minor-pre-major: true` によりマイナーバージョンアップとなります。

### PR タイトルを誤ってマージしてしまった場合のリカバリ

PR タイトルが Conventional Commits 形式でないまま Squash and merge した場合、Release Please がその変更を無視します。履歴を書き換えずに対処するには、以下の手順で上書きできます。

1. マージ済みの PR の本文 (Description) に以下を追記して保存する:
   ```text
   BEGIN_COMMIT_OVERRIDE
   feat(scope): 正しい Conventional Commits 形式のメッセージ
   END_COMMIT_OVERRIDE
   ```
2. GitHub Actions の `Release-please` ワークフローを手動実行 (`workflow_dispatch`) する。

## ローカルでの開発・検証

PR 作成前に以下を実行し、エラーや差分が出ないことを確認してください。

```bash
go mod tidy
go vet ./...
golangci-lint run ./...
go test -race -count=1 ./...
```

- PDF・画像変換に関するテストをすべて実行するには、`poppler-utils` (`pdfinfo`, `pdftoppm`)、`libjxl-tools` (`djxl`, `jxlinfo`)、`libavif-bin` (`avifdec`) が必要です。
- 実際の Samba サーバーに対する結合テスト (`SHOKA_REQUIRE_SMB=1`) は CI の `smb` ジョブで自動実行されます。

## リリースフロー

1. `main` への push で `release-please.yml` が実行され、Release PR (`chore: release X.Y.Z`) が自動で作成・更新されます。
2. Release PR をマージすると、`vX.Y.Z` タグと Draft Release が作成されます。
3. タグ push をトリガーに `release.yml` が実行され、CI 再検証ののちバイナリ (linux amd64 / arm64) とコンテナイメージ (`ghcr.io/negineri/shoka`) を公開し、Draft Release を公開状態にします。
