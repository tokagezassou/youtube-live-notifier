package discord

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// testToken は、テスト用の Webhook URL の最後に入れる値。本物の Webhook のトークンではない。
const testToken = "test-webhook-token"

// TestSendMessageAddsRoleMention は、通知文の先頭にロールのメンションが付き、
// そのロールだけがメンションを許可されることを確かめる。
func TestSendMessageAddsRoleMention(t *testing.T) {
	var got payload
	var gotQuery string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("送信内容を読めません: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":"1","channel_id":"2"}`))
	}))
	defer server.Close()

	c := NewWebhookClient(server.URL+"/api/webhooks/1/"+testToken, "123")
	message := "今日の20時から配信予定の枠立てました！\nhttps://www.youtube.com/watch?v=abc"
	if err := c.SendMessage(message); err != nil {
		t.Fatalf("SendMessage() error = %v", err)
	}

	if want := "<@&123>\n" + message; got.Content != want {
		t.Errorf("content = %q, want %q", got.Content, want)
	}
	if len(got.AllowedMentions.Roles) != 1 || got.AllowedMentions.Roles[0] != "123" {
		t.Errorf("allowed_mentions.roles = %v, want [123]", got.AllowedMentions.Roles)
	}
	if gotQuery != "wait=true" {
		t.Errorf("query = %q, want %q", gotQuery, "wait=true")
	}
}

// TestSendMessageAPIError は、Discord がエラーを返したときに SendMessage がエラーを返すことを確かめる。
func TestSendMessageAPIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"Unknown Webhook"}`, http.StatusNotFound)
	}))
	defer server.Close()

	c := NewWebhookClient(server.URL+"/api/webhooks/1/"+testToken, "123")
	err := c.SendMessage("テスト")
	if err == nil {
		t.Fatal("Discord がエラーを返したのに SendMessage() がエラーを返さない")
	}
	if strings.Contains(err.Error(), testToken) {
		t.Errorf("エラーに Webhook のトークンが入っている: %q", err.Error())
	}
}

// TestSendMessageErrorMasksWebhookURL は、通信エラーのときに、エラーに Webhook URL のトークンが入らないことを確かめる。
func TestSendMessageErrorMasksWebhookURL(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	url := server.URL + "/api/webhooks/1/" + testToken
	server.Close()

	c := NewWebhookClient(url, "123")
	err := c.SendMessage("テスト")
	if err == nil {
		t.Fatal("接続できないのに SendMessage() がエラーを返さない")
	}
	if strings.Contains(err.Error(), testToken) {
		t.Errorf("エラーに Webhook のトークンが入っている: %q", err.Error())
	}
}
