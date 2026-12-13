// Package nostr は、Nostr のリレーへの投稿を行う。
// Nostr のライブラリ（github.com/nbd-wtf/go-nostr）に依存するのは、この package だけにする。
//
// ライブラリの package 名も nostr で、この package の型と見分けにくいため、gonostr という別名で import している。
package nostr

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	gonostr "github.com/nbd-wtf/go-nostr"
	"github.com/nbd-wtf/go-nostr/nip19"
)

// relayTimeout は、1 つのリレーへの投稿（接続、送信、認証と送り直しを含む）にかける時間の上限。
const relayTimeout = 10 * time.Second

type Client struct {
	// secretKey は 16 進数の秘密鍵。ログやエラーに出さない。
	secretKey string
	npub      string
	relays    []string
	// hashtags は、投稿に付けるハッシュタグ（先頭の # は除いたもの）。空なら付けない。
	hashtags []string
}

// NewClient は、nsec 形式の秘密鍵 nsec で署名し、relays に投稿するクライアントを作る。
// 投稿にはハッシュタグ hashtags を付ける（Post を参照）。hashtags は先頭の # を除いたもので、
// 空白や # を含まないこと（config で確かめている）。
//
// 秘密鍵の形式が不正なときのエラーには、ライブラリのエラーを含めない。
// 文字列の変換（bech32）のエラーに、渡した値の一部が入ることがあるため。
func NewClient(nsec string, relays []string, hashtags []string) (*Client, error) {
	prefix, value, err := nip19.Decode(strings.TrimSpace(nsec))
	if err != nil {
		return nil, errors.New("秘密鍵が nsec の形式ではありません")
	}
	if prefix != "nsec" {
		// prefix（npub など）は秘密情報ではないので、設定の間違いに気づけるようエラーに入れる。
		return nil, fmt.Errorf("秘密鍵が nsec ではなく %s の形式です", prefix)
	}
	secretKey, ok := value.(string)
	if !ok {
		return nil, errors.New("秘密鍵が nsec の形式ではありません")
	}

	publicKey, err := gonostr.GetPublicKey(secretKey)
	if err != nil {
		return nil, errors.New("秘密鍵から公開鍵を作れません")
	}
	npub, err := nip19.EncodePublicKey(publicKey)
	if err != nil {
		return nil, errors.New("公開鍵を npub の形式にできません")
	}

	if len(relays) == 0 {
		return nil, errors.New("投稿先のリレーがありません")
	}

	return &Client{
		secretKey: secretKey,
		npub:      npub,
		relays:    append([]string(nil), relays...),
		hashtags:  append([]string(nil), hashtags...),
	}, nil
}

// NPub は、投稿に使うアカウントの公開鍵を npub の形式で返す。公開してよい値。
func (c *Client) NPub() string {
	return c.npub
}

// Post は、message を本文とする投稿（kind 1）を作り、すべてのリレーに同時に送る。
// ハッシュタグがあれば、本文の最後と t タグに付ける（content・hashtagTags を参照）。
// 一部のリレーに送れなかったときはログに残すだけにし、すべてのリレーに送れなかったときだけエラーを返す。
// 送れなかったリレーにも送り直さない。
func (c *Client) Post(message string) error {
	ev := gonostr.Event{
		CreatedAt: gonostr.Now(),
		Kind:      gonostr.KindTextNote,
		Tags:      c.hashtagTags(),
		Content:   c.content(message),
	}
	// Sign のエラーには秘密鍵が入ることがあるので、中身は捨てる。
	if err := ev.Sign(c.secretKey); err != nil {
		return errors.New("投稿の署名に失敗しました")
	}

	errs := make([]error, len(c.relays))
	var wg sync.WaitGroup
	for i, url := range c.relays {
		wg.Go(func() {
			errs[i] = c.publishTo(url, ev)
		})
	}
	wg.Wait()

	succeeded := 0
	for i, url := range c.relays {
		if errs[i] != nil {
			log.Printf("[Nostr] 送信失敗 relay=%s event_id=%s: %v", url, ev.ID, errs[i])
			continue
		}
		log.Printf("[Nostr] 送信成功 relay=%s event_id=%s", url, ev.ID)
		succeeded++
	}

	if succeeded == 0 {
		return fmt.Errorf("すべてのリレー（%d件）への送信に失敗しました (event_id=%s)", len(c.relays), ev.ID)
	}
	return nil
}

// content は、投稿の本文を返す。ハッシュタグがあれば、message の最後に改行して「#タグ1 #タグ2」の形で並べる。
// ハッシュタグは Nostr だけのものなので、通知文（message）には入れず、ここで付ける。
func (c *Client) content(message string) string {
	if len(c.hashtags) == 0 {
		return message
	}
	words := make([]string, len(c.hashtags))
	for i, h := range c.hashtags {
		words[i] = "#" + h
	}
	return message + "\n" + strings.Join(words, " ")
}

// hashtagTags は、ハッシュタグを t タグ（["t", "タグ"]）にして返す。
// NIP-24 に合わせて英字は小文字にする（本文のハッシュタグは表記のまま）。小文字にして同じになるものは 1 つにまとめる。
func (c *Client) hashtagTags() gonostr.Tags {
	tags := gonostr.Tags{}
	for _, h := range c.hashtags {
		tag := gonostr.Tag{"t", strings.ToLower(h)}
		if slices.ContainsFunc(tags, func(t gonostr.Tag) bool { return slices.Equal(t, tag) }) {
			continue
		}
		tags = append(tags, tag)
	}
	return tags
}

// publishTo は、1 つのリレー url に ev を送り、リレーが受け入れたか（OK）を待つ。
// リレーから認証（NIP-42）を求められて拒否されたら、認証してから 1 回だけ送り直す。
//
// go-nostr の Relay は使わない。v0.52.3 の Relay.Close には、ライブラリの中の goroutine とのデータ競合があり、
// まれに nil ポインタの panic でサーバーごと落ちるおそれがあるため。
// 送信と受信をこの goroutine で順番に行い、接続、メッセージの組み立てと解析、署名にはライブラリを使う。
func (c *Client) publishTo(url string, ev gonostr.Event) error {
	ctx, cancel := context.WithTimeout(context.Background(), relayTimeout)
	defer cancel()

	conn, err := gonostr.NewConnection(ctx, url, nil, nil)
	if err != nil {
		return fmt.Errorf("接続に失敗しました: %w", err)
	}
	defer conn.Close()
	s := &relaySession{url: url, conn: conn, parser: gonostr.NewMessageParser()}

	eventMsg, err := gonostr.EventEnvelope{Event: ev}.MarshalJSON()
	if err != nil {
		return fmt.Errorf("投稿のメッセージを作れません: %w", err)
	}

	accepted, reason, err := s.send(ctx, eventMsg, ev.ID)
	if err != nil {
		return err
	}
	if accepted {
		return nil
	}
	if !authRequired(reason) {
		return fmt.Errorf("リレーに拒否されました: %s", reason)
	}

	// 認証を求められたので、認証してから 1 回だけ送り直す。
	if s.challenge == "" {
		return errors.New("認証を求められましたが、リレーから challenge が届いていません")
	}
	authEv := gonostr.Event{
		CreatedAt: gonostr.Now(),
		Kind:      gonostr.KindClientAuthentication,
		Tags: gonostr.Tags{
			{"relay", gonostr.NormalizeURL(url)},
			{"challenge", s.challenge},
		},
		Content: "",
	}
	// Sign のエラーには秘密鍵が入ることがあるので、中身は捨てる。
	if err := authEv.Sign(c.secretKey); err != nil {
		return errors.New("認証イベントの署名に失敗しました")
	}
	authMsg, err := gonostr.AuthEnvelope{Event: authEv}.MarshalJSON()
	if err != nil {
		return fmt.Errorf("認証のメッセージを作れません: %w", err)
	}

	accepted, reason, err = s.send(ctx, authMsg, authEv.ID)
	if err != nil {
		return fmt.Errorf("認証に失敗しました: %w", err)
	}
	if !accepted {
		return fmt.Errorf("認証を拒否されました: %s", reason)
	}

	accepted, reason, err = s.send(ctx, eventMsg, ev.ID)
	if err != nil {
		return fmt.Errorf("認証後の送信に失敗しました: %w", err)
	}
	if !accepted {
		return fmt.Errorf("認証後もリレーに拒否されました: %s", reason)
	}
	return nil
}

// relaySession は、1 つのリレーとの接続。
type relaySession struct {
	url    string
	conn   *gonostr.Connection
	parser gonostr.MessageParser
	// challenge は、リレーから最後に届いた認証（NIP-42）の challenge。届いていなければ空。
	challenge string
}

// send は、メッセージ msg をリレーに送り、id への OK が届くまで待つ。
// リレーが受け入れたか（accepted）と、拒否されたときの理由（reason）を返す。
// 待っている間に届いた認証の challenge は覚えておき、NOTICE はログに出し、ほかのメッセージは読み捨てる。
func (s *relaySession) send(ctx context.Context, msg []byte, id string) (accepted bool, reason string, err error) {
	if err := s.conn.WriteMessage(ctx, msg); err != nil {
		return false, "", fmt.Errorf("送信に失敗しました: %w", err)
	}

	var buf bytes.Buffer
	for {
		buf.Reset()
		if err := s.conn.ReadMessage(ctx, &buf); err != nil {
			return false, "", fmt.Errorf("OK を受け取れませんでした: %w", err)
		}

		env, err := s.parser.ParseMessage(buf.String())
		if err != nil {
			continue
		}
		switch e := env.(type) {
		case *gonostr.OKEnvelope:
			if e.EventID == id {
				return e.OK, e.Reason, nil
			}
		case *gonostr.AuthEnvelope:
			if e.Challenge != nil {
				s.challenge = *e.Challenge
			}
		case *gonostr.NoticeEnvelope:
			log.Printf("[Nostr] NOTICE relay=%s: %s", s.url, string(*e))
		}
	}
}

// authRequired は、リレーが OK で拒否したときの理由 reason から、認証（NIP-42）を求めているかを返す。
// 認証を求めて拒否するときの理由は、NIP-42 で "auth-required:" で始めることになっている。
func authRequired(reason string) bool {
	return strings.HasPrefix(reason, "auth-required:")
}
