# 設計

package の構成、通知を判定する処理の流れ、Firestore のデータ、通知、YouTube API キーの扱い、ビルドと実行環境について書く。インフラ構成・実行スケジュール・API 利用枠の計算は [README.md](../README.md) を参照。

## package 構成と依存の向き

```
main.go ──▶ config, handler, usecase, youtube, discord, repository
handler ──▶ usecase
usecase ──▶ youtube, discord, repository, model
youtube ──▶ model
config, discord, repository, model ──▶ （リポジトリ内のほかの package には依存しない）
```

| package | 責務 | 主な外部依存 |
|---|---|---|
| `main.go` | 設定の読み込み、各クライアントの生成と組み立て、HTTP のルーティング、サーバーの起動 | godotenv |
| `config` | 環境変数の読み込みと検証（必須チェック、Webhook URL が `https://discord.com/...` か） | 標準ライブラリのみ |
| `handler` | HTTP リクエストを受けて usecase を呼び、結果を HTTP レスポンスにする | net/http |
| `usecase` | 通知の判定（新着の判定、配信開始の判定、監視をやめる判定、配信予定時刻を更新する判定、リマインドする判定）と通知文の組み立て | なし |
| `youtube` | YouTube RSS と YouTube Data API（videos.list / search.list）の呼び出し | net/http（RSS）、google.golang.org/api/youtube/v3（Data API） |
| `discord` | Discord Webhook への送信 | net/http |
| `repository` | Firestore への保存・取得・更新 | cloud.google.com/go/firestore、google.golang.org/grpc（Firestore のエラーの種類の判定） |
| `model` | package 間で受け渡すデータ型（`LiveInfo`）と配信状態の定数 | なし |

### 依存ルール

- Firestore（cloud.google.com/go/firestore）に依存するのは `repository` だけにする。DB を差し替えても影響を `repository` の中に収めるため。
- YouTube Data API の公式クライアント（google.golang.org/api/youtube/v3）に依存するのは `youtube` だけにする。
- YouTube・Discord との通信は `youtube`・`discord` に閉じ込める。`usecase` から直接 HTTP を呼ばない。
- `usecase` は net/http・cloud.google.com/go/firestore・google.golang.org/api/youtube/v3 を直接 import しない。HTTP の受け付けは `handler`、DB の操作は `repository`、外部 API の呼び出しは `youtube`・`discord` に置く。
- `model` はリポジトリ内のほかの package に依存しない。
- 環境変数を読むのは `main.go` と `config` だけにする。

## 処理の流れ

Cloud Scheduler から呼ばれる 4 つのエンドポイントがある。呼び出し間隔とその理由は [README.md の「実行スケジュール」](../README.md#実行スケジュール) を参照。

### `/check` → `CheckAndNotify`

新着チェックと開始チェックを、この順に続けて行う。

**新着チェック**（`checkNewStreams` → `processNewStreams`）

1. RSS からチャンネルの最新動画の一覧を取得する。
2. Firestore にすでにある動画 ID を除く。残りを新着候補とする。
3. 新着候補を videos.list でまとめて問い合わせ、状態（`liveBroadcastContent`）と配信予定時刻を取得する。
4. 次のどちらかに当てはまる枠だけを、Firestore にまだドキュメントがないときだけ作成する（`ShouldNotify = true`。`repository` の `Create`）。当てはまらないものは保存しないので、次回も新着候補になる。
   - 状態が `upcoming` で、配信予定時刻がある
   - 状態が `live`
5. 作成できた枠のうち、状態が `upcoming` なら枠立て通知を送る。ほかの処理が先に作成していたときは送らない（[通知の重複を防ぐ仕組み](#通知の重複を防ぐ仕組み) を参照）。`live`（見つけた時点で配信が始まっていた）なら枠立て通知は送らない。この枠は続く開始チェックで開始通知の対象になる。

**開始チェック**（`checkStreamStarted`）

1. Firestore から `ShouldNotify = true` の枠を取得する。
2. 配信予定時刻から 250 分を過ぎた枠は `ShouldNotify = false` にして監視をやめる。予定時刻がない枠は、保存した時刻（`CreatedAt`）から数える。
3. 配信予定時刻の 30 分前から 250 分後までの枠だけを videos.list で問い合わせる。予定時刻がない枠は毎回問い合わせる。
4. 問い合わせた結果に応じて次のようにする（`applyStatus`。定期確認と共通）。
   - `live`：`ShouldNotify = false` を保存してから開始通知を送る。ほかの処理が先に `false` にしていたときは送らない（[通知の重複を防ぐ仕組み](#通知の重複を防ぐ仕組み) を参照）。
   - `none`（ライブ配信ではなくなった）：`ShouldNotify = false` にして監視をやめる。
   - API の結果に含まれなかった（削除・非公開など）：何もしない。次回また問い合わせる。

監視時間帯の開始前側を 30 分前と短くしているのは、[定期確認](#refresh--refreshandnotify) で配信予定時刻を最新に保ち、予定よりかなり早く始まった配信も定期確認で拾えるため。開始チェックは毎分なので、少し早めに始まる程度ならそのまま拾える。開始後側（250 分後）は、開始したら問い合わせが止まるので、開始が大きく遅れても拾えるよう長くしている。

### `/check_by_search` → `SearchAndNotify`

search.list（`eventType=upcoming`、最大 10 件）で配信予定の枠を検索し、新着チェックと同じ `processNewStreams` に渡す。RSS で拾えなかった枠を補うためのもの。

### `/refresh` → `RefreshAndNotify`

枠の定期確認。監視中の枠の情報を最新に保つ。

1. Firestore から `ShouldNotify = true` の枠をすべて取得する（監視時間帯は見ない）。
2. まとめて videos.list で問い合わせる。
3. 問い合わせた結果に応じて次のようにする。
   - `upcoming` で、配信予定時刻が保存している値と違う：Firestore の `ScheduledStartTime` を更新する。問い合わせた結果に予定時刻がないときは更新しない。
   - `live`・`none`：開始チェックと同じ処理（`applyStatus`）を行う。予定よりかなり早く配信が始まり、開始チェックの監視時間帯の前だった場合も、ここで開始通知を送る。
   - API の結果に含まれなかった：何もしない。

### `/remind` → `RemindTodayStreams`

配信当日のリマインド。毎日 12 時に、前日以前に立てられた今日の配信の枠へリマインド通知を送る。

1. Firestore から `ShouldNotify = true` の枠を取得し、次の両方に当てはまる枠を候補にする（`remindCandidate`）。
   - まだリマインド通知を送っていない（`Reminded = false`）
   - 保存した時刻（`CreatedAt`）が前日以前（日本時間）
2. 候補をまとめて videos.list で問い合わせ、状態と配信予定時刻を取り直す。中止・延期された枠や、変わる前の予定時刻でリマインドしないため。
3. 状態が `upcoming` で、取り直した配信予定時刻が今日（日本時間）のまだ来ていない時刻の枠に、リマインド通知を送る（`remindScheduled`）。通知文の時刻は取り直した値で書く。`Reminded = true` を保存できてから送る（[通知の重複を防ぐ仕組み](#通知の重複を防ぐ仕組み) を参照）。
   - 予定時刻を過ぎてもまだ始まっていない枠には送らない。
   - API の結果に含まれなかった枠、`upcoming` でない枠、予定日が今日でなくなった枠には送らない。Firestore の予定時刻の更新や監視の終了はここでは行わず、開始チェックと定期確認に任せる。

「前日以前に立てられた」は、YouTube 側の公開日時（`publishedAt`）ではなく、bot が保存した時刻（`CreatedAt`）で判定している。`CreatedAt` は枠立て通知を送った時刻なので、同じ日に枠立て通知とリマインド通知を両方送らない、という目的にそのまま合うため。

リマインド通知は 1 つの枠に 1 回だけ送る。リマインドした後で予定が別の日に変わっても、変わった先の日にもう一度は送らない。

### 通知の重複を防ぐ仕組み

枠立て通知・開始通知・リマインド通知とも、Firestore への書き込みに成功してから通知を送る。書き込みに失敗したとき（書き込めたのに応答が届かずエラーになったときも含む）は通知を送らない。通知の送信に失敗しても再送はしない。同じ通知を 2 回送るよりは、取りこぼしを許す作り。

どの通知も、「Firestore の状態を変えられた処理だけが通知を送る」ようにしている。同じ枠を複数の処理が同時に扱うことがあるため。

- 毎分の `/check` と 30 分ごとの `/check_by_search` は、どちらも毎時 0 分・30 分に動く。`/check` の処理が 1 分を超えると、次の `/check` とも重なる。
- Cloud Scheduler は、エラー（500）を返した呼び出しを再試行することがある。再試行では、前の実行で通知した枠をもう一度扱う。

枠立て通知では、新着の保存を、ドキュメントがないときだけ作成する書き方（Firestore の `Create`）にしている。作成できたときだけ枠立て通知を送り、すでにあれば送らない。ドキュメントがあっても上書きする書き方（`Set`）だと、同時に同じ新着を見つけた処理が両方とも保存に成功して、枠立て通知が 2 回送られる。また、開始通知を送って `ShouldNotify` を `false` にした枠を `true` に戻してしまい、開始通知も 2 回送られるおそれがある。

開始通知では、`ShouldNotify` を `false` にする処理（`repository` の `StopNotify`）を Firestore のトランザクションにしている。「まだ `true` なら `false` にする」を 1 回の操作で行い、`false` にできたときだけ開始通知を送る。定期確認と毎分の開始チェックが同時に動き、同じ枠を `live` と判定することがあるため。トランザクションでないと、両方が `false` を保存して、開始通知が 2 回送られる。

リマインド通知では、`Reminded` を `true` にする処理（`repository` の `MarkReminded`）を、`StopNotify` と同じくトランザクションにしている。「まだ `false` なら `true` にする」を 1 回の操作で行い、`true` にできたときだけリマインド通知を送る。Cloud Scheduler が再試行したときに、同じ枠に 2 回送らないため。

定期確認で予定時刻を更新するとき（`UpdateScheduledStartTime`）は、`ScheduledStartTime` だけを書き換える。ドキュメント全体を保存し直すと、同時に `false` にされた `ShouldNotify` を `true` に戻してしまうおそれがあるため。

## Firestore のデータ

- データベース：`youtube-live-notifier-db`（[repository/firestore.go](../repository/firestore.go) に固定で書いている）
- コレクション：`streams`。ドキュメント ID は YouTube の動画 ID。
- ドキュメントの中身は `repository.StreamDocument` をそのまま保存したもの。

| フィールド | 内容 |
|---|---|
| `ID` | 動画 ID |
| `Title` | 動画のタイトル |
| `URL` | 動画の URL |
| `ScheduledStartTime` | 配信予定時刻（ない場合はゼロ値）。定期確認（`/refresh`）で最新の値に更新する |
| `ShouldNotify` | `true` の間は開始チェックと定期確認の監視対象 |
| `CreatedAt` | 保存した時刻。リマインド通知の「前日以前に立てられた」の判定にも使う |
| `Reminded` | 配信当日のリマインド通知を送ったか。このフィールドを足す前に保存したドキュメントにはないが、読み込むと `false` になる |

- `streams` にドキュメントがある動画は「検出済み」として、新着候補から外れる。
- ドキュメントを削除する処理はない。
- `StreamDocument` には Firestore 用のタグを付けていないので、Go のフィールド名がそのまま Firestore のフィールド名になる。フィールド名を変えると既存のデータと合わなくなる（`ShouldNotify` はクエリでも名前を指定している）。

## 通知

- Discord Webhook で送る。送信者名とアイコンは [discord/discord.go](../discord/discord.go) で指定している。
- アイコンは GitHub の main ブランチにある [assets/bot_icon.jpg](../assets/bot_icon.jpg) を raw URL で参照している。このファイルを移動・削除すると、通知のアイコンが表示されなくなる。
- 通知の先頭で `DISCORD_ROLE_ID` のロールをメンションする。
- 枠立て通知とリマインド通知の配信予定時刻は日本時間で書く。時刻はちょうどの時なら「H時」、それ以外は「H:MM」。
  - 枠立て通知では時刻の前に日付を付ける。当日なら「今日の」、それ以外は「M/D(曜)の」。
  - リマインド通知は当日の配信だけに送るので、日付を付けない。
- 通知の文面は [usecase/usecase.go](../usecase/usecase.go) に書いている。

## YouTube API キーの扱い

YouTube Data API は API キーで認証する。エラーはそのままログに出るので、キーがログに残らないよう、`youtube` パッケージで次のようにしている。

- **通信エラーからキー入りの URL を外す**：公式クライアントは送信時に、リクエスト URL のクエリへ `key=<API キー>` を付ける。このときリクエストを浅くコピーしているため、元のリクエストの URL にもキーが入る。net/http は通信エラー（タイムアウト・接続失敗など）のとき、この URL を含む `*url.Error` を返す。そのため `wrapErr` で `*url.Error` から URL を外し、中のエラーだけを残している。
- **念のためキーの文字列も伏せる**：ほかの経路でエラーメッセージにキーが入った場合に備えて、`wrapErr` は最後にキーの文字列を `***` に置き換える。
- **API がエラーを返したとき**（利用枠切れ、キーが無効など）：このエラー（`googleapi.Error`）には URL が入らない。`wrapErr` はこれを `%w` で包むので、呼び出し側で `errors.As` を使ってステータスコードや理由を取り出せる。
- **OpenTelemetry の計測を外す**：公式クライアントは既定で OpenTelemetry の計測を組み込んでいて、その計測はキーを付けた後のリクエストを扱う。トレースを有効にするとキー入りの URL が記録されるおそれがあるので、`option.WithTelemetryDisabled()` で外している。このアプリはトレースを使っていない。
- **ライブラリのデバッグログ**：環境変数 `GOOGLE_SDK_GO_LOGGING_LEVEL` を設定したときだけ出る。記録する URL はキーを付ける前のものなので、キーは入らない。

ここに書いたライブラリの動作は google.golang.org/api v0.317.0 で確かめたもの。ライブラリの更新で動作が変わっても気づけるよう、エラーにキーが入らないことを [youtube/youtube_test.go](../youtube/youtube_test.go) の `TestAPIErrorsDoNotContainKey` で確かめている。

## ビルドと実行環境

- Cloud Run 上で、[Dockerfile](../Dockerfile) でビルドしたコンテナとして動く。
- デプロイ（`gcloud run deploy --source .`）では、ソースを Cloud Build にアップロードして、そこでイメージをビルドする。
  - **アップロードするファイル**：`.gcloudignore` がないので、gcloud は `.gitignore` に書かれたファイルを除いてアップロードする。
  - **Cloud Build のビルダー**：Cloud Build は Docker の旧方式のビルダーでビルドする。手元の Docker や GitHub Actions は新方式（BuildKit）なので、Dockerfile や `.dockerignore` の書き方によっては、手元では通るのに Cloud Build では失敗することがある。Dockerfile や `.dockerignore` を変えたら、手元で `DOCKER_BUILDKIT=0` を付けて旧方式でもビルドできることを確かめる。
- [.dockerignore](../.dockerignore) では、`.env`・ルートの JSON ファイル（サービスアカウント鍵）・`.git` をビルドに渡さないようにしている。手元で `docker build` したときに、秘密情報がビルド環境にコピーされないようにするため。
  - 除外するものを並べる書き方にしている。「`*` ですべて除外し、`!` で必要なものだけ戻す」書き方は、旧方式のビルダーではサブディレクトリのファイルを戻せず、ビルドが失敗する（実際に一度、これでデプロイに失敗した）。
- **秘密情報のファイルを増やすときは、`.gitignore` と `.dockerignore` の両方に追加する。**
  - `.gitignore`：コミットしないためと、デプロイ時に Cloud Build へアップロードしないため。
  - `.dockerignore`：手元でビルドしたときに、ビルド環境へ持ち込まないため。
  - 今の書き方では、`.env` とルートの `*.json` 以外の名前のファイルは自動では除外されない。
- 実行イメージは `scratch`（中身が空のイメージ）なので、OS の CA 証明書もタイムゾーン情報もない。そのため、次の 2 つを Dockerfile で用意している。手元では OS のものが使われるので、どちらかを外しても手元では問題が出ず、本番でだけおかしくなる。
  - CA 証明書：ビルド用イメージ（golang の alpine 版）の `/etc/ssl/certs/ca-certificates.crt` を、実行イメージの同じ場所にコピーしている。外すと HTTPS 通信がすべて証明書の検証エラーで失敗する。ビルドのたびに最新のビルド用イメージから取り込まれるので、手動で更新する必要はない。
  - タイムゾーン情報：`go build -tags timetzdata` でバイナリに埋め込んでいる。外すと `TZ=Asia/Tokyo` が効かず、ローカル時刻（ログの時刻など）が UTC になる。通知文の時刻は `usecase` で日本時間に変換しているので影響しない。
- CA 証明書は、以前は `golang.org/x/crypto/x509roots/fallback` でバイナリに埋め込んでいた。このモジュールには日付入りの仮のバージョンしかなく、Dependabot が親の `golang.org/x/crypto` のバージョン番号と取り違えて更新に失敗し、Go の依存の更新 PR がすべて止まったため、今の方法に変えた。
