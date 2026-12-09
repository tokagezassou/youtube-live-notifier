package usecase

import (
	"testing"
	"time"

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
