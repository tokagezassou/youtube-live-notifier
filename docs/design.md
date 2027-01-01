# 設計

package の構成、通知を判定する処理の流れ、Firestore のデータ、通知（Discord・Nostr）、YouTube API キーと Nostr の秘密鍵の扱い、ビルドと実行環境について書く。インフラ構成・実行スケジュール・API 利用枠の計算は [README.md](../README.md) を参照。

## package 構成と依存の向き

```
main.go ──▶ config, handler, usecase, youtube, discord, nostr, repository
handler ──▶ usecase
usecase ──▶ youtube, discord, nostr, repository, model
youtube ──▶ model
config, discord, nostr, repository, model ──▶ （リポジトリ内のほかの package には依存しない）
```

| package | 責務 | 主な外部依存 |
|---|---|---|
| `main.go` | 設定の読み込み、各クライアントの生成と組み立て、HTTP のルーティング、サーバーの起動 | godotenv |
| `config` | 環境変数の読み込みと検証（必須チェック、Webhook URL が `https://discord.com/...` か、Nostr のリレーの URL が `wss://...` か、Nostr のハッシュタグに空白や `#` が入っていないか） | 標準ライブラリのみ |
| `handler` | HTTP リクエストを受けて usecase を呼び、結果を HTTP レスポンスにする | net/http |
| `usecase` | 通知の判定（新着の判定、配信開始の判定、監視をやめる判定、配信予定時刻を更新する判定、リマインドする判定）、通知文の組み立て、Discord と Nostr への送り分け | なし |
| `youtube` | YouTube RSS と YouTube Data API（videos.list / search.list）の呼び出し | net/http（RSS）、google.golang.org/api/youtube/v3（Data API） |
| `discord` | Discord Webhook への送信（ロールのメンションを付ける） | net/http |
| `nostr` | Nostr のリレーへの投稿（ハッシュタグを付ける、署名、複数のリレーへの送信、リレーに求められたときの認証） | github.com/nbd-wtf/go-nostr |
| `repository` | Firestore への保存・取得・更新 | cloud.google.com/go/firestore、google.golang.org/grpc（Firestore のエラーの種類の判定） |
| `model` | package 間で受け渡すデータ型（`LiveInfo`）と配信状態の定数 | なし |

### 依存ルール

- Firestore（cloud.google.com/go/firestore）に依存するのは `repository` だけにする。DB を差し替えても影響を `repository` の中に収めるため。
- YouTube Data API の公式クライアント（google.golang.org/api/youtube/v3）に依存するのは `youtube` だけにする。
- Nostr のライブラリ（github.com/nbd-wtf/go-nostr）に依存するのは `nostr` だけにする。そのため、nsec の中身のチェック（ライブラリの NIP-19 の変換を使う）は `config` ではなく `nostr` の `NewClient` で行い、`config` は値が空かどうかだけを見る。
- YouTube・Discord・Nostr との通信は `youtube`・`discord`・`nostr` に閉じ込める。`usecase` から直接 HTTP や WebSocket を使わない。
- `usecase` は net/http・cloud.google.com/go/firestore・google.golang.org/api/youtube/v3・github.com/nbd-wtf/go-nostr を直接 import しない。HTTP の受け付けは `handler`、DB の操作は `repository`、外部 API の呼び出しは `youtube`・`discord`・`nostr` に置く。
- `model` はリポジトリ内のほかの package に依存しない。
- 環境変数を読むのは `main.go` と `config` だけにする。

## 処理の流れ

Cloud Scheduler から呼ばれる 4 つのエンドポイントがある。呼び出し間隔とその理由は [README.md の「実行スケジュール」](../README.md#実行スケジュール) を参照。

### `/check` → `CheckAndNotify`

新着チェックと開始チェックを、この順に続けて行う。

**新着チェック**（`checkNewStreams` → `processNewStreams`）

1. RSS からチャンネルの最新動画の一覧を取得する。
2. Firestore で監視中（`ShouldNotify = true`）の枠を除く。残り（まだ保存していない動画と、監視を終えた枠）を新着候補とする（`newStreamCandidate`）。
3. 新着候補を videos.list でまとめて問い合わせ、状態（`liveBroadcastContent`）と配信予定時刻を取得する。
4. まだ保存していない動画は、次のどちらかに当てはまる枠だけを、Firestore にまだドキュメントがないときだけ作成する（`ShouldNotify = true`。`repository` の `Create`）。当てはまらないものは保存しないので、次回も新着候補になる。
   - 状態が `upcoming` で、配信予定時刻がある
   - 状態が `live`
5. 監視を終えた枠は、別の日時の配信に使い回されていれば監視を再開する（[使い回された枠の監視の再開](#使い回された枠の監視の再開) を参照）。
6. 作成・再開できた枠のうち、状態が `upcoming` なら枠立て通知を送る。ほかの処理が先に作成・再開していたときは送らない（[通知の重複を防ぐ仕組み](#通知の重複を防ぐ仕組み) を参照）。`live`（見つけた時点で配信が始まっていた）なら枠立て通知は送らない。この枠は続く開始チェックで開始通知の対象になる。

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

search.list（`eventType=upcoming`、最大 50 件）で配信予定の枠を検索し、新着チェックと同じ `processNewStreams` に渡す。RSS で拾えなかった枠を補うためのもの。50 件は API で指定できる上限で、件数を増やしても利用枠の消費は変わらない。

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

### 使い回された枠の監視の再開

配信しなかった枠は、同じ動画 ID のまま、予定時刻やタイトルを変えて別の日の配信に使い回されることがある。監視を終えた枠が次のすべてに当てはまれば、使い回されたと判断して監視を再開する（`shouldResume`、`repository` の `Resume`）。

- 状態が `upcoming`
- 配信予定時刻が未来
- 配信予定時刻が、保存している値と違う

再開するときは、ドキュメントを新着と同じ内容で置き換える。`CreatedAt` は再開した時刻、`Reminded` は `false` になるので、リマインド通知の対象にもなる。

監視する期間を延ばすのではなく、YouTube が今出している枠の一覧（RSS と search.list）を保存している値と比べて見つける。期間を延ばす方法では、どこで区切っても、それより後に使い回された枠を見つけられないため。RSS の一覧（最新 15 件）から外れた古い枠は search.list でしか見つけられず、search.list の結果から漏れている間は再開できない。

開始通知を送った枠は `live` か `none` になるので、再開の条件には当てはまらない。予定より早く始まった枠は予定時刻がまだ未来のことがあるが、保存している値と同じなので、古い `upcoming` が返ってきても再開しない。

### 通知の重複を防ぐ仕組み

枠立て通知・開始通知・リマインド通知とも、Firestore への書き込みに成功してから通知を送る。書き込みに失敗したとき（書き込めたのに応答が届かずエラーになったときも含む）は通知を送らない。通知の送信に失敗しても再送はしない。Firestore の状態は先に書き換えているので、次の周期でも送られない。同じ通知を 2 回送るよりは、取りこぼしを許す作り。Discord と Nostr のどちらにも同じ方針を当てはめる。

どの通知も、「Firestore の状態を変えられた処理だけが通知を送る」ようにしている。同じ枠を複数の処理が同時に扱うことがあるため。

- 毎分の `/check` と 30 分ごとの `/check_by_search` は、どちらも毎時 0 分・30 分に動く。`/check` の処理が 1 分を超えると、次の `/check` とも重なる。
- Cloud Scheduler は、エラー（500）を返した呼び出しを再試行することがある。再試行では、前の実行で通知した枠をもう一度扱う。

枠立て通知では、新着の保存を、ドキュメントがないときだけ作成する書き方（Firestore の `Create`）にしている。作成できたときだけ枠立て通知を送り、すでにあれば送らない。ドキュメントがあっても上書きする書き方（`Set`）だと、同時に同じ新着を見つけた処理が両方とも保存に成功して、枠立て通知が 2 回送られる。また、開始通知を送って `ShouldNotify` を `false` にした枠を `true` に戻してしまい、開始通知も 2 回送られるおそれがある。

使い回された枠の監視の再開（`repository` の `Resume`）は、Firestore のトランザクションにしている。「`ShouldNotify` が `false` で、予定時刻が違えば置き換える」を 1 回の操作で行い、置き換えられたときだけ枠立て通知を送る。予定時刻も比べるのは、ほかの処理が先に再開し、その後すでに監視を終えていた場合に、もう一度再開しないため。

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
| `CreatedAt` | 保存した時刻（監視を再開した枠は、再開した時刻）。リマインド通知の「前日以前に立てられた」の判定にも使う |
| `Reminded` | 配信当日のリマインド通知を送ったか。このフィールドを足す前に保存したドキュメントにはないが、読み込むと `false` になる |

- `streams` に `ShouldNotify = true` のドキュメントがある動画は、新着候補から外れる。`false` の動画は、使い回されていないかを新着チェックで確かめる。
- ドキュメントを削除する処理はない。
- `StreamDocument` には Firestore 用のタグを付けていないので、Go のフィールド名がそのまま Firestore のフィールド名になる。フィールド名を変えると既存のデータと合わなくなる（`ShouldNotify` はクエリでも名前を指定している）。

## 通知

- 通知は Discord と Nostr に送る。Nostr への投稿は任意で、`NOSTR_SECRET_KEY` が空なら送らない（下の「Nostr」を参照）。
- 送るのは [usecase/usecase.go](../usecase/usecase.go) の `notify`。送り先ごとに独立して送り、一方に送れなくても、もう一方には送る。どちらも、上の「通知の重複を防ぐ仕組み」で Firestore への書き込みに成功してから送る。
- 通知文は Discord と Nostr で同じものを送る。文面は [usecase/usecase.go](../usecase/usecase.go) に書いている。送り先だけのもの（Discord のメンション、Nostr のハッシュタグ）は、`discord`・`nostr` で付け足す。
- 枠立て通知とリマインド通知の配信予定時刻は日本時間で書く。時刻はちょうどの時なら「H時」、それ以外は「H:MM」。
  - 枠立て通知では時刻の前に日付を付ける。当日なら「今日の」、それ以外は「M/D(曜)の」。
  - リマインド通知は当日の配信だけに送るので、日付を付けない。

### Discord

- Discord Webhook で送る。送信者名とアイコンは [discord/discord.go](../discord/discord.go) で指定している。
- アイコンは GitHub の main ブランチにある [assets/bot_icon.jpg](../assets/bot_icon.jpg) を raw URL で参照している。このファイルを移動・削除すると、通知のアイコンが表示されなくなる。
- 通知の先頭で `DISCORD_ROLE_ID` のロールをメンションする。メンションは Discord だけのものなので、`usecase` の通知文には入れず、`discord` の `SendMessage` で付ける。

### Nostr

- 通知文を本文とする投稿（kind 1）を作って署名し、`NOSTR_RELAYS` のリレーすべてに同時に送る。送り先は公開リレーと、身内向けのリレー。
- 投稿には `NOSTR_HASHTAGS` のハッシュタグを付ける（空なら付けない）。ハッシュタグは Nostr だけのものなので、`usecase` の通知文には入れず、[nostr/nostr.go](../nostr/nostr.go) の `Post` で付ける。通知の種類（枠立て・配信開始・リマインド）によらず、同じハッシュタグを付ける。
  - 本文の最後に改行して、`#タグ1 #タグ2` の形で並べる。表記は `NOSTR_HASHTAGS` に書いたまま。
  - ハッシュタグで検索したときに投稿が見つかるよう、同じタグを `t` タグ（`["t", "タグ"]`）としても付ける。NIP-24 に合わせて英字は小文字にし、小文字にして同じになるものは 1 つにまとめる。
  - 本文で 1 つのハッシュタグとして読まれるよう、空白と `#`（先頭の 1 つを除く）を含むハッシュタグは、`config` で起動時にエラーにする。Nostr に投稿しない設定（`NOSTR_SECRET_KEY` が空）でも確かめる。
  - 配信者のメンション（`p` タグ）は付けない。付けると、投稿のたびに配信者に通知が届くため。
- 投稿は任意にしている。`NOSTR_SECRET_KEY` が空なら、`main.go` は Nostr のクライアントを作らず（`usecase` には `nil` を渡す）、起動時にその旨をログに出す。Nostr の投稿は誰でも読める公開の投稿で、削除リクエスト（NIP-09）を送ってもすべてのリレーが消すとは限らないため、手元での動作確認のたびに公開の投稿が出ないようにしている。
- 投稿先のリレーは環境変数 `NOSTR_RELAYS` で固定で持ち、Nostr クライアントで設定したリレーの一覧（NIP-65）は読みに行かない。起動時の読み込み自体がリレーに依存して失敗しうるため。
- 投稿に使うアカウントの名前・アイコン・自己紹介（kind 0 のプロフィール）は、コードからは投稿しない。Nostr クライアントなどで手動で設定している。アイコンには Discord と同じ [assets/bot_icon.jpg](../assets/bot_icon.jpg) の raw URL を使っている。
- 一部のリレーに送れなかったときは、ログに残すだけにする。すべてのリレーに送れなかったときだけ、通知の送信の失敗として扱う。どちらの場合も送り直さない。
- 身内向けのリレーは、公開鍵のホワイトリストで書き込みを制限していて、bot の公開鍵は登録済み。ホワイトリストのリレーには、送られた投稿の公開鍵で判定するものと、書き込みの前に認証（NIP-42）を求めるものがある。どちらでも送れるよう、リレーから認証を求められて拒否されたら（理由が `auth-required:` で始まる）、認証してから 1 回だけ送り直す。
- 1 つのリレーへの投稿（接続、送信、認証と送り直し）には、10 秒の上限を付けている。投稿は HTTP リクエストを処理している間に終わらせる。Cloud Run はレスポンスを返したあと CPU が絞られ、バックグラウンドの送信が止まることがあるため。

#### ライブラリ

`github.com/nbd-wtf/go-nostr` を使っている。Nostr への投稿には、投稿への署名（secp256k1 の Schnorr 署名）と、リレーへの WebSocket 接続が必要で、Discord のように `net/http` だけでは送れない。このライブラリを選んだ理由は次のとおり。

- 使うのは NIP-01 の基本部分（kind 1 の投稿を作り、署名して、リレーに送る）と NIP-42 の認証だけで、この部分の仕様は安定している。
- バージョンタグがあり、`go.mod` で固定できる。
- pure Go なので、`CGO_ENABLED=0` と `scratch` の実行イメージのまま動く。
- 自前で実装すると、イベント ID の計算に使う JSON の形式（Go の `json.Marshal` は `<` `>` `&` をエスケープしてしまう、など）で間違えやすい。

ライブラリの `Relay`（リレーとの接続を管理する型）は使わない。v0.52.3 の `Relay.Close` には、ライブラリの中の goroutine とのデータ競合があり（`go test -race` で検出される）、まれに nil ポインタの panic でサーバーごと落ちるおそれがあるため。代わりに、接続（`Connection`）、メッセージの組み立てと解析、署名にはライブラリを使い、「送って OK を待つ」「認証を求められたら認証して送り直す」流れは [nostr/nostr.go](../nostr/nostr.go) の `publishTo` で書いている。ライブラリを更新したり後継に移ったりして `Relay` を使うようにするときは、`go test -race ./nostr/` でデータ競合がないことを確かめる。

このライブラリはメンテナンスモードで、新しいプロジェクトには後継の `fiatjaf.com/nostr` が勧められている。ただし後継は `@master` を指定して使う案内で、安定版を固定して使う前提になっていないため、今は移らない。次のどれかが起きたら移行を考える。

1. このライブラリ自体のコードに脆弱性が見つかり、修正されないとき（依存先のライブラリの脆弱性なら、こちらの `go.mod` でそのライブラリのバージョンを上げれば対応できる）。
2. 新しい Go のバージョンや依存ライブラリと組み合わせて動かなくなったとき。リポジトリがアーカイブされたときも含む。
3. 後継で安定版（バージョンタグ）が出たとき。急がないが、ほかの作業のついでに移るのに向いている。
4. このライブラリにない機能が必要になったとき（DM など、新しい NIP を使いたくなった、など）。

移るときに変えるのは `nostr` package の中だけで済む。

## YouTube API キーの扱い

YouTube Data API は API キーで認証する。エラーはそのままログに出るので、キーがログに残らないよう、`youtube` パッケージで次のようにしている。

- **通信エラーからキー入りの URL を外す**：公式クライアントは送信時に、リクエスト URL のクエリへ `key=<API キー>` を付ける。このときリクエストを浅くコピーしているため、元のリクエストの URL にもキーが入る。net/http は通信エラー（タイムアウト・接続失敗など）のとき、この URL を含む `*url.Error` を返す。そのため `wrapErr` で `*url.Error` から URL を外し、中のエラーだけを残している。
- **念のためキーの文字列も伏せる**：ほかの経路でエラーメッセージにキーが入った場合に備えて、`wrapErr` は最後にキーの文字列を `***` に置き換える。
- **API がエラーを返したとき**（利用枠切れ、キーが無効など）：このエラー（`googleapi.Error`）には URL が入らない。`wrapErr` はこれを `%w` で包むので、呼び出し側で `errors.As` を使ってステータスコードや理由を取り出せる。
- **OpenTelemetry の計測を外す**：公式クライアントは既定で OpenTelemetry の計測を組み込んでいて、その計測はキーを付けた後のリクエストを扱う。トレースを有効にするとキー入りの URL が記録されるおそれがあるので、`option.WithTelemetryDisabled()` で外している。このアプリはトレースを使っていない。
- **ライブラリのデバッグログ**：環境変数 `GOOGLE_SDK_GO_LOGGING_LEVEL` を設定したときだけ出る。記録する URL はキーを付ける前のものなので、キーは入らない。

ここに書いたライブラリの動作は google.golang.org/api v0.317.0 で確かめたもの。ライブラリの更新で動作が変わっても気づけるよう、エラーにキーが入らないことを [youtube/youtube_test.go](../youtube/youtube_test.go) の `TestAPIErrorsDoNotContainKey` で確かめている。

## Nostr の秘密鍵の扱い

Nostr の投稿に使うアカウントの秘密鍵（nsec）は、環境変数 `NOSTR_SECRET_KEY` で渡す。秘密鍵が漏れるとアカウントを乗っ取られ、取り消す方法がない（鍵を作り直して別のアカウントにするしかない）ので、ログやエラーに出さないよう、`nostr` パッケージで次のようにしている。

- **署名のエラーを包まない**：go-nostr の `Event.Sign` は、秘密鍵が不正なときのエラーメッセージに秘密鍵を入れる。そのため、`Sign` のエラーは中身を捨て、「署名に失敗しました」とだけ返す。
- **nsec の変換のエラーを包まない**：nsec を秘密鍵に変換する処理（bech32）のエラーには、渡した値の一部が入ることがある。そのため、`NewClient` は変換のエラーの中身を捨てる。nsec ではなく npub などを設定したときは、その種類（`npub` など。秘密情報ではない）だけをエラーに入れる。
- **起動時のログには公開鍵（npub）だけを出す**：どのアカウントで投稿するかを確かめられるよう、`main.go` で npub と投稿先のリレーをログに出す。

ここに書いたライブラリの動作は go-nostr v0.52.3 で確かめたもの。エラーに秘密鍵が入らないことを [nostr/nostr_test.go](../nostr/nostr_test.go) の `TestNewClientRejectsInvalidKey`・`TestPostAllFailed` で確かめている。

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
