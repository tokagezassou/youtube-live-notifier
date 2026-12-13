package config

import (
	"slices"
	"testing"
)

// setRequiredEnv は、必須の環境変数にテスト用の値を入れ、Nostr の環境変数を空にする。
// 手元の環境変数（.env の値など）がテストに入り込まないよう、テストで使う環境変数はすべてここで設定する。
// 値はどれも本物ではない。
func setRequiredEnv(t *testing.T) {
	t.Helper()
	t.Setenv("YOUTUBE_CHANNEL_ID", "test-channel")
	t.Setenv("YOUTUBE_API_KEY", "test-api-key")
	t.Setenv("DISCORD_WEBHOOK_URL", "https://discord.com/api/webhooks/1/test-token")
	t.Setenv("DISCORD_ROLE_ID", "123")
	t.Setenv("NOSTR_SECRET_KEY", "")
	t.Setenv("NOSTR_RELAYS", "")
	t.Setenv("NOSTR_HASHTAGS", "")
}

func TestLoadRequired(t *testing.T) {
	setRequiredEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.DiscordRoleID != "123" {
		t.Errorf("DiscordRoleID = %q, want %q", cfg.DiscordRoleID, "123")
	}

	for _, key := range []string{"YOUTUBE_CHANNEL_ID", "YOUTUBE_API_KEY", "DISCORD_WEBHOOK_URL", "DISCORD_ROLE_ID"} {
		t.Run(key+" が空", func(t *testing.T) {
			setRequiredEnv(t)
			t.Setenv(key, " ")
			if _, err := Load(); err == nil {
				t.Errorf("%s が空なのに Load() がエラーを返さない", key)
			}
		})
	}
}

func TestLoadDiscordWebhookURL(t *testing.T) {
	tests := []struct {
		name    string
		url     string
		wantErr bool
	}{
		{"discord.com の https", "https://discord.com/api/webhooks/1/test-token", false},
		{"http", "http://discord.com/api/webhooks/1/test-token", true},
		{"ほかのホスト", "https://example.com/api/webhooks/1/test-token", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setRequiredEnv(t)
			t.Setenv("DISCORD_WEBHOOK_URL", tt.url)
			_, err := Load()
			if (err != nil) != tt.wantErr {
				t.Errorf("Load() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestLoadNostr(t *testing.T) {
	tests := []struct {
		name       string
		secretKey  string
		relays     string
		wantErr    bool
		wantRelays []string
	}{
		{
			name: "どちらも空なら Nostr に投稿しない",
		},
		{
			name:       "複数のリレー（前後の空白と空の項目は除く）",
			secretKey:  "nsec1test",
			relays:     " wss://relay.example.com , wss://private.example.com/path ,",
			wantRelays: []string{"wss://relay.example.com", "wss://private.example.com/path"},
		},
		{
			name:      "秘密鍵があるのにリレーがない",
			secretKey: "nsec1test",
			wantErr:   true,
		},
		{
			name:      "秘密鍵があるのにリレーが空白とカンマだけ",
			secretKey: "nsec1test",
			relays:    " , ",
			wantErr:   true,
		},
		{
			name:      "ws:// のリレー",
			secretKey: "nsec1test",
			relays:    "wss://relay.example.com,ws://private.example.com",
			wantErr:   true,
		},
		{
			name:      "https:// のリレー",
			secretKey: "nsec1test",
			relays:    "https://relay.example.com",
			wantErr:   true,
		},
		{
			name:      "ホストがないリレー",
			secretKey: "nsec1test",
			relays:    "wss://",
			wantErr:   true,
		},
		{
			// 秘密鍵が空なら投稿しないが、リレーの書き間違いには起動時に気づけるようにする。
			name:    "秘密鍵が空でもリレーの形式は確かめる",
			relays:  "ws://relay.example.com",
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setRequiredEnv(t)
			t.Setenv("NOSTR_SECRET_KEY", tt.secretKey)
			t.Setenv("NOSTR_RELAYS", tt.relays)

			cfg, err := Load()
			if (err != nil) != tt.wantErr {
				t.Fatalf("Load() error = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil {
				return
			}
			if cfg.NostrSecretKey != tt.secretKey {
				t.Errorf("NostrSecretKey = %q, want %q", cfg.NostrSecretKey, tt.secretKey)
			}
			if !slices.Equal(cfg.NostrRelays, tt.wantRelays) {
				t.Errorf("NostrRelays = %q, want %q", cfg.NostrRelays, tt.wantRelays)
			}
		})
	}
}

func TestLoadNostrHashtags(t *testing.T) {
	tests := []struct {
		name         string
		hashtags     string
		wantErr      bool
		wantHashtags []string
	}{
		{
			name: "空なら付けない",
		},
		{
			name:         "1 つ",
			hashtags:     "もあち",
			wantHashtags: []string{"もあち"},
		},
		{
			name:         "複数（先頭の # と、前後の空白と空の項目は除く。大文字はそのまま）",
			hashtags:     " #MoaChan , もあち ,",
			wantHashtags: []string{"MoaChan", "もあち"},
		},
		{
			name:     "# だけ",
			hashtags: "もあち,#",
			wantErr:  true,
		},
		{
			name:     "# が 2 つ続く",
			hashtags: "##もあち",
			wantErr:  true,
		},
		{
			name:     "途中に #",
			hashtags: "もあち#配信",
			wantErr:  true,
		},
		{
			name:     "途中に空白",
			hashtags: "#もあち 配信",
			wantErr:  true,
		},
		{
			name:     "途中に全角の空白",
			hashtags: "もあち　配信",
			wantErr:  true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// 秘密鍵が空（Nostr に投稿しない）でも、ハッシュタグの書き間違いには起動時に気づけるようにする。
			setRequiredEnv(t)
			t.Setenv("NOSTR_HASHTAGS", tt.hashtags)

			cfg, err := Load()
			if (err != nil) != tt.wantErr {
				t.Fatalf("Load() error = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil {
				return
			}
			if !slices.Equal(cfg.NostrHashtags, tt.wantHashtags) {
				t.Errorf("NostrHashtags = %q, want %q", cfg.NostrHashtags, tt.wantHashtags)
			}
		})
	}
}
