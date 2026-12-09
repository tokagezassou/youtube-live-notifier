package repository

import (
	"context"
	"fmt"
	"log"
	"time"

	"cloud.google.com/go/firestore"
	"google.golang.org/api/iterator"
	"google.golang.org/api/option"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type StreamDocument struct {
	ID                 string
	Title              string
	URL                string
	ScheduledStartTime time.Time
	ShouldNotify       bool
	CreatedAt          time.Time
	// Reminded は、配信当日のリマインド通知を送ったか。このフィールドを足す前に保存したドキュメントにはないが、
	// 読み込むと false になる。
	Reminded bool
}

type FirestoreDB struct {
	client *firestore.Client
}

func NewFirestoreDB(ctx context.Context, projectID string, credPath string) (*FirestoreDB, error) {
	var client *firestore.Client
	var err error
	databaseID := "youtube-live-notifier-db"

	if credPath != "" {
		client, err = firestore.NewClientWithDatabase(ctx, projectID, databaseID,
			option.WithAuthCredentialsFile(option.ServiceAccount, credPath))
	} else {
		client, err = firestore.NewClientWithDatabase(ctx, projectID, databaseID)
	}

	if err != nil {
		return nil, err
	}
	return &FirestoreDB{client: client}, nil
}

func (db *FirestoreDB) Close() error {
	return db.client.Close()
}

// Create は、枠のドキュメントがまだないときだけ作成する。作成できたら true を返す。
// すでにある（ほかの処理が先に作成していた）ときは、何もせず false を返す。
// 上書きしないので、同じ新着を同時に見つけても枠立て通知が 2 回送られず、
// 監視を終えた枠の ShouldNotify を true に戻すこともない。
// 理由は docs/design.md の「通知の重複を防ぐ仕組み」を参照。
func (db *FirestoreDB) Create(doc StreamDocument) (bool, error) {
	ctx := context.Background()
	_, err := db.client.Collection("streams").Doc(doc.ID).Create(ctx, doc)
	if status.Code(err) == codes.AlreadyExists {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("Firestore作成 (ID: %s): %w", doc.ID, err)
	}
	return true, nil
}

// StopNotify は、枠の ShouldNotify を false にして監視をやめる。
// ShouldNotify がまだ true のときだけ false にし、false にできたら true を返す。
// すでに false だった（ほかの処理が先に監視をやめていた）ときは、何もせず false を返す。
// 確認と書き込みをトランザクションで 1 回の操作にして、同じ枠に開始通知が 2 回送られないようにする。
// 理由は docs/design.md の「通知の重複を防ぐ仕組み」を参照。
func (db *FirestoreDB) StopNotify(id string) (bool, error) {
	ctx := context.Background()
	ref := db.client.Collection("streams").Doc(id)

	var stopped bool
	err := db.client.RunTransaction(ctx, func(ctx context.Context, tx *firestore.Transaction) error {
		// 競合したときは関数ごとやり直されるので、毎回初期化する。
		stopped = false

		snap, err := tx.Get(ref)
		if err != nil {
			return err
		}
		var s StreamDocument
		if err := snap.DataTo(&s); err != nil {
			return err
		}
		if !s.ShouldNotify {
			return nil
		}

		if err := tx.Update(ref, []firestore.Update{{Path: "ShouldNotify", Value: false}}); err != nil {
			return err
		}
		stopped = true
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("Firestore監視終了 (ID: %s): %w", id, err)
	}
	return stopped, nil
}

// MarkReminded は、枠の Reminded を true にして、リマインド通知を送ったことを記録する。
// Reminded がまだ false のときだけ true にし、true にできたら true を返す。
// すでに true だった（ほかの処理が先に記録していた）ときは、何もせず false を返す。
// 確認と書き込みをトランザクションで 1 回の操作にして、同じ枠にリマインド通知が 2 回送られないようにする。
// 理由は docs/design.md の「通知の重複を防ぐ仕組み」を参照。
func (db *FirestoreDB) MarkReminded(id string) (bool, error) {
	ctx := context.Background()
	ref := db.client.Collection("streams").Doc(id)

	var marked bool
	err := db.client.RunTransaction(ctx, func(ctx context.Context, tx *firestore.Transaction) error {
		// 競合したときは関数ごとやり直されるので、毎回初期化する。
		marked = false

		snap, err := tx.Get(ref)
		if err != nil {
			return err
		}
		var s StreamDocument
		if err := snap.DataTo(&s); err != nil {
			return err
		}
		if s.Reminded {
			return nil
		}

		if err := tx.Update(ref, []firestore.Update{{Path: "Reminded", Value: true}}); err != nil {
			return err
		}
		marked = true
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("Firestoreリマインド記録 (ID: %s): %w", id, err)
	}
	return marked, nil
}

// UpdateScheduledStartTime は、枠の配信予定時刻だけを書き換える。
// ほかのフィールドは書き換えないので、同時に StopNotify が動いても ShouldNotify を上書きしない。
func (db *FirestoreDB) UpdateScheduledStartTime(id string, t time.Time) error {
	ctx := context.Background()
	_, err := db.client.Collection("streams").Doc(id).
		Update(ctx, []firestore.Update{{Path: "ScheduledStartTime", Value: t}})
	if err != nil {
		return fmt.Errorf("Firestore予定時刻更新 (ID: %s): %w", id, err)
	}
	return nil
}

func (db *FirestoreDB) GetExistingIDs(ids []string) (map[string]bool, error) {
	result := make(map[string]bool)
	if len(ids) == 0 {
		return result, nil
	}
	ctx := context.Background()

	refs := make([]*firestore.DocumentRef, 0, len(ids))
	for _, id := range ids {
		refs = append(refs, db.client.Collection("streams").Doc(id))
	}

	docs, err := db.client.GetAll(ctx, refs)
	if err != nil {
		return nil, fmt.Errorf("Firestore GetAll: %w", err)
	}
	for _, d := range docs {
		if d.Exists() {
			result[d.Ref.ID] = true
		}
	}
	return result, nil
}

func (db *FirestoreDB) GetShouldNotifyStreams() ([]StreamDocument, error) {
	ctx := context.Background()
	var targets []StreamDocument

	iter := db.client.Collection("streams").
		Where("ShouldNotify", "==", true).
		Documents(ctx)
	defer iter.Stop()

	for {
		doc, err := iter.Next()
		if err == iterator.Done {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("Firestore通知対象取得: %w", err)
		}

		var s StreamDocument
		err = doc.DataTo(&s)
		if err != nil {
			log.Printf("データ変換エラー (ID: %s): %v", doc.Ref.ID, err)
			continue
		}
		targets = append(targets, s)
	}
	return targets, nil
}
