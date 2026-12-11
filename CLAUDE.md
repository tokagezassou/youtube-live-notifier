# CLAUDE.md

このファイルは、このリポジトリで作業する Claude Code 向けのルールです。

## 技術スタック

- 言語は Go を使用する（バージョンは `go.mod` を参照）。
- YouTube Data API（videos.list / search.list）は公式クライアント `google.golang.org/api/youtube/v3` を、Firestore の操作は `cloud.google.com/go/firestore` を積極的に使い、自前実装は最小限にする。
- HTTP サーバー、YouTube RSS の取得、Discord Webhook への送信は、標準ライブラリの `net/http` で行う。RSS には公式クライアントがなく、Webhook は POST を 1 回送るだけなので、Discord 用のライブラリは使わない。
- Nostr への投稿は `github.com/nbd-wtf/go-nostr` を使う。ただし `Relay` 型は使わない（理由と、後継ライブラリへの移行の条件は [docs/design.md](docs/design.md) の「Nostr」を参照）。
- Cloud Run 上でコンテナとして動かす。実行イメージが `scratch` であることによる注意点は [docs/design.md](docs/design.md) の「ビルドと実行環境」を参照。

## ドキュメント

- プロジェクトの目的・設計・未決事項・運用手順は [README.md](README.md) と `docs/` にまとめている。設計相談や実装の前に、[docs/overview.md](docs/overview.md) を起点に、関係するファイルを読むこと。
- 設計相談で決まった内容は、ユーザーの了承を得てから docs に反映する。
- docs のファイル構成（どのファイルに何が書いてあるか）は、[docs/overview.md](docs/overview.md) の「ドキュメント一覧」を参照する。
- docs のファイル構成を変えたとき（ファイルの追加・削除・名前の変更、内容の移動）は、overview.md のドキュメント一覧と、このファイルにある docs へのリンクも合わせて更新する。
- 同じ説明を複数のファイルに書かない。理由や詳しい説明は 1 か所にだけ書き、ほかからはリンクする。
- 実装を変えたことで README や docs の記述（環境変数、実行スケジュール、Firestore のデータなど）と合わなくなる場合は、同じ作業の中でその記述も更新する。

## 構成方針

- 現時点では機能が少なくても、将来の機能拡張を見据え、最初から実運用に耐える規模のディレクトリ分け・package（モジュール）分けを行う。
- 責務ごとに package を分け、1 つの package に処理を詰め込まない。
- ディレクトリ・package 構成と依存の向きは [docs/design.md](docs/design.md) の「package 構成と依存の向き」に従う。特に次の点を守る。
  - Firestore（`cloud.google.com/go/firestore`）に依存するのは `repository` だけにする。
  - YouTube Data API の公式クライアント（`google.golang.org/api/youtube/v3`）に依存するのは `youtube` だけにする。
  - Nostr のライブラリ（`github.com/nbd-wtf/go-nostr`）に依存するのは `nostr` だけにする。
  - YouTube・Discord・Nostr との通信は `youtube`・`discord`・`nostr` に閉じ込め、`usecase` から直接呼ばない。
  - `usecase` は `net/http`・`cloud.google.com/go/firestore`・`google.golang.org/api/youtube/v3`・`github.com/nbd-wtf/go-nostr` を直接 import しない。
  - 環境変数を読むのは `main.go` と `config` だけにする。
- 構成を新しく決めるとき、または変える必要があると判断したときは、実装する前にユーザーに相談する。

## テスト

- 保守したい動作（例：`usecase` の新着・配信開始の判定と監視時間帯、通知文の日時の書き方、`config` の環境変数の検証、`youtube` のエラーに API キーが入らないこと、`nostr` のエラーに秘密鍵が入らないこと、`discord` のメンションの付け方）を実装・変更するときは、テストコードも書く。
- 今の `usecase` は具象型に直接依存していてテストしにくい。テストのために interface を挟むなど構成を変える場合は、先にユーザーに相談する（[docs/overview.md](docs/overview.md) の「未決事項」を参照）。
- 実装を変更したら、次を実行し、すべて通ることを確認する。
  - `go vet ./...`
  - `go test ./...`
  - 依存ライブラリや Go のバージョンを変えたときは `go tool govulncheck ./...` も実行する。
  - `Dockerfile` や `.dockerignore` を変えたときは、Cloud Build と同じ旧方式のビルダーでもビルドできることを `DOCKER_BUILDKIT=0 docker build .` で確かめる（理由は [docs/design.md](docs/design.md) の「ビルドと実行環境」を参照）。
- テストでは、本番や手元で使っているデータ・DB ファイル、普段使っている鍵や認証情報を使わない。
- テストから本物の Discord Webhook・YouTube API・Firestore・Nostr のリレーにアクセスしない。Discord に送ると実際のサーバーに通知が届いてしまう。Nostr に送ると誰でも読める公開の投稿になり、消せるとは限らない。HTTP は `net/http/httptest` などで、Nostr のリレーは [nostr/nostr_test.go](nostr/nostr_test.go) の `fakeRelay` のようなテスト用のリレーで置き換える。
- Nostr の鍵は、テストの中で `GeneratePrivateKey` で作ったものを使う。投稿用アカウントの鍵は使わない。

## 実装後の報告

- 実装・変更を終えたら、どのファイルで何を実装したか（追加・変更したファイルごとの役割）を簡潔にユーザーに説明する。

## コマンドの案内

- ユーザーはコードブロックを中身ごとそのままコピーして貼り付け、実行する。そのため、コードブロックの中はそのまま実行できる内容だけにする。
- どこで実行するかを、コードブロックの外（直前の行）に毎回【手元】と書く。コードブロックの中には書かない。
  - 【手元】は開発しているマシン（WSL）。`go` のほか、`gcloud` コマンド（デプロイなど）も手元で実行する。
- `gcloud` コマンドには、必ず `--project youtube-live-notifier-test` を付ける。手元の gcloud ではほかのプロジェクトを選んでいることがあり、省略するとそちらで実行されてしまう。Claude が自分で `gcloud` を実行するときも同じ。
- 1 つのコードブロックには、まとめて貼り付けて実行してよいコマンドだけを載せる。結果を見てから次を実行するもの、実行する場所が違うものなど、別々に実行するコマンドは、コードブロックを分ける。
- `<自分の〇〇>` のように書き換えが必要な部分があれば、そのことをコードブロックの外で説明する。

## Git 操作

- ユーザーから明示的に指示されない限り、`git commit` / `git push` を実行しない。
- commit や push はユーザーが自分のタイミングで行うので、コミットを勧める提案もしない。

## 設計相談と実装の区別

- 設計相談・方針の検討・質問への回答の段階では、コードを書かない（ファイルの作成・編集もしない）。説明はテキストで行う。
- コードを書くのは、ユーザーから実装を明示的に依頼されたときだけ。
- 依頼が設計相談なのか実装依頼なのか判断できない場合は、コードを書く前にユーザーに確認する。

## 破壊的な操作・設計変更

- 破壊的な操作（ファイル・ディレクトリの削除、DB の削除やリセット、`git reset --hard` など）や設計変更を行う前には、必ずユーザーに確認を取る。

## 秘密情報の扱い

- 秘密鍵・API キー・`.env`・DB ファイル・credentialファイルなどの秘密情報は、読まない・コミットしない・ログに出さない。
  - このリポジトリでは、ルートにある `.env` と JSON ファイル（Firestore 用のサービスアカウント鍵）が該当する。`.env.sample` は値の入っていないひな形なので読んでよい。
  - YouTube API キーと Discord Webhook URL（URL そのものが認証情報）、Nostr の秘密鍵（nsec）も秘密情報として扱う。Nostr のリレーの URL と公開鍵（npub）は秘密情報ではないので、ログに出してよい。
- 秘密情報のファイルを増やすとき（新しい鍵ファイル、別の `.env` など）は、`.gitignore` と `.dockerignore` の両方に追加する。理由は [docs/design.md](docs/design.md) の「ビルドと実行環境」を参照。
- YouTube API キーは、公式クライアントを使っていても、通信エラーのときにエラーメッセージ（リクエスト URL）に入る。`youtube` パッケージから YouTube Data API のエラーを返すときは、必ず [youtube/youtube.go](youtube/youtube.go) の `wrapErr` を通す。理由は [docs/design.md](docs/design.md) の「YouTube API キーの扱い」を参照。
- Discord Webhook URL をログやエラーに出すときは、[discord/discord.go](discord/discord.go) の `maskWebhookURL` のように伏せる。
- go-nostr の署名（`Event.Sign`）や nsec の変換（`nip19.Decode`）のエラーには、秘密鍵（の一部）が入ることがある。`nostr` パッケージでは、これらのエラーを包まずに中身を捨てる。理由は [docs/design.md](docs/design.md) の「Nostr の秘密鍵の扱い」を参照。
- コード中に秘密情報をハードコードしない。
