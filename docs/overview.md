# 概要

YouTube チャンネルの配信枠を監視し、枠立て・配信開始・配信当日のリマインドを Discord に通知する bot。目的・インフラ構成・運用手順は [README.md](../README.md)、設計は [design.md](design.md) に書いている。

## ドキュメント一覧

| ファイル | 内容 |
|---|---|
| [README.md](../README.md) | 目的、インフラ構成、実行スケジュールと API 利用枠、環境変数、デプロイ手順、保守 |
| [docs/overview.md](overview.md) | このファイル。ドキュメント一覧、未決事項、TODO（追加したい機能） |
| [docs/design.md](design.md) | package 構成と依存ルール、処理の流れ（通知の判定）、Firestore のデータ、通知、YouTube API キーの扱い、ビルドと実行環境 |
| [CLAUDE.md](../CLAUDE.md) | Claude Code 向けの作業ルール |

## 未決事項

- **`repository/inmemory.go` の扱い**：今は使われていない（`main.go` と `usecase` での参照はコメントアウトされている）。メソッドも `FirestoreDB` とそろっておらず、そのままでは差し替えられない。削除するか、テスト用に作り直すかは決まっていない。
- **テストの導入**：テストがあるのは `youtube` パッケージと、`usecase` の外部に依存しない判定（開始チェックの監視時間帯、監視を終える時刻、予定時刻を更新するか、リマインドの候補と送るかどうか）と通知文の日時の書き方だけ。`usecase` は `youtube`・`discord`・`repository` の具象型に直接依存しているため、新着の判定や通知を送るかどうかまで単体テストするには interface を挟むなど構成の変更が必要になる。`repository` の `Create`・`StopNotify`・`MarkReminded`（通知の重複を防ぐ書き込み）も、Firestore のエミュレーターが要るためテストコードはない（`Create`・`StopNotify` は手元でエミュレーターを使って動作確認はした。`MarkReminded` はまだ）。
- **配信ではない動画の videos.list 呼び出し**：新着チェックでは、配信ではない動画（通常の動画など）を Firestore に保存しない。そのため RSS にそうした動画があると、毎分の新着チェックのたびに videos.list の候補になる（1 回 1 ユニットなので、毎分呼ばれても 1 日 1,440 ユニット）。意図した動作かどうか確認したい。`processNewStreams` の `isStream` は、手前で配信以外を除外しているため常に `true` になっており、以前は配信以外も保存していた可能性がある。

## TODO（追加したい機能）

まだ実装していない。設計で決まったことは各項目の「決まったこと」に書き、実装したら [design.md](design.md) と [README.md](../README.md) に反映して、ここからは消す。

### Nostr への投稿

Discord に送っている通知（枠立て通知・配信開始通知）を Nostr にも投稿する。

検討すること：

- **ライブラリ**：Nostr への投稿には、イベントへの署名（secp256k1 の Schnorr 署名）と、リレーへの WebSocket 接続が必要になる。Discord のように `net/http` だけでは送れないので、ライブラリを使うか決める。
- **package**：`discord` と同じように、Nostr との通信を新しい package に閉じ込める。
- **秘密鍵の扱い**：投稿用アカウントの秘密鍵（nsec）は秘密情報。Secret Manager に置き、ログやエラーに出さない。
- **投稿先のリレー**：どのリレーに投稿するか、環境変数で持つか。
- **通知文**：Discord のロールのメンション（`<@&ロールID>`）は Nostr では使えないので、送り先ごとに文面を組み立てる必要がある。
- **失敗したとき**：一方への送信に失敗しても、もう一方には送る。今の「再送はしない」方針（[design.md の「通知の重複を防ぐ仕組み」](design.md#通知の重複を防ぐ仕組み)）を Nostr にも当てはめるか。
