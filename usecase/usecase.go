package usecase

import (
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/tokagezassou/youtube-live-notifier/discord"
	"github.com/tokagezassou/youtube-live-notifier/model"
	"github.com/tokagezassou/youtube-live-notifier/nostr"
	"github.com/tokagezassou/youtube-live-notifier/repository"
	"github.com/tokagezassou/youtube-live-notifier/youtube"
)

// 開始チェックの監視時間帯。配信予定時刻の startCheckBefore 前から startCheckAfter 後までの枠を問い合わせる。
// startCheckAfter を過ぎた枠は監視をやめる。
const (
	startCheckBefore = 30 * time.Minute
	startCheckAfter  = 250 * time.Minute
)

// jst は日本時間。通知文の日時と、リマインド通知の「今日」「前日以前」の判定に使う。
var jst = time.FixedZone("Asia/Tokyo", 9*60*60)

type NotifierUsecase struct {
	youtubeClient *youtube.Client
	// db            *repository.MemoryDB
	db            *repository.FirestoreDB
	discordClient *discord.WebhookClient
	// nostrClient は nil のことがある。nil なら Nostr には送らない（NOSTR_SECRET_KEY が空のとき）。
	nostrClient *nostr.Client
}

// NewNotifierUsecase は、usecase を作る。nc が nil なら Nostr には送らない。
func NewNotifierUsecase(
	yt *youtube.Client,
	// db *repository.MemoryDB,
	db *repository.FirestoreDB,
	dc *discord.WebhookClient,
	nc *nostr.Client,
) *NotifierUsecase {
	return &NotifierUsecase{
		youtubeClient: yt,
		db:            db,
		discordClient: dc,
		nostrClient:   nc,
	}
}

// notify は、通知文 message を Discord と Nostr（nostrClient が nil でなければ）に送る。
// 送り先ごとに独立して送り、一方に送れなくても、もう一方には送る。送れなくても再送しない。
// kind（「枠立て通知」など）と detail（「ID: xxx」など）はログに使う。どれか 1 つの送り先に送れたら true を返す。
func (u *NotifierUsecase) notify(kind, detail, message string) bool {
	sent := false

	if err := u.discordClient.SendMessage(message); err != nil {
		log.Printf("%sエラー (Discord, %s): %v", kind, detail, err)
	} else {
		log.Printf("%sを送信 (Discord, %s)", kind, detail)
		sent = true
	}

	if u.nostrClient != nil {
		if err := u.nostrClient.Post(message); err != nil {
			log.Printf("%sエラー (Nostr, %s): %v", kind, detail, err)
		} else {
			log.Printf("%sを送信 (Nostr, %s)", kind, detail)
			sent = true
		}
	}

	return sent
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

// newStreamCandidate は、新着チェックで videos.list に問い合わせる枠かを返す。
// stored は Firestore に保存しているドキュメントで、exists はそれがあるか。
// まだ保存していない枠と、監視を終えた枠（別の日の配信に使い回されることがある）を問い合わせる。
// 監視中の枠は、開始チェックと定期確認に任せる。
func newStreamCandidate(stored repository.StreamDocument, exists bool) bool {
	return !exists || !stored.ShouldNotify
}

// shouldResume は、監視を終えた枠 stored が別の日時の配信に使い回されていて、監視を再開すべきかを返す。
// fetched は videos.list で取り直した状態。upcoming で、配信予定時刻が now より後で、保存している値と違えば再開する。
// 監視を終えた枠は、ふつうは配信が始まった枠か、予定時刻を大きく過ぎた枠なので、どちらもこの条件には当てはまらない。
func shouldResume(now time.Time, stored repository.StreamDocument, fetched model.LiveInfo) bool {
	return !stored.ShouldNotify &&
		fetched.Status == model.StatusUpcoming &&
		fetched.ScheduledStartTime.After(now) &&
		scheduleChanged(stored.ScheduledStartTime, fetched.ScheduledStartTime)
}

// processNewStreams は、lives のうちまだ保存していない枠を保存し、監視を終えた後で使い回された枠の監視を再開する。
// どちらも、配信予定の枠なら枠立て通知を送る。
func (u *NotifierUsecase) processNewStreams(lives []model.LiveInfo) (string, error) {
	ids := make([]string, 0, len(lives))
	for _, l := range lives {
		ids = append(ids, l.ID)
	}

	stored, err := u.db.GetStreams(ids)
	if err != nil {
		return "", fmt.Errorf("保存済みの枠の取得エラー: %w", err)
	}

	var newCandidateIDs []string
	candidateMap := make(map[string]model.LiveInfo)

	for _, l := range lives {
		doc, exists := stored[l.ID]
		if !newStreamCandidate(doc, exists) {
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

	now := time.Now()
	for _, id := range newCandidateIDs {
		info := candidateMap[id]
		old, exists := stored[id]

		apiInfo, ok := apiDetails[id]
		if !ok {
			// 監視を終えた枠は毎回問い合わせるので、ログが増えすぎないよう、新着のときだけ出す。
			if !exists {
				log.Printf("詳細が取得できなかったため新着処理をスキップ (ID: %s)", id)
			}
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
		if exists && !shouldResume(now, old, info) {
			continue
		}

		isStream := (info.Status == model.StatusUpcoming || info.Status == model.StatusLive)

		doc := repository.StreamDocument{
			ID:                 info.ID,
			Title:              info.Title,
			URL:                info.URL,
			ScheduledStartTime: info.ScheduledStartTime,
			ShouldNotify:       isStream,
			CreatedAt:          now,
		}

		save := u.db.Create
		if exists {
			save = u.db.Resume
		}
		saved, err := save(doc)
		if err != nil {
			log.Printf("保存失敗のため通知スキップ (ID: %s): %v", info.ID, err)
			continue
		}
		if !saved {
			log.Printf("ほかの処理が先に保存していたため通知スキップ (ID: %s)", info.ID)
			continue
		}
		if exists {
			log.Printf("使い回された枠の監視を再開 (ID: %s, 予定: %s → %s)", info.ID, old.ScheduledStartTime, info.ScheduledStartTime)
		}

		if info.Status == model.StatusUpcoming {
			u.notify("枠立て通知",
				fmt.Sprintf("ID: %s, 予定: %s", info.ID, info.ScheduledStartTime),
				newStreamMessage(info, now))
		}
	}

	return "新着を確認しました", nil
}

// sameDateJST は、a と b が日本時間で同じ日付かを返す。
func sameDateJST(a, b time.Time) bool {
	ay, am, ad := a.In(jst).Date()
	by, bm, bd := b.In(jst).Date()
	return ay == by && am == bm && ad == bd
}

// startOfDayJST は、t の日付（日本時間）の 0 時を返す。
func startOfDayJST(t time.Time) time.Time {
	y, m, d := t.In(jst).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, jst)
}

// clockText は、通知文に書く時刻 t を日本時間で、日付を付けずに返す。
// ちょうどの時なら「H時」、それ以外は「H:MM」。例：「20時」「20:30」
func clockText(t time.Time) string {
	jstTime := t.In(jst)
	if jstTime.Minute() == 0 {
		return fmt.Sprintf("%d時", jstTime.Hour())
	}
	return fmt.Sprintf("%d:%02d", jstTime.Hour(), jstTime.Minute())
}

// scheduledTimeText は、通知文に書く配信予定時刻 t を日本時間で、日付を付けて返す。
// 日付は now と同じ日なら「今日」、それ以外は「M/D(曜)」。時刻の書き方は clockText と同じ。
// 例：「今日の20時」「12/10(木)の20:30」
func scheduledTimeText(t, now time.Time) string {
	japaneseWeekdays := [...]string{"日", "月", "火", "水", "木", "金", "土"}
	jstTime := t.In(jst)

	var dateStr string
	if sameDateJST(jstTime, now) {
		dateStr = "今日"
	} else {
		dateStr = fmt.Sprintf("%d/%d(%s)", jstTime.Month(), jstTime.Day(), japaneseWeekdays[jstTime.Weekday()])
	}

	return dateStr + "の" + clockText(t)
}

// 通知文は Discord と Nostr で同じものを送る。Discord のロールのメンションは discord パッケージで、
// Nostr のハッシュタグは nostr パッケージで付けるので、ここでは入れない。

// newStreamMessage は、枠立て通知の文面を組み立てる。
func newStreamMessage(l model.LiveInfo, now time.Time) string {
	message := scheduledTimeText(l.ScheduledStartTime, now) + "から配信予定の枠立てました！高評価よろしくもーあちっ！\n"
	message += l.URL

	return message
}

// remindMessage は、配信当日のリマインド通知の文面を組み立てる。
// l.ScheduledStartTime には、送る直前に videos.list で取り直した配信予定時刻が入っている。
// 送るのは今日の配信だけなので、時刻には日付を付けない（clockText。「20時」「20:30」）。
func remindMessage(l model.LiveInfo) string {
	timeStr := clockText(l.ScheduledStartTime)

	message := "こんもあ！\n今日も" + timeStr + "から配信やります！\nかまってかまって(^O^)\n"
	message += l.URL

	return message
}

// startedMessage は、配信開始通知の文面を組み立てる。
func startedMessage(doc repository.StreamDocument) string {
	message := "配信開始しました！今日も「ただいまもあち」待っとるけーん💖\n"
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

		u.notify("開始通知", "ID: "+doc.ID, startedMessage(doc))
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

// remindCandidate は、枠がリマインド通知の候補（videos.list で問い合わせ直す枠）かを返す。
// まだリマインド通知を送っておらず、前日以前（日本時間）に保存した枠が候補になる。
// 保存した時刻（CreatedAt）は枠立て通知を送った時刻なので、当日に枠立て通知を送った枠にはリマインドしない。
func remindCandidate(now time.Time, doc repository.StreamDocument) bool {
	return !doc.Reminded && doc.CreatedAt.Before(startOfDayJST(now))
}

// remindScheduled は、videos.list で取り直した状態 fetched から、リマインド通知を送る枠かを返す。
// 状態が upcoming で、配信予定時刻が今日（日本時間）の now より後の枠に送る。
// 予定時刻を過ぎてもまだ始まっていない枠には送らない。
func remindScheduled(now time.Time, fetched model.LiveInfo) bool {
	if fetched.Status != model.StatusUpcoming || fetched.ScheduledStartTime.IsZero() {
		return false
	}
	return sameDateJST(fetched.ScheduledStartTime, now) && fetched.ScheduledStartTime.After(now)
}

// RemindTodayStreams は、前日以前に立てられた今日の配信の枠に、リマインド通知を送る。
// 間違った情報（中止・延期された枠、変わる前の予定時刻）で送らないよう、送る直前に監視中の枠を videos.list で
// 問い合わせ直し、通知文の時刻も取り直した値で書く。
//
// リマインドしたことを保存してから通知を送る。ほかの処理が先に保存していたとき（Cloud Scheduler の再試行など）は送らない。
func (u *NotifierUsecase) RemindTodayStreams() (string, error) {
	targets, err := u.db.GetShouldNotifyStreams()
	if err != nil {
		return "", fmt.Errorf("通知対象取得エラー: %w", err)
	}

	now := time.Now()
	var ids []string
	docs := make(map[string]repository.StreamDocument, len(targets))
	for _, t := range targets {
		if remindCandidate(now, t) {
			ids = append(ids, t.ID)
			docs[t.ID] = t
		}
	}
	if len(ids) == 0 {
		return "【リマインド】 候補なし", nil
	}

	apiDetails, err := u.youtubeClient.FetchStreamDetails(ids)
	if err != nil {
		return "", fmt.Errorf("リマインドの枠の確認エラー: %w", err)
	}

	sentCount := 0
	for _, id := range ids {
		apiInfo, exists := apiDetails[id]
		if !exists {
			log.Printf("警告: APIから動画データが返されなかったためリマインドしません (ID: %s)", id)
			continue
		}
		if !remindScheduled(now, apiInfo) {
			continue
		}

		marked, err := u.db.MarkReminded(id)
		if err != nil {
			log.Printf("保存失敗のためリマインドをスキップ (ID: %s): %v", id, err)
			continue
		}
		if !marked {
			log.Printf("ほかの処理が先にリマインドを記録していたためスキップ (ID: %s)", id)
			continue
		}

		doc := docs[id]
		info := model.LiveInfo{
			ID:                 doc.ID,
			Title:              doc.Title,
			URL:                doc.URL,
			Status:             apiInfo.Status,
			ScheduledStartTime: apiInfo.ScheduledStartTime,
		}
		if u.notify("リマインド通知",
			fmt.Sprintf("ID: %s, 予定: %s", id, info.ScheduledStartTime),
			remindMessage(info)) {
			sentCount++
		}
	}

	return fmt.Sprintf("【リマインド】 %d件を確認しました（リマインド通知: %d件）", len(ids), sentCount), nil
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
