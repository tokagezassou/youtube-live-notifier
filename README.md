# youtube-live-notifier

YouTubeの「もあちの配信」チャンネル(https://www.youtube.com/@moa-ch1)の配信枠を監視し、Discordの「おともあちハウス」サーバーの「配信告知」チャンネルと Nostr に、次の3種類を通知する bot。

- **枠立て通知**：新しい配信予定枠ができたとき
- **配信開始通知**：予定枠の配信が始まったとき
- **リマインド通知**：前日以前に立てられた枠の配信当日の12時に、その日の配信があることを知らせる

## 構成

```
Cloud Scheduler ──(認証付きで定期呼び出し)──▶ Cloud Run
                                                  │
                                                  ├─▶ YouTube RSS（新着動画の取得）
                                                  ├─▶ YouTube Data API（枠の状態確認・配信予定の検索）
                                                  ├─▶ Firestore（検出済みの枠と通知状態の管理）
                                                  ├─▶ Discord Webhook（通知の送信）
                                                  └─▶ Nostr のリレー（通知の投稿。公開リレーと身内向けのリレー）
```

| 項目 | 内容 |
|---|---|
| Google Cloud プロジェクト | `youtube-live-notifier-test`（ID: `youtube-live-notifier-test`） |
| GitHub | `tokagezassou/youtube-live-notifier`|
| 実行環境 | Cloud Run（サービス名: `youtube-live-notifier` / リージョン: `asia-northeast1`） |
| 呼び出し | Cloud Scheduler（4ジョブ。下記「実行スケジュール」参照）。Cloud Run は認証必須で、Scheduler のサービスアカウントのみ起動可能 |
| データベース | Firestore（`youtube-live-notifier-db`） |
| 言語 | Go（バージョンは `go.mod` を参照） |
| コンテナ | `Dockerfile`（ビルド: golang-alpine / 実行: scratch、一般ユーザー（UID 10001）で実行） |

命名にtestが入っているのは、配信者に権限を譲渡して配信者環境で動かしてもらう想定だったため。実際には保守運用の観点から権限譲渡を行わずに、私の環境で動かし続けている。

package 構成、通知の判定ロジック、Firestore のデータ構造は [docs/design.md](docs/design.md) を参照。

## 実行スケジュール

YouTube Data API の利用枠に収めるため、取得方法ごとに間隔を分けている。

| ジョブ | 間隔 | 呼び出す処理 | 内容 |
|---|---|---|---|
| `youtube-live-notifier-trigger` | 1分ごと | `/check` → `CheckAndNotify` | RSS で新着を検出し、videos.list で枠の状態を確認して枠立て通知（監視を終えた後で別の日時の配信に使い回された枠も含む）。あわせて監視中の枠の配信開始を確認して開始通知 |
| `youtube-live-notifier-manual` | 30分ごと | `/check_by_search` → `SearchAndNotify` | search.list で配信予定を検索し、RSS で拾えなかった枠を補う |
| `youtube-live-notifier-refresh` | 1時間ごと | `/refresh` → `RefreshAndNotify` | 監視中の枠を videos.list で問い合わせ直し、配信予定時刻の更新、開始通知、監視の終了を行う |
| `youtube-live-notifier-remind` | 毎日12時 | `/remind` → `RemindTodayStreams` | 前日以前に立てられた今日の配信の枠を videos.list で確かめ直し、リマインド通知 |

### API 利用枠
既定の利用枠は次のとおりで、search.list とそのほかは別々に数える（2026年6月1日からの方式。[公式の説明](https://developers.google.com/youtube/v3/determine_quota_cost)）。太平洋時間の0時（日本時間の17時、夏時間の間は16時）にリセットされる。

| 利用枠 | 1日の上限 | この bot の消費 |
|---|---|---|
| search.list 専用 | 100回（1回につき1） | 48回 |
| そのほか（この bot では videos.list だけ） | 10,000ユニット（videos.list は1回1ユニット） | 最大で約3,000ユニット |

### 間隔を分けている理由
- **RSS** は API の利用枠を消費しないため、1分ごとに取得できる。
- **videos.list** は上限に余裕があるため、必要なときに毎分呼んでいる。1日の消費の内訳は次のとおり。
  - 毎分の新着チェック：最大1,440ユニット。新着候補（監視を終えた枠を含む）があるときに呼ぶ。監視を終えた枠が RSS に載っているので、ほぼ毎回になる。
  - search.list の後の新着チェック：最大48ユニット。
  - 毎分の開始チェック：最大1,440ユニット。配信予定時刻の前後（開始30分前〜250分後）の監視中だけ呼ぶので、実際は1つの枠につき最大でも約280ユニット。
  - 1時間ごとの定期確認：24ユニット。監視中の枠を50件までまとめて1回で問い合わせる。
  - 毎日12時のリマインド：1ユニット。候補の枠をまとめて1回で問い合わせる。
- **search.list** は1日100回までなので、30分ごと（1日48回）に抑えている。回数は取得する件数によらないが、結果の次のページを取得すると1回と数える。

間隔を変えるときは、search.list が1日100回、そのほかの合計が1日 10,000 ユニットを超えないか計算すること。Cloud Scheduler の再試行でも消費するので、余裕を持たせる。

## 環境変数

値はSecret Managerを参照。

| 変数名 | 内容 |
|---|---|
| `YOUTUBE_CHANNEL_ID` | 監視する YouTube チャンネルの ID |
| `YOUTUBE_API_KEY` | YouTube Data API キー |
| `DISCORD_WEBHOOK_URL` | 通知先の Discord Webhook URL |
| `DISCORD_ROLE_ID` | 通知でメンションする Discord ロールの ID |
| `NOSTR_SECRET_KEY` | Nostr に投稿するアカウントの秘密鍵（nsec 形式）。任意で、空なら Nostr には投稿しない（手元での動作確認のときは空にしておく） |
| `NOSTR_RELAYS` | Nostr の投稿先のリレーの URL。`wss://` の URL をカンマ区切りで並べる。`NOSTR_SECRET_KEY` を設定したときは必須 |
| `NOSTR_HASHTAGS` | Nostr の投稿に付けるハッシュタグ。カンマ区切りで並べる（例：`タグ1,タグ2`。先頭の `#` は付けても付けなくてもよい）。任意で、空なら付けない。`.env` では、スペースのあとの `#` からがコメントとして読まれて消える（`タグ1, #タグ2` は `タグ1,` になる）ので、`,` のあとにスペースを入れないか、`#` を付けずに書く |
| `GCP_PROJECT_ID` | Firestore に接続する Google Cloud プロジェクトの ID（`main.go` で読み込み） |
| `FIRESTORE_CREDENTIALS_PATH` | Firestore に接続するサービスアカウント鍵ファイルのパス（`main.go` で読み込み）。ローカル実行用で、Cloud Run では設定しない（未設定のときは実行環境のサービスアカウントで接続する） |
| `PORT` | 待ち受けポート（Dockerfile で 8080 を指定） |

ローカルでは `.env` に記述する。

## デプロイ

```
gcloud run deploy youtube-live-notifier \
  --project youtube-live-notifier-test \
  --source . \
  --region asia-northeast1 \
  --no-allow-unauthenticated \
  --set-secrets="GCP_PROJECT_ID=GCP_PROJECT_ID:latest,YOUTUBE_CHANNEL_ID=YOUTUBE_CHANNEL_ID:latest,DISCORD_ROLE_ID=DISCORD_ROLE_ID:latest,YOUTUBE_API_KEY=YOUTUBE_API_KEY:latest,DISCORD_WEBHOOK_URL=DISCORD_WEBHOOK_URL:latest,NOSTR_SECRET_KEY=NOSTR_SECRET_KEY:latest,NOSTR_RELAYS=NOSTR_RELAYS:latest,NOSTR_HASHTAGS=NOSTR_HASHTAGS:latest"
```

環境変数に変更が無いときには`--set-secrets=`の行は省略してよい。

`--project` は省略しない。省略すると gcloud で今選んでいるプロジェクトが使われ、ほかのプロジェクトを選んでいると、そちらにデプロイしようとしてしまう。

## 保守

### 自動チェック
- **govulncheck**（`.github/workflows/govulncheck.yml`）: 毎週金曜 19:00（日本時間）、main への push 時、PR の作成・更新時に実行（Actions タブから手動でも実行できる）。ソースコードと、Dockerfile でビルドした本番と同じバイナリの両方を検査する。脆弱性があると失敗し、メールで通知される。
- **Dependabot**（`.github/dependabot.yml`）: 毎週月曜に Go の依存・Docker イメージ・Actions の更新 PR を作成する。

### 通知が来たら
1. PR の govulncheck が緑であることを確認してマージ
2. 再デプロイ（Go はバイナリに組み込まれるため、デプロイしないと反映されない）