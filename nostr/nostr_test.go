package nostr

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/coder/websocket"
	gonostr "github.com/nbd-wtf/go-nostr"
	"github.com/nbd-wtf/go-nostr/nip19"
	"github.com/nbd-wtf/go-nostr/nip42"
)

// testKey は、テストのたびに新しく作る鍵。普段使っている鍵は使わない。
type testKey struct {
	hex  string
	nsec string
	pub  string
}

func newTestKey(t *testing.T) testKey {
	t.Helper()
	sk := gonostr.GeneratePrivateKey()
	nsec, err := nip19.EncodePrivateKey(sk)
	if err != nil {
		t.Fatalf("nsec を作れません: %v", err)
	}
	pub, err := gonostr.GetPublicKey(sk)
	if err != nil {
		t.Fatalf("公開鍵を作れません: %v", err)
	}
	return testKey{hex: sk, nsec: nsec, pub: pub}
}

// fakeRelay は、テスト用のリレー。署名が正しい投稿を受け入れて記録し、OK を返す。
// requireAuth が true なら、接続したときに認証（NIP-42）の challenge を送り、
// 認証されるまで投稿を "auth-required:" で拒否する（書き込みに認証が要るリレーのまね）。
// rejectReason が空でなければ、投稿をすべてその理由で拒否する。
type fakeRelay struct {
	requireAuth  bool
	rejectReason string
	server       *httptest.Server

	mu       sync.Mutex
	received []gonostr.Event
	authed   []string
}

// startFakeRelay は、設定（requireAuth・rejectReason）を入れた r を、テスト用のサーバーで動かし始める。
func startFakeRelay(t *testing.T, r *fakeRelay) *fakeRelay {
	t.Helper()
	r.server = httptest.NewServer(http.HandlerFunc(r.handle))
	t.Cleanup(r.server.Close)
	return r
}

func (r *fakeRelay) url() string {
	return "ws" + strings.TrimPrefix(r.server.URL, "http")
}

func (r *fakeRelay) events() []gonostr.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]gonostr.Event(nil), r.received...)
}

func (r *fakeRelay) authedPubKeys() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.authed...)
}

func (r *fakeRelay) handle(w http.ResponseWriter, req *http.Request) {
	conn, err := websocket.Accept(w, req, nil)
	if err != nil {
		return
	}
	defer conn.CloseNow()
	ctx := req.Context()

	const challenge = "test-challenge"
	authedPubKey := ""
	if r.requireAuth {
		writeJSON(ctx, conn, []any{"AUTH", challenge})
	}

	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		var msg []json.RawMessage
		if json.Unmarshal(data, &msg) != nil || len(msg) < 2 {
			continue
		}
		var label string
		if json.Unmarshal(msg[0], &label) != nil {
			continue
		}
		var ev gonostr.Event
		if json.Unmarshal(msg[1], &ev) != nil {
			continue
		}

		switch label {
		case "AUTH":
			pubKey, ok := nip42.ValidateAuthEvent(&ev, challenge, r.url())
			if !ok {
				writeJSON(ctx, conn, []any{"OK", ev.ID, false, "invalid: bad auth event"})
				continue
			}
			authedPubKey = pubKey
			r.mu.Lock()
			r.authed = append(r.authed, pubKey)
			r.mu.Unlock()
			writeJSON(ctx, conn, []any{"OK", ev.ID, true, ""})

		case "EVENT":
			if ok, _ := ev.CheckSignature(); !ok {
				writeJSON(ctx, conn, []any{"OK", ev.ID, false, "invalid: bad signature"})
				continue
			}
			if r.rejectReason != "" {
				writeJSON(ctx, conn, []any{"OK", ev.ID, false, r.rejectReason})
				continue
			}
			if r.requireAuth && authedPubKey != ev.PubKey {
				writeJSON(ctx, conn, []any{"OK", ev.ID, false, "auth-required: please authenticate"})
				continue
			}
			r.mu.Lock()
			r.received = append(r.received, ev)
			r.mu.Unlock()
			writeJSON(ctx, conn, []any{"OK", ev.ID, true, ""})
		}
	}
}

func writeJSON(ctx context.Context, conn *websocket.Conn, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	_ = conn.Write(ctx, websocket.MessageText, b)
}

// closedRelayURL は、接続できないリレーの URL を返す。
func closedRelayURL() string {
	s := httptest.NewServer(http.NotFoundHandler())
	url := "ws" + strings.TrimPrefix(s.URL, "http")
	s.Close()
	return url
}

func TestNewClient(t *testing.T) {
	key := newTestKey(t)

	c, err := NewClient(key.nsec, []string{"wss://relay.example.com"}, nil)
	if err != nil {
		t.Fatalf("NewClient() error = %v", err)
	}
	wantNPub, _ := nip19.EncodePublicKey(key.pub)
	if c.NPub() != wantNPub {
		t.Errorf("NPub() = %q, want %q", c.NPub(), wantNPub)
	}
}

// TestNewClientRejectsInvalidKey は、秘密鍵が不正なときにエラーになり、
// そのエラーに渡した値（秘密鍵やその一部）が入らないことを確かめる。
func TestNewClientRejectsInvalidKey(t *testing.T) {
	key := newTestKey(t)
	npub, _ := nip19.EncodePublicKey(key.pub)
	// 最後の 1 文字を変えて、チェックサムが合わない nsec にする。
	last := key.nsec[len(key.nsec)-1]
	replacement := byte('q')
	if last == 'q' {
		replacement = 'p'
	}
	brokenNsec := key.nsec[:len(key.nsec)-1] + string(replacement)

	tests := []struct {
		name  string
		input string
	}{
		{"空", ""},
		{"nsec ではない文字列", "not-a-key"},
		{"16 進数の秘密鍵", key.hex},
		{"チェックサムが合わない nsec", brokenNsec},
		{"公開鍵（npub）", npub},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := NewClient(tt.input, []string{"wss://relay.example.com"}, nil)
			if err == nil {
				t.Fatal("NewClient() がエラーを返さない")
			}
			msg := err.Error()
			for _, secret := range []string{key.nsec, key.hex, brokenNsec, key.nsec[5:20]} {
				if strings.Contains(msg, secret) {
					t.Errorf("エラーに秘密鍵（の一部）が入っている: %q", msg)
				}
			}
		})
	}
}

func TestNewClientRequiresRelays(t *testing.T) {
	key := newTestKey(t)
	if _, err := NewClient(key.nsec, nil, nil); err == nil {
		t.Error("リレーがないのに NewClient() がエラーを返さない")
	}
}

// TestPost は、署名した投稿（kind 1）がすべてのリレーに届くことを確かめる。
// 認証を求めるリレーには、認証してから送り直して届くことも確かめる。
func TestPost(t *testing.T) {
	key := newTestKey(t)
	open := startFakeRelay(t, &fakeRelay{})
	authRelay := startFakeRelay(t, &fakeRelay{requireAuth: true})

	c, err := NewClient(key.nsec, []string{open.url(), authRelay.url()}, nil)
	if err != nil {
		t.Fatalf("NewClient() error = %v", err)
	}

	// URL の & や < > が JSON でエスケープされても、署名（イベント ID）が合うことも確かめる。
	message := "今日の20時から配信予定の枠立てました！<テスト>\nhttps://www.youtube.com/watch?v=abc&t=1"
	if err := c.Post(message); err != nil {
		t.Fatalf("Post() error = %v", err)
	}

	for name, r := range map[string]*fakeRelay{"認証なしのリレー": open, "認証を求めるリレー": authRelay} {
		events := r.events()
		if len(events) != 1 {
			t.Fatalf("%s に届いた投稿の数 = %d, want 1", name, len(events))
		}
		ev := events[0]
		if ev.Kind != gonostr.KindTextNote {
			t.Errorf("%s: Kind = %d, want %d", name, ev.Kind, gonostr.KindTextNote)
		}
		if ev.Content != message {
			t.Errorf("%s: Content = %q, want %q", name, ev.Content, message)
		}
		if len(ev.Tags) != 0 {
			t.Errorf("%s: ハッシュタグがないのにタグが付いている: %v", name, ev.Tags)
		}
		if ev.PubKey != key.pub {
			t.Errorf("%s: PubKey = %q, want %q", name, ev.PubKey, key.pub)
		}
	}

	if got := authRelay.authedPubKeys(); len(got) != 1 || got[0] != key.pub {
		t.Errorf("認証を求めるリレーで認証した公開鍵 = %v, want [%s]", got, key.pub)
	}
	if got := open.authedPubKeys(); len(got) != 0 {
		t.Errorf("認証なしのリレーで認証している: %v", got)
	}
}

// TestPostHashtags は、ハッシュタグが本文の最後と t タグに付いた投稿が、署名の合う形でリレーに届くことを確かめる。
func TestPostHashtags(t *testing.T) {
	key := newTestKey(t)
	relay := startFakeRelay(t, &fakeRelay{})

	c, err := NewClient(key.nsec, []string{relay.url()}, []string{"MoaChan", "もあち"})
	if err != nil {
		t.Fatalf("NewClient() error = %v", err)
	}
	message := "配信開始しました！\nhttps://www.youtube.com/watch?v=abc"
	if err := c.Post(message); err != nil {
		t.Fatalf("Post() error = %v", err)
	}

	events := relay.events()
	if len(events) != 1 {
		t.Fatalf("届いた投稿の数 = %d, want 1", len(events))
	}
	ev := events[0]
	wantContent := message + "\n#MoaChan #もあち"
	if ev.Content != wantContent {
		t.Errorf("Content = %q, want %q", ev.Content, wantContent)
	}
	wantTags := gonostr.Tags{{"t", "moachan"}, {"t", "もあち"}}
	if !tagsEqual(ev.Tags, wantTags) {
		t.Errorf("Tags = %v, want %v", ev.Tags, wantTags)
	}
}

// TestContentAndHashtagTags は、本文へのハッシュタグの付け方と、t タグの作り方を確かめる。
func TestContentAndHashtagTags(t *testing.T) {
	const message = "配信開始しました！\nhttps://www.youtube.com/watch?v=abc"
	tests := []struct {
		name        string
		hashtags    []string
		wantContent string
		wantTags    gonostr.Tags
	}{
		{
			name:        "ハッシュタグなし",
			wantContent: message,
			wantTags:    gonostr.Tags{},
		},
		{
			name:        "1 つ",
			hashtags:    []string{"もあち"},
			wantContent: message + "\n#もあち",
			wantTags:    gonostr.Tags{{"t", "もあち"}},
		},
		{
			name:        "複数（t タグは英字を小文字にする）",
			hashtags:    []string{"もあち", "MoaChan"},
			wantContent: message + "\n#もあち #MoaChan",
			wantTags:    gonostr.Tags{{"t", "もあち"}, {"t", "moachan"}},
		},
		{
			name:        "小文字にして同じになる t タグは 1 つにまとめる",
			hashtags:    []string{"Moa", "moa"},
			wantContent: message + "\n#Moa #moa",
			wantTags:    gonostr.Tags{{"t", "moa"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := &Client{hashtags: tt.hashtags}
			if got := c.content(message); got != tt.wantContent {
				t.Errorf("content() = %q, want %q", got, tt.wantContent)
			}
			if got := c.hashtagTags(); !tagsEqual(got, tt.wantTags) {
				t.Errorf("hashtagTags() = %v, want %v", got, tt.wantTags)
			}
		})
	}
}

func tagsEqual(a, b gonostr.Tags) bool {
	return slices.EqualFunc(a, b, func(x, y gonostr.Tag) bool { return slices.Equal(x, y) })
}

// TestPostPartialFailure は、一部のリレーに送れなくても、ほかのリレーに届けばエラーにしないことを確かめる。
func TestPostPartialFailure(t *testing.T) {
	key := newTestKey(t)
	open := startFakeRelay(t, &fakeRelay{})

	c, err := NewClient(key.nsec, []string{closedRelayURL(), open.url()}, nil)
	if err != nil {
		t.Fatalf("NewClient() error = %v", err)
	}
	if err := c.Post("テスト"); err != nil {
		t.Errorf("Post() error = %v, want nil", err)
	}
	if got := len(open.events()); got != 1 {
		t.Errorf("接続できるリレーに届いた投稿の数 = %d, want 1", got)
	}
}

// TestPostRejected は、リレーが認証以外の理由で拒否したときは送り直さず、送れなかった扱いになることを確かめる。
func TestPostRejected(t *testing.T) {
	key := newTestKey(t)
	rejecting := startFakeRelay(t, &fakeRelay{rejectReason: "restricted: not on the whitelist"})

	c, err := NewClient(key.nsec, []string{rejecting.url()}, nil)
	if err != nil {
		t.Fatalf("NewClient() error = %v", err)
	}
	if err := c.Post("テスト"); err == nil {
		t.Error("拒否されたのに Post() がエラーを返さない")
	}
	if got := rejecting.authedPubKeys(); len(got) != 0 {
		t.Errorf("認証を求められていないのに認証している: %v", got)
	}
}

// TestPostAllFailed は、すべてのリレーに送れなかったときにエラーになり、
// そのエラーに秘密鍵が入らないことを確かめる。
func TestPostAllFailed(t *testing.T) {
	key := newTestKey(t)

	c, err := NewClient(key.nsec, []string{closedRelayURL(), closedRelayURL()}, nil)
	if err != nil {
		t.Fatalf("NewClient() error = %v", err)
	}
	err = c.Post("テスト")
	if err == nil {
		t.Fatal("すべてのリレーに送れなかったのに Post() がエラーを返さない")
	}
	for _, secret := range []string{key.nsec, key.hex} {
		if strings.Contains(err.Error(), secret) {
			t.Errorf("エラーに秘密鍵が入っている: %q", err.Error())
		}
	}
}

func TestAuthRequired(t *testing.T) {
	tests := []struct {
		reason string
		want   bool
	}{
		{"auth-required: please authenticate", true},
		{"auth-required:", true},
		{"blocked: not allowed", false},
		{"restricted: not on the whitelist", false},
		{"", false},
	}
	for _, tt := range tests {
		t.Run(tt.reason, func(t *testing.T) {
			if got := authRequired(tt.reason); got != tt.want {
				t.Errorf("authRequired(%q) = %v, want %v", tt.reason, got, tt.want)
			}
		})
	}
}
