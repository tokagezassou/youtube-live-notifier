package usecase

import (
	"strings"
	"testing"
	"time"

	"github.com/tokagezassou/youtube-live-notifier/model"
	"github.com/tokagezassou/youtube-live-notifier/repository"
)

// testScheduled はテスト用の配信予定時刻。
var testScheduled = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

func TestInStartCheckWindow(t *testing.T) {
	doc := repository.StreamDocument{ID: "a", ScheduledStartTime: testScheduled}

	tests := []struct {
		name string
		now  time.Time
		want bool
	}{
		{"予定の31分前は問い合わせない", testScheduled.Add(-31 * time.Minute), false},
		{"予定のちょうど30分前は問い合わせない", testScheduled.Add(-30 * time.Minute), false},
		{"予定の29分前は問い合わせる", testScheduled.Add(-29 * time.Minute), true},
		{"予定時刻は問い合わせる", testScheduled, true},
		{"予定の249分後は問い合わせる", testScheduled.Add(249 * time.Minute), true},
		{"予定のちょうど250分後は問い合わせない", testScheduled.Add(250 * time.Minute), false},
		{"予定の130分前（以前の開始時刻）は問い合わせない", testScheduled.Add(-130 * time.Minute), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := inStartCheckWindow(tt.now, doc); got != tt.want {
				t.Errorf("inStartCheckWindow() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestInStartCheckWindowWithoutSchedule(t *testing.T) {
	doc := repository.StreamDocument{ID: "a", CreatedAt: testScheduled}
	if !inStartCheckWindow(testScheduled.Add(-24*time.Hour), doc) {
		t.Error("予定時刻がない枠は常に問い合わせる")
	}
}

func TestMonitoringExpired(t *testing.T) {
	tests := []struct {
		name string
		doc  repository.StreamDocument
		now  time.Time
		want bool
	}{
		{
			"予定のちょうど250分後はまだ監視する",
			repository.StreamDocument{ScheduledStartTime: testScheduled},
			testScheduled.Add(250 * time.Minute),
			false,
		},
		{
			"予定の250分を過ぎたら監視をやめる",
			repository.StreamDocument{ScheduledStartTime: testScheduled},
			testScheduled.Add(250*time.Minute + time.Second),
			true,
		},
		{
			"予定時刻がない枠は保存した時刻から数える",
			repository.StreamDocument{CreatedAt: testScheduled},
			testScheduled.Add(250*time.Minute + time.Second),
			true,
		},
		{
			"予定時刻がない枠は保存して250分以内なら監視する",
			repository.StreamDocument{CreatedAt: testScheduled},
			testScheduled.Add(249 * time.Minute),
			false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := monitoringExpired(tt.now, tt.doc); got != tt.want {
				t.Errorf("monitoringExpired() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestScheduleChanged(t *testing.T) {
	jst := time.FixedZone("Asia/Tokyo", 9*60*60)

	tests := []struct {
		name    string
		stored  time.Time
		fetched time.Time
		want    bool
	}{
		{"予定時刻が変わったら更新する", testScheduled, testScheduled.Add(time.Hour), true},
		{"予定時刻が同じなら更新しない", testScheduled, testScheduled, false},
		{"タイムゾーンが違っても同じ時刻なら更新しない", testScheduled, testScheduled.In(jst), false},
		{"問い合わせた結果に予定時刻がなければ更新しない", testScheduled, time.Time{}, false},
		{"保存している予定時刻がなく、問い合わせた結果にあれば更新する", time.Time{}, testScheduled, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := scheduleChanged(tt.stored, tt.fetched); got != tt.want {
				t.Errorf("scheduleChanged() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestNewStreamCandidate(t *testing.T) {
	tests := []struct {
		name   string
		stored repository.StreamDocument
		exists bool
		want   bool
	}{
		{"まだ保存していない枠は問い合わせる", repository.StreamDocument{}, false, true},
		{"監視中の枠は問い合わせない", repository.StreamDocument{ShouldNotify: true}, true, false},
		{"監視を終えた枠は問い合わせる", repository.StreamDocument{ShouldNotify: false}, true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := newStreamCandidate(tt.stored, tt.exists); got != tt.want {
				t.Errorf("newStreamCandidate() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestShouldResume(t *testing.T) {
	// 12/10 21:00（日本時間）の予定で監視を終えた枠を、9日後に確かめる。
	now := testScheduled.Add(9 * 24 * time.Hour)
	next := now.Add(3 * time.Hour)
	stopped := repository.StreamDocument{ID: "a", ScheduledStartTime: testScheduled}

	tests := []struct {
		name    string
		stored  repository.StreamDocument
		fetched model.LiveInfo
		want    bool
	}{
		{
			"予定時刻が未来に変わった枠は再開する",
			stopped,
			model.LiveInfo{Status: model.StatusUpcoming, ScheduledStartTime: next},
			true,
		},
		{
			"予定時刻なしで保存した枠も、未来の予定が付いたら再開する",
			repository.StreamDocument{ID: "a"},
			model.LiveInfo{Status: model.StatusUpcoming, ScheduledStartTime: next},
			true,
		},
		{
			"監視中の枠は再開しない",
			repository.StreamDocument{ID: "a", ScheduledStartTime: testScheduled, ShouldNotify: true},
			model.LiveInfo{Status: model.StatusUpcoming, ScheduledStartTime: next},
			false,
		},
		{
			"予定時刻が変わっていない枠（始まらないまま残っている枠）は再開しない",
			stopped,
			model.LiveInfo{Status: model.StatusUpcoming, ScheduledStartTime: testScheduled},
			false,
		},
		{
			"予定時刻が未来でも、保存している値と同じなら再開しない（予定より早く始まり、開始通知を送った枠）",
			repository.StreamDocument{ID: "a", ScheduledStartTime: next},
			model.LiveInfo{Status: model.StatusUpcoming, ScheduledStartTime: next},
			false,
		},
		{
			"予定時刻が変わっていても、過去なら再開しない",
			stopped,
			model.LiveInfo{Status: model.StatusUpcoming, ScheduledStartTime: now.Add(-time.Minute)},
			false,
		},
		{
			"予定時刻がなければ再開しない",
			stopped,
			model.LiveInfo{Status: model.StatusUpcoming},
			false,
		},
		{
			"配信中の枠は再開しない（開始通知を送った後の配信）",
			stopped,
			model.LiveInfo{Status: model.StatusLive, ScheduledStartTime: next},
			false,
		},
		{
			"終わった配信は再開しない",
			stopped,
			model.LiveInfo{Status: model.StatusNone, ScheduledStartTime: next},
			false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := shouldResume(now, tt.stored, tt.fetched); got != tt.want {
				t.Errorf("shouldResume() = %v, want %v", got, tt.want)
			}
		})
	}
}

// testNow はリマインドと通知文のテスト用の現在時刻（2026/12/9(水) 12:00 日本時間）。
var testNow = time.Date(2026, 12, 9, 12, 0, 0, 0, jst)

func TestScheduledTimeText(t *testing.T) {
	tests := []struct {
		name string
		t    time.Time
		now  time.Time
		want string
	}{
		{"今日のちょうどの時", time.Date(2026, 12, 9, 20, 0, 0, 0, jst), testNow, "今日の20時"},
		{"今日の分あり", time.Date(2026, 12, 9, 20, 30, 0, 0, jst), testNow, "今日の20:30"},
		{"分が1桁なら0で埋める", time.Date(2026, 12, 9, 20, 5, 0, 0, jst), testNow, "今日の20:05"},
		{"今日以外は日付と曜日", time.Date(2026, 12, 10, 20, 0, 0, 0, jst), testNow, "12/10(木)の20時"},
		{"予定時刻が UTC でも日本時間で書く", time.Date(2026, 12, 9, 15, 0, 0, 0, time.UTC), testNow, "12/10(木)の0時"},
		{
			"現在時刻が UTC でも日本時間の日付で今日か判定する",
			time.Date(2026, 12, 10, 20, 0, 0, 0, jst),
			time.Date(2026, 12, 9, 15, 30, 0, 0, time.UTC), // 日本時間 12/10 0:30
			"今日の20時",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := scheduledTimeText(tt.t, tt.now); got != tt.want {
				t.Errorf("scheduledTimeText() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestClockText(t *testing.T) {
	tests := []struct {
		name string
		t    time.Time
		want string
	}{
		{"ちょうどの時", time.Date(2026, 12, 9, 20, 0, 0, 0, jst), "20時"},
		{"分あり", time.Date(2026, 12, 9, 20, 30, 0, 0, jst), "20:30"},
		{"分が1桁なら0で埋める", time.Date(2026, 12, 9, 20, 5, 0, 0, jst), "20:05"},
		{"0時", time.Date(2026, 12, 10, 0, 0, 0, 0, jst), "0時"},
		{"UTC でも日本時間で書く", time.Date(2026, 12, 9, 11, 0, 0, 0, time.UTC), "20時"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := clockText(tt.t); got != tt.want {
				t.Errorf("clockText() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRemindCandidate(t *testing.T) {
	tests := []struct {
		name string
		doc  repository.StreamDocument
		want bool
	}{
		{"前日に保存した枠は候補", repository.StreamDocument{CreatedAt: time.Date(2026, 12, 8, 20, 0, 0, 0, jst)}, true},
		{"前日の23:59:59に保存した枠は候補", repository.StreamDocument{CreatedAt: time.Date(2026, 12, 8, 23, 59, 59, 0, jst)}, true},
		{"2日前に保存した枠は候補", repository.StreamDocument{CreatedAt: time.Date(2026, 12, 7, 20, 0, 0, 0, jst)}, true},
		{"当日の0時に保存した枠は候補にしない", repository.StreamDocument{CreatedAt: time.Date(2026, 12, 9, 0, 0, 0, 0, jst)}, false},
		{"当日の朝に保存した枠は候補にしない", repository.StreamDocument{CreatedAt: time.Date(2026, 12, 9, 8, 0, 0, 0, jst)}, false},
		{
			"保存した時刻が UTC でも日本時間の日付で判定する（UTC では前日でも日本時間で当日なら候補にしない）",
			repository.StreamDocument{CreatedAt: time.Date(2026, 12, 8, 15, 0, 0, 0, time.UTC)}, // 日本時間 12/9 0:00
			false,
		},
		{
			"リマインド済みの枠は候補にしない",
			repository.StreamDocument{CreatedAt: time.Date(2026, 12, 8, 20, 0, 0, 0, jst), Reminded: true},
			false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := remindCandidate(testNow, tt.doc); got != tt.want {
				t.Errorf("remindCandidate() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestRemindScheduled(t *testing.T) {
	upcoming := func(t time.Time) model.LiveInfo {
		return model.LiveInfo{Status: model.StatusUpcoming, ScheduledStartTime: t}
	}

	tests := []struct {
		name    string
		fetched model.LiveInfo
		want    bool
	}{
		{"今日の夜に予定している枠には送る", upcoming(time.Date(2026, 12, 9, 20, 0, 0, 0, jst)), true},
		{"今日の23:59に予定している枠には送る", upcoming(time.Date(2026, 12, 9, 23, 59, 0, 0, jst)), true},
		{"予定時刻が UTC でも日本時間で今日なら送る", upcoming(time.Date(2026, 12, 9, 11, 0, 0, 0, time.UTC)), true},
		{"明日の0時に予定している枠には送らない", upcoming(time.Date(2026, 12, 10, 0, 0, 0, 0, jst)), false},
		{"明日に延期された枠には送らない", upcoming(time.Date(2026, 12, 10, 20, 0, 0, 0, jst)), false},
		{"予定時刻を過ぎた枠には送らない", upcoming(time.Date(2026, 12, 9, 10, 0, 0, 0, jst)), false},
		{"予定時刻がちょうど今の枠には送らない", upcoming(testNow), false},
		{"予定時刻がない枠には送らない", upcoming(time.Time{}), false},
		{
			"配信が始まっている枠には送らない",
			model.LiveInfo{Status: model.StatusLive, ScheduledStartTime: time.Date(2026, 12, 9, 20, 0, 0, 0, jst)},
			false,
		},
		{
			"ライブ配信ではなくなった枠には送らない",
			model.LiveInfo{Status: model.StatusNone, ScheduledStartTime: time.Date(2026, 12, 9, 20, 0, 0, 0, jst)},
			false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := remindScheduled(testNow, tt.fetched); got != tt.want {
				t.Errorf("remindScheduled() = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestMessagesContainTimeAndURL は、通知文に配信予定時刻と URL が入ることを確かめる。
// あわせて、時刻の前後の文字が重なっていない（「今日の今日の」「20時時」「20:30時」など）ことと、
// Discord のロールのメンション（discord パッケージで付ける。Nostr には要らない）が入っていないことを確かめる。
// 文面そのものは変えることがあるので確かめない。
func TestMessagesContainTimeAndURL(t *testing.T) {
	url := "https://www.youtube.com/watch?v=abc"
	at := func(hour, min int) model.LiveInfo {
		return model.LiveInfo{
			ID:                 "abc",
			URL:                url,
			ScheduledStartTime: time.Date(2026, 12, 9, hour, min, 0, 0, jst),
		}
	}

	tests := []struct {
		name    string
		msg     string
		want    []string
		notWant []string
	}{
		{
			"枠立て通知（ちょうどの時）", newStreamMessage(at(20, 0), testNow),
			[]string{"今日の20時", url}, []string{"<@&", "20時時"},
		},
		{
			"枠立て通知（分あり）", newStreamMessage(at(20, 30), testNow),
			[]string{"今日の20:30", url}, []string{"<@&", "20:30時"},
		},
		{
			// リマインドは今日の配信だけに送るので、日付（「今日の」）を付けない。
			"リマインド通知（ちょうどの時）", remindMessage(at(20, 0)),
			[]string{"20時", url}, []string{"<@&", "今日の", "20時時"},
		},
		{
			"リマインド通知（分あり）", remindMessage(at(20, 30)),
			[]string{"20:30", url}, []string{"<@&", "今日の", "20:30時"},
		},
		{
			"開始通知", startedMessage(repository.StreamDocument{ID: "abc", URL: url}),
			[]string{url}, []string{"<@&"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, want := range tt.want {
				if !strings.Contains(tt.msg, want) {
					t.Errorf("通知文に %q が入っていない: %q", want, tt.msg)
				}
			}
			for _, notWant := range tt.notWant {
				if strings.Contains(tt.msg, notWant) {
					t.Errorf("通知文に %q が入っている: %q", notWant, tt.msg)
				}
			}
		})
	}
}
