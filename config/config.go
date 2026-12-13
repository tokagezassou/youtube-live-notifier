package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"unicode"
)

type Config struct {
	YouTubeChannelID  string
	YouTubeAPIKey     string
	DiscordWebhookURL string
	DiscordRoleID     string
	// NostrSecretKey は、Nostr に投稿するアカウントの秘密鍵（nsec 形式）。空なら Nostr には投稿しない。
	// 中身（nsec として正しいか）は nostr パッケージで確かめる。
	NostrSecretKey string
	// NostrRelays は、Nostr の投稿先のリレーの URL（wss://）。
	NostrRelays []string
	// NostrHashtags は、Nostr の投稿に付けるハッシュタグ（先頭の # は除いたもの）。空なら付けない。
	NostrHashtags []string
}

func getEnv(key string) (string, error) {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return "", fmt.Errorf("%s が設定されていません", key)
	}
	return v, nil
}

func Load() (*Config, error) {
	channelID, err := getEnv("YOUTUBE_CHANNEL_ID")
	if err != nil {
		return nil, err
	}

	apiKey, err := getEnv("YOUTUBE_API_KEY")
	if err != nil {
		return nil, err
	}

	webhookURL, err := getEnv("DISCORD_WEBHOOK_URL")
	if err != nil {
		return nil, err
	}

	roleID, err := getEnv("DISCORD_ROLE_ID")
	if err != nil {
		return nil, err
	}

	u, err := url.Parse(webhookURL)
	if err != nil {
		return nil, fmt.Errorf("DISCORD_WEBHOOK_URL が不正です: %w", err)
	}
	if u.Scheme != "https" || u.Host != "discord.com" {
		return nil, fmt.Errorf(
			"DISCORD_WEBHOOK_URL は https://discord.com/... の形式である必要があります (scheme=%q host=%q)",
			u.Scheme, u.Host,
		)
	}

	// Nostr への投稿は任意。NOSTR_SECRET_KEY が空なら投稿しない。
	nostrSecretKey := strings.TrimSpace(os.Getenv("NOSTR_SECRET_KEY"))
	nostrRelays, err := parseRelays(os.Getenv("NOSTR_RELAYS"))
	if err != nil {
		return nil, err
	}
	if nostrSecretKey != "" && len(nostrRelays) == 0 {
		return nil, errors.New("NOSTR_SECRET_KEY を設定したときは、NOSTR_RELAYS に投稿先のリレーを設定する必要があります")
	}
	nostrHashtags, err := parseHashtags(os.Getenv("NOSTR_HASHTAGS"))
	if err != nil {
		return nil, err
	}

	return &Config{
		YouTubeChannelID:  channelID,
		YouTubeAPIKey:     apiKey,
		DiscordWebhookURL: webhookURL,
		DiscordRoleID:     roleID,
		NostrSecretKey:    nostrSecretKey,
		NostrRelays:       nostrRelays,
		NostrHashtags:     nostrHashtags,
	}, nil
}

// parseRelays は、カンマ区切りのリレーの URL（NOSTR_RELAYS）を分ける。前後の空白と、空の項目は除く。
// wss:// で始まり、ホストがある URL だけを受け付ける。リレーの URL は秘密情報ではないので、エラーに入れてよい。
func parseRelays(raw string) ([]string, error) {
	var relays []string
	for _, r := range strings.Split(raw, ",") {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		u, err := url.Parse(r)
		if err != nil {
			return nil, fmt.Errorf("NOSTR_RELAYS の URL が不正です: %w", err)
		}
		if u.Scheme != "wss" || u.Host == "" {
			return nil, fmt.Errorf("NOSTR_RELAYS の URL は wss://... の形式である必要があります (%q)", r)
		}
		relays = append(relays, r)
	}
	return relays, nil
}

// parseHashtags は、カンマ区切りのハッシュタグ（NOSTR_HASHTAGS）を分ける。前後の空白と、空の項目は除く。
// 先頭の # は付けても付けなくてもよく、返す値からは除く。
// 投稿の本文で 1 つのハッシュタグとして読まれるよう、空白と # を含むもの（先頭の # を除いた後）は受け付けない。
// ハッシュタグは秘密情報ではないので、エラーに入れてよい。
func parseHashtags(raw string) ([]string, error) {
	var hashtags []string
	for _, h := range strings.Split(raw, ",") {
		h = strings.TrimSpace(h)
		if h == "" {
			continue
		}
		tag := strings.TrimPrefix(h, "#")
		if tag == "" {
			return nil, fmt.Errorf("NOSTR_HASHTAGS に # のあとが空の項目があります (%q)", h)
		}
		if strings.ContainsFunc(tag, func(r rune) bool { return r == '#' || unicode.IsSpace(r) }) {
			return nil, fmt.Errorf("NOSTR_HASHTAGS のハッシュタグには、空白と #（先頭の 1 つを除く）を入れられません (%q)", h)
		}
		hashtags = append(hashtags, tag)
	}
	return hashtags, nil
}
