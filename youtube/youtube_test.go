package youtube

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"

	"github.com/tokagezassou/youtube-live-notifier/model"
)

// testAPIKey はテスト用のダミーのキー。本物のキーは使わない。
const testAPIKey = "test-api-key-0123456789"

const testChannelID = "test-channel"

// newTestClient は、YouTube Data API の接続先を endpoint に向けたクライアントを作る。
func newTestClient(t *testing.T, endpoint string) *Client {
	t.Helper()
	c, err := newClient(context.Background(), testChannelID, testAPIKey, option.WithEndpoint(endpoint))
	if err != nil {
		t.Fatalf("newClient: %v", err)
	}
	return c
}

// newTestServer は、path へのリクエストに handler で応答するテスト用のサーバーを立てる。
// ほかのパスへのリクエストはテストの失敗にする。
func newTestServer(t *testing.T, path string, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path {
			t.Errorf("想定外のパスへのリクエスト: %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		handler(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// queryValues は、クエリパラメータ name の値を返す。
// 同じ名前が複数回あっても、カンマ区切りでも、1 つの一覧にまとめる。
func queryValues(r *http.Request, name string) []string {
	var values []string
	for _, v := range r.URL.Query()[name] {
		values = append(values, strings.Split(v, ",")...)
	}
	return values
}

func writeJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	fmt.Fprint(w, body)
}

func TestFetchStreamDetails(t *testing.T) {
	srv := newTestServer(t, "/youtube/v3/videos", func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("key"); got != testAPIKey {
			t.Errorf("key = %q, want %q", got, testAPIKey)
		}
		if got, want := queryValues(r, "id"), []string{"upcoming1", "live1", "none1"}; !reflect.DeepEqual(got, want) {
			t.Errorf("id = %v, want %v", got, want)
		}
		if got, want := queryValues(r, "part"), []string{"snippet", "liveStreamingDetails"}; !reflect.DeepEqual(got, want) {
			t.Errorf("part = %v, want %v", got, want)
		}
		writeJSON(w, http.StatusOK, `{"items": [
			{"id": "upcoming1", "snippet": {"liveBroadcastContent": "upcoming"},
			 "liveStreamingDetails": {"scheduledStartTime": "2026-12-10T11:00:00Z"}},
			{"id": "live1", "snippet": {"liveBroadcastContent": "live"}},
			{"id": "none1", "snippet": {"liveBroadcastContent": "none"}}
		]}`)
	})
	c := newTestClient(t, srv.URL+"/")

	got, err := c.FetchStreamDetails([]string{"upcoming1", "live1", "none1"})
	if err != nil {
		t.Fatalf("FetchStreamDetails: %v", err)
	}

	want := map[string]model.LiveInfo{
		"upcoming1": {
			ID:                 "upcoming1",
			Status:             model.StatusUpcoming,
			ScheduledStartTime: time.Date(2026, 12, 10, 11, 0, 0, 0, time.UTC),
		},
		"live1": {ID: "live1", Status: model.StatusLive},
		"none1": {ID: "none1", Status: model.StatusNone},
	}
	if len(got) != len(want) {
		t.Fatalf("件数 = %d, want %d (%v)", len(got), len(want), got)
	}
	for id, w := range want {
		g, ok := got[id]
		if !ok {
			t.Errorf("%s が結果にない", id)
			continue
		}
		if g.ID != w.ID || g.Status != w.Status || !g.ScheduledStartTime.Equal(w.ScheduledStartTime) {
			t.Errorf("%s = %+v, want %+v", id, g, w)
		}
	}
}

func TestFetchStreamDetails_EmptyIDs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("API を呼ばないはずが呼ばれた: %s", r.URL)
	}))
	t.Cleanup(srv.Close)
	c := newTestClient(t, srv.URL+"/")

	got, err := c.FetchStreamDetails(nil)
	if err != nil {
		t.Fatalf("FetchStreamDetails: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("結果 = %v, want 空", got)
	}
}

func TestSearchUpcomingLives(t *testing.T) {
	srv := newTestServer(t, "/youtube/v3/search", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if got := q.Get("key"); got != testAPIKey {
			t.Errorf("key = %q, want %q", got, testAPIKey)
		}
		for name, want := range map[string]string{
			"channelId":  testChannelID,
			"eventType":  "upcoming",
			"type":       "video",
			"maxResults": "10",
			"part":       "snippet",
		} {
			if got := q.Get(name); got != want {
				t.Errorf("%s = %q, want %q", name, got, want)
			}
		}
		writeJSON(w, http.StatusOK, `{"items": [
			{"id": {"kind": "youtube#video", "videoId": "v1"}, "snippet": {"title": "配信予定"}},
			{"id": {"kind": "youtube#channel", "channelId": "c1"}, "snippet": {"title": "動画ではない結果"}}
		]}`)
	})
	c := newTestClient(t, srv.URL+"/")

	got, err := c.SearchUpcomingLives()
	if err != nil {
		t.Fatalf("SearchUpcomingLives: %v", err)
	}

	want := []model.LiveInfo{
		{ID: "v1", Title: "配信予定", URL: "https://www.youtube.com/watch?v=v1"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("結果 = %+v, want %+v", got, want)
	}
}

// TestAPIErrorsDoNotContainKey は、YouTube Data API の呼び出しが失敗したとき、
// 返すエラーのメッセージに API キーが入らないことを確かめる。
// エラーはそのままログに出るため、キーが入るとログに残ってしまう。
func TestAPIErrorsDoNotContainKey(t *testing.T) {
	calls := map[string]func(c *Client) error{
		"videos.list": func(c *Client) error {
			_, err := c.FetchStreamDetails([]string{"video1"})
			return err
		},
		"search.list": func(c *Client) error {
			_, err := c.SearchUpcomingLives()
			return err
		},
	}

	// 通信エラー用：立ててすぐ閉じたサーバーの URL。接続が拒否される。
	closed := httptest.NewServer(http.NotFoundHandler())
	closedURL := closed.URL + "/"
	closed.Close()

	tests := []struct {
		name string
		// endpoint は、YouTube Data API の接続先を返す。
		endpoint func(t *testing.T) string
		// check は、キーが入っていないこと以外に確かめたいことを確かめる。
		check func(t *testing.T, err error)
	}{
		{
			// 公式クライアントは、このときキー入りの URL を含むエラーを返す。
			name:     "通信エラー",
			endpoint: func(t *testing.T) string { return closedURL },
		},
		{
			name: "APIがエラーを返した",
			endpoint: func(t *testing.T) string {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					writeJSON(w, http.StatusForbidden, `{"error": {"code": 403, "message": "quota exceeded",
						"errors": [{"reason": "quotaExceeded", "message": "quota exceeded"}]}}`)
				}))
				t.Cleanup(srv.Close)
				return srv.URL + "/"
			},
			check: func(t *testing.T, err error) {
				// 利用枠切れなどを見分けられるよう、googleapi.Error を取り出せることも確かめる。
				var gerr *googleapi.Error
				if !errors.As(err, &gerr) {
					t.Fatalf("googleapi.Error を取り出せない: %v", err)
				}
				if gerr.Code != http.StatusForbidden {
					t.Errorf("Code = %d, want %d", gerr.Code, http.StatusForbidden)
				}
			},
		},
		{
			// 想定外の経路でキーが入っても伏せられることを、リクエスト URL を返すサーバーで確かめる。
			name: "エラーの本文にキーが入っている",
			endpoint: func(t *testing.T) string {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					writeJSON(w, http.StatusBadRequest, fmt.Sprintf(`{"error": {"code": 400, "message": "bad request: %s"}}`, r.URL))
				}))
				t.Cleanup(srv.Close)
				return srv.URL + "/"
			},
			check: func(t *testing.T, err error) {
				if !strings.Contains(err.Error(), "***") {
					t.Errorf("キーが *** に置き換わっていない: %v", err)
				}
			},
		},
	}

	for _, tt := range tests {
		for callName, call := range calls {
			t.Run(tt.name+"/"+callName, func(t *testing.T) {
				c := newTestClient(t, tt.endpoint(t))

				err := call(c)
				if err == nil {
					t.Fatal("エラーが返らなかった")
				}
				if strings.Contains(err.Error(), testAPIKey) {
					t.Errorf("エラーメッセージに API キーが入っている: %v", err)
				}
				if tt.check != nil {
					tt.check(t, err)
				}
			})
		}
	}
}
