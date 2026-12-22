# Shoka

SMB 共有に保存した電子書籍 (EPUB / PDF) を、ユーザー毎に OPDS 1.2 カタログとして配信するサーバーです。iOS の ComicShare での利用を想定しています。

- ユーザー認証は OIDC。OPDS クライアント用には、ブラウザで発行する「アプリパスワード」による Basic 認証を使います。
- 各ユーザーが自分の SMB 共有 (接続情報もユーザー毎) を Web 画面から登録します。ライブラリはユーザー間で完全に分離されます。
- 登録した共有を再帰的にスキャンし、EPUB / PDF のメタデータ (タイトル・著者・シリーズ・タグ) と表紙を抽出します。
- カタログはフォルダ構造ではなく、メタデータ (最近追加 / 読みかけ / 未読 / すべて / 著者 / シリーズ / タグ / 検索) で分類します。

## 構成

| パス | 内容 |
| --- | --- |
| `/` , `/settings/...` | 管理画面 (OIDC ログイン必須) |
| `/auth/login`, `/auth/callback` | OIDC ログイン |
| `/opds` | OPDS カタログ (Basic 認証: OPDS ユーザー名 + アプリパスワード) |
| `/device` | 端末に表示されたコードを入力して接続を承認する画面 (OIDC ログイン必須) |
| `/api/device/code`, `/api/device/token` | 端末向けのコード接続 API (認証なし) |
| `/healthz` | ヘルスチェック |

データは `DATA_DIR` 配下に保存されます。

- `shoka.db`: SQLite (ユーザー、セッション、アプリパスワードのハッシュ、ソース設定、書籍メタデータ)
- `covers/<user_id>/`: 表紙とサムネイルのキャッシュ
- `cache/pdf/`, `cache/pages/`: ページ配信用の PDF と圧縮済みページ画像のキャッシュ (削除しても再生成されます)

## 設定 (環境変数)

| 変数 | 必須 | 既定値 | 説明 |
| --- | --- | --- | --- |
| `BASE_URL` | ✓ | | 外部から見た URL (例: `https://shoka.example.com`)。https なら Cookie に Secure を付与 |
| `SECRET_KEY` | ✓ | | 32 byte の base64 (`openssl rand -base64 32`)。SMB パスワードの暗号化に使用。**紛失すると登録済みソースのパスワードを再入力する必要があります** |
| `OIDC_ISSUER` | ✓ | | OIDC Issuer URL |
| `OIDC_CLIENT_ID` | ✓ | | クライアント ID |
| `OIDC_CLIENT_SECRET` | | | クライアントシークレット (パブリッククライアントなら不要。PKCE は常に使用) |
| `OIDC_SCOPES` | | `openid,profile,email` | 要求するスコープ (グループを使う場合は IdP に応じて追加) |
| `ALLOWED_EMAILS` | ※ | | 利用を許可するメールアドレス (カンマ区切り)。`email_verified=false` のものは拒否 |
| `ALLOWED_GROUPS` | ※ | | 利用を許可するグループ (カンマ区切り) |
| `GROUPS_CLAIM` | | `groups` | グループのクレーム名 |
| `SMB_ALLOWED_HOSTS` | | (制限なし) | ユーザーが登録できる SMB ホストの許可リスト。設定を強く推奨 |
| `LISTEN_ADDR` | | `:8080` | 待ち受けアドレス |
| `DATA_DIR` | | `./data` | データディレクトリ |
| `SCAN_INTERVAL` | | `1h` | 定期スキャンの間隔 |
| `SCAN_WORKERS` | | `4` | メタデータ抽出の同時実行数 |
| `SESSION_TTL` | | `168h` | ブラウザセッションの有効期間 |
| `CORS_ALLOWED_ORIGINS` | | (無効) | `/opds` へのブラウザからのアクセスを許可するオリジン (カンマ区切り、例: `https://reader.example.com`)。ブラウザで動く OPDS リーダーから使う場合に設定。詳細は「ブラウザ版リーダーから使う (CORS)」を参照 |
| `TRUST_PROXY_HEADERS` | | `false` | `X-Forwarded-For` をレートリミットのクライアント IP 判定に使う |
| `LOG_LEVEL` | | `info` | `debug` でアクセスログを出力 |
| `PAGE_CACHE_MAX_MB` | | `1024` | 圧縮済みページ画像 (`pseQuality`) のディスクキャッシュ上限 (MiB)。`0` でキャッシュと先読みを無効化 |
| `PAGE_PREFETCH` | | `10` | 圧縮配信時に、閲覧中ページの後ろを何ページ先読みして圧縮しておくか。`0` で無効 |
| `PAGE_PREFETCH_PARALLEL` | | `0` (自動) | 先読みで同時に圧縮するページ数の上限 (サーバー全体)。`0` なら CPU 数 (最大 4)。1 冊の中でもこの数まで並列に圧縮します |

※ `ALLOWED_EMAILS` と `ALLOWED_GROUPS` のどちらかは必須です。

IdP 側ではリダイレクト URI に `${BASE_URL}/auth/callback` を登録してください。

## 起動

```bash
docker compose -f compose.example.yaml up -d --build
```

PDF のメタデータ抽出と表紙生成に poppler-utils (`pdfinfo`, `pdftoppm`)、JPEG XL / AVIF 表紙の変換に `libjxl-tools` (`djxl`, `jxlinfo`) / `libavif-bin` (`avifdec`)、圧縮配信の WebP 出力に `webp` (`cwebp`) を使います。Docker イメージには同梱済みです。ローカルで直接動かす場合は必要に応じてインストールしてください。

```bash
go run ./cmd/shoka
```

## 使い方

1. ブラウザで `BASE_URL` を開き、OIDC でログインします。
2. 「ライブラリ」で SMB 共有を登録します (サーバー、共有名、共有内のフォルダ、ユーザー名、パスワード)。保存時に接続テストを行い、成功するとバックグラウンドでスキャンが始まります。
3. 「アプリパスワード」で端末用のパスワードを発行します (表示は発行時の 1 回のみ)。
4. ComicShare で OPDS サーバーを追加し、URL `${BASE_URL}/opds`、ユーザー名 (画面に表示される OPDS ユーザー名)、アプリパスワードを入力します。

## コードで端末を接続する

Meta Quest のように文字入力が手間な端末向けに、アプリパスワードを手で入れずに接続する方法があります。OAuth 2.0 Device Authorization Grant (RFC 8628) と同じ流れです。

1. 端末のアプリが `POST /api/device/code` (フォーム `client_name`) を呼び、`user_code` (例: `BCDF-GHJK`) と `verification_uri` を画面に出します。
2. 利用者が PC やスマホで `${BASE_URL}/device` を開き (未ログインなら OIDC でログイン)、コードを入力して「接続する」を押します。このとき、その端末用のアプリパスワード (名前の末尾が「(コードで接続)」) が発行されます。
3. 端末は `POST /api/device/token` (フォーム `device_code`) を `interval` 秒ごとに呼びます。承認前は `400 {"error":"authorization_pending"}`、承認後は `200 {"opds_url", "username", "password"}` を 1 回だけ返します。

| 項目 | 内容 |
| --- | --- |
| 有効期限 | 10 分。認可待ちはメモリにだけ保持するので、再起動すると端末はやり直しになります |
| 応答の `error` | `authorization_pending`, `slow_down` (間隔が短すぎる), `expired_token` (期限切れ・受け取り済み), `access_denied` (拒否された) |
| 制限 | コードの発行は IP 毎に 10 分間で 30 回まで。コードの入力ミスはユーザー毎に 10 分間で 10 回まで |

`CORS_ALLOWED_ORIGINS` を設定している場合は、この 2 つの API にも同じオリジンで CORS ヘッダーを付けます (プリフライトは `POST` を許可)。

コードは 20 種類の英大文字 8 桁 (約 2.6 × 10^10 通り) で、入力はログイン済みのユーザーに限られます。端末を使わなくなったら、「アプリパスワード」から失効させてください。

## ブラウザ版リーダーから使う (CORS)

別オリジンの Web アプリ (Meta Quest のブラウザで動くリーダーなど) から `fetch` で `/opds` を読む場合は、`CORS_ALLOWED_ORIGINS` にそのアプリのオリジンを設定します。

- 対象は `/opds` 配下と、コードで接続する API (`/api/device/code`, `/api/device/token`) です。管理画面には CORS ヘッダーを付けません。
- オリジンは完全一致で比較します (`*` やサブドメインのワイルドカードは不可)。既定ポート (`:443` / `:80`) と末尾の `/` は無視します。
- 認証はアプリパスワードを `Authorization: Basic ...` ヘッダーで送ってください。Cookie は使わないため `Access-Control-Allow-Credentials` は返しません (`credentials: "include"` は不要です)。
- プリフライト (`OPTIONS`) は認証なしで応答し、`Authorization` と `Range` ヘッダーを許可します。401 / 429 にも CORS ヘッダーを付けるので、認証失敗をアプリ側で判別できます。
- `Content-Disposition`, `Content-Range`, `Accept-Ranges`, `WWW-Authenticate`, `Retry-After` をアプリから読めるようにしています。

## OPDS URL のオプション

OPDS URL に `/opds/pse/<オプション>` 形式でトークンをハイフン区切りで指定すると、ページ配信 (OPDS-PSE) の方式を変えられます。指定した値はカタログ内のすべてのリンクにパスとして引き継がれるため、検索時などにクエリパラメータを落とすクライアントでも維持されます。ログイン後のホーム画面からチェックボックス等で URL を作成できます。

| トークン | 種類 | 説明 |
| --- | --- | --- |
| `low` / `medium` | 画質 (品質) | ページ画像を縮小・再圧縮して配信します (モバイル回線向け)。`low` は長辺 1600px・品質低め、`medium` は長辺 2048px・品質中程度。`webp` を併記すると JPEG より小さい WebP で配信します |
| `avif` / `jxl` / `webp` | 無変換形式 (複数可) | 指定した形式のページ画像を JPEG に変換せずそのまま配信します。クライアントが対応している場合のみ指定してください |

圧縮したページはサーバーにキャッシュされ、本を開くと後続ページも先読みして圧縮しておくため、2 ページ目以降は待たずに表示されます。元画像の方が小さい場合は元画像をそのまま返します。

モバイル回線用には、ComicShare に同じサーバーをもう 1 つ登録し、URL を `${BASE_URL}/opds/pse/low` (WebP 対応なら `${BASE_URL}/opds/pse/low-webp`) にしておくと Wi-Fi 用と使い分けられます。

※ 従来のクエリパラメータ形式 (`${BASE_URL}/opds?pseQuality=low&pseFormats=webp`) も後方互換として引き続き受け付けます (返却するカタログ内のリンクは `/opds/pse/...` 形式で発行されます)。

## メタデータ

- **EPUB**: OPF の `dc:title` / `dc:creator` (著者のみ、`file-as` を並べ替えに使用) / `dc:subject` (タグ) / `dc:publisher` / `dc:date` / `dc:language` / `dc:description`。シリーズは EPUB3 の `belongs-to-collection` または Calibre の `calibre:series`。表紙は `cover-image` → `<meta name="cover">` → 名前に cover を含む画像 → 先頭の画像の順に探します。
- **PDF**: 文書情報辞書の Title / Author (`;` `、` 区切り) / Keywords (タグ) / Subject。PDF はメタデータが空のことが多く、その場合はファイル名をタイトルとし、著者・タグなしで登録されます。表紙は 1 ページ目を画像化します。

## セキュリティ上の注意

- SMB パスワードは AES-256-GCM で暗号化して保存します (鍵は `SECRET_KEY`)。読み取り専用の SMB アカウントを使ってください。
- アプリパスワードは 160bit の乱数で、DB には SHA-256 ハッシュのみ保存します。Basic 認証の失敗が IP 毎に 10 分間で 20 回を超えると一時的に拒否します。
- ユーザーは任意のホストへの SMB 接続をサーバーに行わせられるため、`SMB_ALLOWED_HOSTS` で接続先を限定することを推奨します。
- 必ず HTTPS 終端のリバースプロキシ配下で運用してください (Basic 認証のため)。

## 開発

```bash
go test ./...
golangci-lint run ./...
```

## CI / リリース

| ワークフロー | 内容 |
| --- | --- |
| `ci.yml` | lint (golangci-lint, `go mod tidy` 差分, govulncheck)、テスト (`-race`)、コンテナイメージのビルドと起動確認 |
| `release-please.yml` | main への push で Release PR (CHANGELOG とバージョン) を作成・更新。マージされると `vX.Y.Z` タグと Draft Release を作成 |
| `release.yml` | タグ push で CI を再実行し、静的バイナリ (linux amd64 / arm64) と `ghcr.io/negineri/shoka` のマルチアーキテクチャイメージを公開して Release を公開 |
| `renovate.yml` | 依存 (Go モジュール、GitHub Actions、Dockerfile、Go ツールチェーン) の自動更新 |

コミットメッセージは [Conventional Commits](https://www.conventionalcommits.org/) に従います (`feat:` でマイナー、`fix:` でパッチ、1.0 未満の破壊的変更はマイナー)。

`release-please.yml` と `renovate.yml` は GitHub App のトークンを使います。リポジトリの Environment `renovate` に `RENOVATE_APP_CLIENT_ID` と `RENOVATE_APP_PRIVATE_KEY` を設定してください。

## 既知の制約

- ダウンロード毎に SMB 接続を張ります (接続プールなし)。
- ファイルを移動・リネームすると別の書籍として再登録されます (ID はパス単位)。
- 管理画面のスキャン状況は自動更新されません (再読み込みで更新)。
