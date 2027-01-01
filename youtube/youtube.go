package youtube

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"google.golang.org/api/option"
	ytapi "google.golang.org/api/youtube/v3"

	"github.com/tokagezassou/youtube-live-notifier/model"
)

// requestTimeout は、RSS と YouTube Data API を 1 回呼ぶときの待ち時間の上限。
const requestTimeout = 10 * time.Second

type Client struct {
	channelID string
	// apiKey は、エラーメッセージからキーを伏せるために持っている（wrapErr を参照）。
	apiKey string
	// http は RSS の取得に使う。
	http *http.Client
	// api は YouTube Data API の公式クライアント。
	api *ytapi.Service
}

func NewClient(ctx context.Context, channelID, apiKey string) (*Client, error) {
	return newClient(ctx, channelID, apiKey)
}

// newClient は、テストで YouTube Data API の接続先を差し替えられるよう、追加のオプションを受け取る。
func newClient(ctx context.Context, channelID, apiKey string, opts ...option.ClientOption) (*Client, error) {
	c := &Client{
		channelID: strings.TrimSpace(channelID),
		apiKey:    strings.TrimSpace(apiKey),
		http:      &http.Client{Timeout: requestTimeout},
	}

	opts = append([]option.ClientOption{
		option.WithAPIKey(c.apiKey),
		// OpenTelemetry の計測を外す。計測はキー入りのリクエスト URL を記録するため。
		// このアプリはトレースを使っていない。
		option.WithTelemetryDisabled(),
	}, opts...)

	api, err := ytapi.NewService(ctx, opts...)
	if err != nil {
		return nil, c.wrapErr("YouTube Data API のクライアントを作成できませんでした", err)
	}
	c.api = api
	return c, nil
}

type feed struct {
	XMLName xml.Name `xml:"feed"`
	Entries []entry  `xml:"entry"`
}
type entry struct {
	VideoID string `xml:"videoId"`
	Title   string `xml:"title"`
}

func (c *Client) FetchLatestLives() ([]model.LiveInfo, error) {
	rssURL := fmt.Sprintf("https://www.youtube.com/feeds/videos.xml?channel_id=%s", c.channelID)

	resp, err := c.http.Get(rssURL)
	if err != nil {
		return nil, c.wrapErr("YouTube RSSの取得に失敗しました", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("YouTube RSSがエラーを返しました (ステータス: %d)", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("RSSの読み込みに失敗しました: %w", err)
	}

	var f feed
	if err := xml.Unmarshal(body, &f); err != nil {
		return nil, fmt.Errorf("RSSの解析に失敗しました: %w", err)
	}

	lives := make([]model.LiveInfo, 0, len(f.Entries))
	for _, e := range f.Entries {
		lives = append(lives, model.LiveInfo{
			ID:    e.VideoID,
			Title: e.Title,
			URL:   watchURL(e.VideoID),
		})
	}
	return lives, nil
}

// FetchStreamDetails は、videos.list で動画の配信状態と配信予定時刻を取得する。
// 結果は動画 ID をキーにした map で、API が返さなかった動画は含まれない。
func (c *Client) FetchStreamDetails(videoIDs []string) (map[string]model.LiveInfo, error) {
	if len(videoIDs) == 0 {
		return map[string]model.LiveInfo{}, nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()

	resp, err := c.api.Videos.List([]string{"snippet", "liveStreamingDetails"}).
		Id(videoIDs...).
		Context(ctx).
		Do()
	if err != nil {
		return nil, c.wrapErr("YouTube API（videos.list）の呼び出しに失敗しました", err)
	}

	result := make(map[string]model.LiveInfo, len(resp.Items))
	for _, item := range resp.Items {
		details := model.LiveInfo{ID: item.Id}

		if item.Snippet != nil {
			details.Status = item.Snippet.LiveBroadcastContent
		}

		if item.LiveStreamingDetails != nil && item.LiveStreamingDetails.ScheduledStartTime != "" {
			t, err := time.Parse(time.RFC3339, item.LiveStreamingDetails.ScheduledStartTime)
			if err == nil {
				details.ScheduledStartTime = t
			}
		}

		result[item.Id] = details
	}

	return result, nil
}

// searchMaxResults は、search.list で 1 回に取得する件数。API で指定できる最大の値にしている。
// 利用枠の消費は件数によらず、呼び出し 1 回ごとに決まる。
const searchMaxResults = 50

// SearchUpcomingLives は、search.list でチャンネルの配信予定の枠を検索する。
func (c *Client) SearchUpcomingLives() ([]model.LiveInfo, error) {
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()

	resp, err := c.api.Search.List([]string{"snippet"}).
		ChannelId(c.channelID).
		EventType("upcoming").
		Type("video").
		MaxResults(searchMaxResults).
		Context(ctx).
		Do()
	if err != nil {
		return nil, c.wrapErr("YouTube API（search.list）の呼び出しに失敗しました", err)
	}

	lives := make([]model.LiveInfo, 0, len(resp.Items))
	for _, item := range resp.Items {
		if item.Id == nil || item.Id.VideoId == "" {
			continue
		}

		var title string
		if item.Snippet != nil {
			title = item.Snippet.Title
		}

		lives = append(lives, model.LiveInfo{
			ID:    item.Id.VideoId,
			Title: title,
			URL:   watchURL(item.Id.VideoId),
		})
	}
	return lives, nil
}

func watchURL(videoID string) string {
	return "https://www.youtube.com/watch?v=" + videoID
}

// wrapErr は、エラーに説明を付けて返す。あわせて、エラーメッセージに API キーが入らないようにする。
//
// 公式クライアントは送信時にリクエスト URL のクエリへキーを付けるので、通信エラー（タイムアウト・接続失敗など）の
// *url.Error はキー入りの URL を含む。そのため URL を外し、中のエラーだけを残す。
// ほかの経路でキーが入っていた場合に備えて、最後にキーの文字列そのものも伏せる。
// 理由の詳細は docs/design.md の「YouTube API キーの扱い」を参照。
func (c *Client) wrapErr(msg string, err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		err = urlErr.Err
	}

	if c.apiKey != "" && strings.Contains(err.Error(), c.apiKey) {
		// %w で包むと errors.Unwrap でキー入りのエラーを取り出せてしまうので、文字列だけにする。
		return fmt.Errorf("%s: %s", msg, strings.ReplaceAll(err.Error(), c.apiKey, "***"))
	}
	return fmt.Errorf("%s: %w", msg, err)
}
