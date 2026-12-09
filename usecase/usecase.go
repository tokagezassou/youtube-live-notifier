package usecase

import (
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/tokagezassou/youtube-live-notifier/discord"
	"github.com/tokagezassou/youtube-live-notifier/model"
	"github.com/tokagezassou/youtube-live-notifier/repository"
	"github.com/tokagezassou/youtube-live-notifier/youtube"
)

// 開始チェックの監視時間帯。配信予定時刻の startCheckBefore 前から startCheckAfter 後までの枠を問い合わせる。
// startCheckAfter を過ぎた枠は監視をやめる。
const (
	startCheckBefore = 30 * time.Minute
	startCheckAfter  = 250 * time.Minute
)

type NotifierUsecase struct {
	youtubeClient *youtube.Client
	// db            *repository.MemoryDB
	db            *repository.FirestoreDB
	discordClient *discord.WebhookClient
	roleID        string
}

func NewNotifierUsecase(
	yt *youtube.Client,
	// db *repository.MemoryDB,
	db *repository.FirestoreDB,
	dc *discord.WebhookClient,
	roleID string,
) *NotifierUsecase {
	return &NotifierUsecase{
		youtubeClient: yt,
		db:            db,
		discordClient: dc,
		roleID:        roleID,
	}
}

func (u *NotifierUsecase) CheckAndNotify() (string, error) {
	var resultMessages []string

	newMsg, err := u.checkNewStreams()
	if err != nil {
		return "", fmt.Errorf("新着チェックエラー: %w", err)
	}
	resultMessages = append(resultMessages, "【新着チェック】 "+newMsg)

	startMsg, err := u.checkStreamStarted()
	if err != nil {
		return "", fmt.Errorf("開始チェックエラー: %w", err)
	}
	resultMessages = append(resultMessages, "【開始チェック】 "+startMsg)

	return strings.Join(resultMessages, "\n"), nil
}

func (u *NotifierUsecase) checkNewStreams() (string, error) {
	lives, err := u.youtubeClient.FetchLatestLives()
	if err != nil {
		return "", err
	}
	return u.processNewStreams(lives)
}

func (u *NotifierUsecase) processNewStreams(lives []model.LiveInfo) (string, error) {
	ids := make([]string, 0, len(lives))
	for _, l := range lives {
		ids = append(ids, l.ID)
	}

	existing, err := u.db.GetExistingIDs(ids)
	if err != nil {
		return "", fmt.Errorf("既存ID取得エラー: %w", err)
	}

	var newCandidateIDs []string
	candidateMap := make(map[string]model.LiveInfo)

	for _, l := range lives {
		if existing[l.ID] {
			continue
		}
		newCandidateIDs = append(newCandidateIDs, l.ID)
		candidateMap[l.ID] = l
	}

	if len(newCandidateIDs) == 0 {
		return "新着なし", nil
	}

	apiDetails, err := u.youtubeClient.FetchStreamDetails(newCandidateIDs)
	if err != nil {
		return "", err
	}

	for _, id := range newCandidateIDs {
		info := candidateMap[id]

		apiInfo, ok := apiDetails[id]
		if !ok {
			log.Printf("詳細が取得できなかったため新着処理をスキップ (ID: %s)", id)
			continue
		}

		info.Status = apiInfo.Status
		info.ScheduledStartTime = apiInfo.ScheduledStartTime

		if info.Status != model.StatusUpcoming && info.Status != model.StatusLive {
			continue
		}
		if info.Status == model.StatusUpcoming && info.ScheduledStartTime.IsZero() {
			continue
		}

		isStream := (info.Status == model.StatusUpcoming || info.Status == model.StatusLive)

		doc := repository.StreamDocument{
			ID:                 info.ID,
			Title:              info.Title,
			URL:                info.URL,
			ScheduledStartTime: info.ScheduledStartTime,
			ShouldNotify:       isStream,
			CreatedAt:          time.Now(),
		}

		created, err := u.db.Create(doc)
		if err != nil {
			log.Printf("保存失敗のため通知スキップ (ID: %s): %v", info.ID, err)
			continue
		}
		if !created {
			log.Printf("ほかの処理が先に保存していたため通知スキップ (ID: %s)", info.ID)
			continue
		}

		if info.Status == model.StatusUpcoming {
			message := u.newStreamMessage(info)
			if err := u.discordClient.SendMessage(message, u.roleID); err != nil {
				log.Printf("枠立て通知エラー (ID: %s): %v", info.ID, err)
			} else {
				log.Printf("枠立て通知を送信 (ID: %s, 予定: %s)", info.ID, info.ScheduledStartTime)
			}
		}
	}

	return "新着を確認しました", nil
}

func (u *NotifierUsecase) newStreamMessage(l model.LiveInfo) string {
	jst := time.FixedZone("Asia/Tokyo", 9*60*60)
	japaneseWeekdays := []string{"日", "月", "火", "水", "木", "金", "土"}

	jstTime := l.ScheduledStartTime.In(jst)
	weekdayIdx := jstTime.Weekday()
	weekdayStr := japaneseWeekdays[weekdayIdx]

	now := time.Now().In(jst)
	var dateStr string
	if jstTime.Year() == now.Year() &&
		jstTime.Month() == now.Month() &&
		jstTime.Day() == now.Day() {
		dateStr = "今日"
	} else {
		dateStr = fmt.Sprintf("%d/%d(%s)", jstTime.Month(), jstTime.Day(), weekdayStr)
	}

	var timeStr string
	if jstTime.Minute() == 0 {
		timeStr = fmt.Sprintf("%sの%d時", dateStr, jstTime.Hour())
	} else {
		timeStr = fmt.Sprintf("%sの%d:%02d", dateStr, jstTime.Hour(), jstTime.Minute())
	}

	message := fmt.Sprintf("<@&%s>\n", u.roleID)
	message += timeStr + "から配信予定の枠立てました！高評価よろしくもーあちっ！\n"
	message += l.URL

	return message
}

func (u *NotifierUsecase) startedMessage(doc repository.StreamDocument) string {
	message := fmt.Sprintf("<@&%s>\n", u.roleID)
	message += "配信開始しました！今日も「ただいまもあち」待っとるけーん💖\n"
	message += doc.URL
	return message
}

// monitoringExpired は、枠の監視を終える時刻（配信予定時刻の startCheckAfter 後）を過ぎたかを返す。
// 予定時刻がない枠は、保存した時刻（CreatedAt）から数える。
func monitoringExpired(now time.Time, doc repository.StreamDocument) bool {
	base := doc.ScheduledStartTime
	if base.IsZero() {
		base = doc.CreatedAt
	}
	return now.After(base.Add(startCheckAfter))
}

// inStartCheckWindow は、開始チェックで枠を問い合わせる時間帯（配信予定時刻の startCheckBefore 前から
// startCheckAfter 後まで）に入っているかを返す。予定時刻がない枠は常に問い合わせる。
func inStartCheckWindow(now time.Time, doc repository.StreamDocument) bool {
	if doc.ScheduledStartTime.IsZero() {
		return true
	}
	return now.After(doc.ScheduledStartTime.Add(-startCheckBefore)) &&
		now.Before(doc.ScheduledStartTime.Add(startCheckAfter))
}

// scheduleChanged は、問い合わせた配信予定時刻 fetched で、保存している予定時刻 stored を更新すべきかを返す。
// 問い合わせた結果に予定時刻がないときは、保存している値を消さないよう更新しない。
func scheduleChanged(stored, fetched time.Time) bool {
	return !fetched.IsZero() && !fetched.Equal(stored)
}

// stopMonitoring は、枠の監視をやめる。ほかの処理が先に監視をやめていたときは何もしない。
func (u *NotifierUsecase) stopMonitoring(id string) {
	if _, err := u.db.StopNotify(id); err != nil {
		log.Printf("監視終了の保存に失敗 (ID: %s): %v", id, err)
	}
}

// applyStatus は、videos.list で取り直した状態に応じて、枠の監視をやめ、配信が始まっていれば開始通知を送る。
// 開始チェックと定期確認の両方から呼ぶ。開始通知を送ったら true を返す。
//
// 監視をやめる保存に成功してから開始通知を送る。ほかの処理が先に監視をやめていたとき（同じ枠を同時に
// live と判定したとき）は、そちらが通知を送るので、ここでは送らない。
func (u *NotifierUsecase) applyStatus(doc repository.StreamDocument, status string) bool {
	switch status {
	case model.StatusNone:
		u.stopMonitoring(doc.ID)
		return false

	case model.StatusLive:
		stopped, err := u.db.StopNotify(doc.ID)
		if err != nil {
			log.Printf("保存失敗のため通知スキップ (ID: %s): %v", doc.ID, err)
			return false
		}
		if !stopped {
			log.Printf("ほかの処理が先に監視を終えていたため通知スキップ (ID: %s)", doc.ID)
			return false
		}

		if err := u.discordClient.SendMessage(u.startedMessage(doc), u.roleID); err != nil {
			log.Printf("Discord通知エラー (ID: %s): %v", doc.ID, err)
		} else {
			log.Printf("開始通知を送信 (ID: %s)", doc.ID)
		}
		return true
	}
	return false
}

func (u *NotifierUsecase) checkStreamStarted() (string, error) {
	targets, err := u.db.GetShouldNotifyStreams()
	if err != nil {
		return "", fmt.Errorf("通知対象取得エラー: %w", err)
	}
	if len(targets) == 0 {
		return "監視対象なし", nil
	}

	now := time.Now()
	var checkIDs []string
	docs := make(map[string]repository.StreamDocument, len(targets))
	for _, t := range targets {
		if monitoringExpired(now, t) {
			u.stopMonitoring(t.ID)
			continue
		}
		if inStartCheckWindow(now, t) {
			checkIDs = append(checkIDs, t.ID)
			docs[t.ID] = t
		}
	}

	if len(checkIDs) == 0 {
		return "時間内の監視対象なし", nil
	}

	apiDetails, err := u.youtubeClient.FetchStreamDetails(checkIDs)
	if err != nil {
		return "", err
	}

	notifiedCount := 0
	for _, id := range checkIDs {
		apiInfo, exists := apiDetails[id]
		if !exists {
			log.Printf("警告: APIから動画データが返されませんでした (ID: %s)。次回の周期で再試行します。", id)
			continue
		}

		if u.applyStatus(docs[id], apiInfo.Status) {
			notifiedCount++
		}
	}

	return fmt.Sprintf("%d件の開始状況をチェックしました（通知: %d件）", len(checkIDs), notifiedCount), nil
}

// RefreshAndNotify は、監視中の枠をすべて videos.list で問い合わせ直す（枠の定期確認）。
// 配信予定時刻が変わっていれば Firestore の予定時刻を更新し、配信が始まっていれば開始通知を送り、
// ライブ配信ではなくなっていれば監視をやめる。
func (u *NotifierUsecase) RefreshAndNotify() (string, error) {
	targets, err := u.db.GetShouldNotifyStreams()
	if err != nil {
		return "", fmt.Errorf("通知対象取得エラー: %w", err)
	}
	if len(targets) == 0 {
		return "【定期確認】 監視対象なし", nil
	}

	ids := make([]string, 0, len(targets))
	for _, t := range targets {
		ids = append(ids, t.ID)
	}

	apiDetails, err := u.youtubeClient.FetchStreamDetails(ids)
	if err != nil {
		return "", fmt.Errorf("定期確認エラー: %w", err)
	}

	updatedCount := 0
	notifiedCount := 0
	for _, t := range targets {
		apiInfo, exists := apiDetails[t.ID]
		if !exists {
			log.Printf("警告: APIから動画データが返されませんでした (ID: %s)。次回の周期で再試行します。", t.ID)
			continue
		}

		if apiInfo.Status == model.StatusUpcoming && scheduleChanged(t.ScheduledStartTime, apiInfo.ScheduledStartTime) {
			if err := u.db.UpdateScheduledStartTime(t.ID, apiInfo.ScheduledStartTime); err != nil {
				log.Printf("予定時刻の更新に失敗 (ID: %s): %v", t.ID, err)
			} else {
				log.Printf("予定時刻を更新 (ID: %s, %s → %s)", t.ID, t.ScheduledStartTime, apiInfo.ScheduledStartTime)
				updatedCount++
			}
		}

		if u.applyStatus(t, apiInfo.Status) {
			notifiedCount++
		}
	}

	return fmt.Sprintf("【定期確認】 %d件を確認しました（予定時刻の更新: %d件、開始通知: %d件）",
		len(targets), updatedCount, notifiedCount), nil
}

func (u *NotifierUsecase) SearchAndNotify() (string, error) {
	lives, err := u.youtubeClient.SearchUpcomingLives()
	if err != nil {
		return "", fmt.Errorf("search.list エラー: %w", err)
	}

	msg, err := u.processNewStreams(lives)
	if err != nil {
		return "", fmt.Errorf("search経由の新着チェックエラー: %w", err)
	}

	return "【search経由】 " + msg, nil
}
