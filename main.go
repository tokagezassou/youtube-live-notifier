package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"strings"

	"github.com/joho/godotenv"
	"github.com/tokagezassou/youtube-live-notifier/config"
	"github.com/tokagezassou/youtube-live-notifier/discord"
	"github.com/tokagezassou/youtube-live-notifier/handler"
	"github.com/tokagezassou/youtube-live-notifier/nostr"
	"github.com/tokagezassou/youtube-live-notifier/repository"
	"github.com/tokagezassou/youtube-live-notifier/usecase"
	"github.com/tokagezassou/youtube-live-notifier/youtube"
)

func main() {
	if err := godotenv.Load(); err != nil {
		log.Println("[Warn] .env ファイルが見つかりません。OSの環境変数を使用します。")
	}

	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("設定の読み込みに失敗しました: %v", err)
	}

	ctx := context.Background()

	youtubeClient, err := youtube.NewClient(ctx, cfg.YouTubeChannelID, cfg.YouTubeAPIKey)
	if err != nil {
		log.Fatalf("YouTubeクライアント初期化エラー: %v", err)
	}
	discordClient := discord.NewWebhookClient(cfg.DiscordWebhookURL, cfg.DiscordRoleID)

	// Nostr への投稿は任意。NOSTR_SECRET_KEY が空なら nostrClient は nil のままにし、Nostr には送らない。
	var nostrClient *nostr.Client
	if cfg.NostrSecretKey == "" {
		log.Println("NOSTR_SECRET_KEY が設定されていないため、Nostr には投稿しません。")
	} else {
		nostrClient, err = nostr.NewClient(cfg.NostrSecretKey, cfg.NostrRelays, cfg.NostrHashtags)
		if err != nil {
			log.Fatalf("Nostrクライアント初期化エラー: %v", err)
		}
		log.Printf("Nostr に投稿します。アカウント: %s / リレー: %s / ハッシュタグ: %s",
			nostrClient.NPub(), strings.Join(cfg.NostrRelays, ", "), hashtagsText(cfg.NostrHashtags))
	}
	// memoryDB := repository.NewMemoryDB()
	credPath := os.Getenv("FIRESTORE_CREDENTIALS_PATH")
	projectID := os.Getenv("GCP_PROJECT_ID")

	firestoreDB, err := repository.NewFirestoreDB(ctx, projectID, credPath)
	if err != nil {
		log.Fatalf("Firestore初期化エラー: %v", err)
	}
	defer firestoreDB.Close()

	notifierUsecase := usecase.NewNotifierUsecase(
		youtubeClient,
		firestoreDB,
		discordClient,
		nostrClient,
	)

	h := handler.NewYouTubeHandler(notifierUsecase)

	http.HandleFunc("/check", h.Check)
	http.HandleFunc("/check_by_search", h.CheckBySearch)
	http.HandleFunc("/refresh", h.Refresh)
	http.HandleFunc("/remind", h.Remind)

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	log.Printf("サーバーを起動します。ポート: %s", port)
	if err := http.ListenAndServe(":"+port, nil); err != nil {
		log.Fatalf("サーバー起動エラー: %v", err)
	}
}

// hashtagsText は、起動時のログに出すハッシュタグの一覧（「#タグ1 #タグ2」、なければ「なし」）を返す。
func hashtagsText(hashtags []string) string {
	if len(hashtags) == 0 {
		return "なし"
	}
	words := make([]string, len(hashtags))
	for i, h := range hashtags {
		words[i] = "#" + h
	}
	return strings.Join(words, " ")
}
