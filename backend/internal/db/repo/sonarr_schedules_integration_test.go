//go:build integration

package repo

import (
	"context"
	"testing"
	"time"

	"github.com/artyomsv/marauder/backend/internal/domain"
	"github.com/google/uuid"
)

// Exercises the migration and SQL gate against a real PostgreSQL when
// MARAUDER_TEST_DB_URL points at a throwaway database.
func TestIntegration_SonarrScheduleControlsOnlyLinkedTopic(t *testing.T) {
	pool := integrationPool(t)
	ctx := context.Background()
	userID := seedUser(t, pool)
	linked := seedTopic(t, pool, userID, domain.TopicStatusActive, map[string]any{"source": "sonarr"})
	ordinary := seedTopic(t, pool, userID, domain.TopicStatusActive, nil)
	var instanceID uuid.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO sonarr_instances (name, enabled, url, owner_user_id)
 VALUES ($1,true,'http://sonarr.invalid',$2) RETURNING id`, "integration-"+uuid.NewString(), userID).Scan(&instanceID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM sonarr_instances WHERE id=$1`, instanceID) })
	schedules := NewSonarrSchedules(pool)
	topics := NewTopics(pool)
	unlinked, err := schedules.ListUnlinkedByUser(ctx, userID)
	if err != nil || len(unlinked) != 1 || unlinked[0].ID != linked.ID {
		t.Fatalf("unlinked Sonarr topics=%v err=%v", unlinked, err)
	}
	if err := schedules.Bind(ctx, linked.ID, instanceID, 7, 2, 3); err != nil {
		t.Fatal(err)
	}
	unlinked, err = schedules.ListUnlinkedByUser(ctx, userID)
	if err != nil || len(unlinked) != 0 {
		t.Fatalf("bound topic still unlinked: %v err=%v", unlinked, err)
	}
	if got := dueIDs(t, topics, nil, linked.ID, ordinary.ID); got[linked.ID] || !got[ordinary.ID] {
		t.Fatalf("pending schedule due set=%v", got)
	}
	today := time.Now().UTC().Truncate(24 * time.Hour)
	if err := schedules.SetState(ctx, linked.ID, "checking", &today); err != nil {
		t.Fatal(err)
	}
	current := reload(t, pool, linked.ID)
	nextCheck := time.Now().UTC().Add(30 * time.Minute)
	if err := topics.RecordCheckResult(ctx, current, "", false, nextCheck, "", ""); err != nil {
		t.Fatal(err)
	}
	if err := schedules.SetState(ctx, linked.ID, "checking", &today); err != nil {
		t.Fatal(err)
	}
	if got := reload(t, pool, linked.ID).NextCheckAt; !got.Equal(nextCheck) {
		t.Fatalf("unchanged calendar reset 30-minute check: %s != %s", got, nextCheck)
	}
	if got := dueIDs(t, topics, nil, linked.ID); !got[linked.ID] {
		t.Fatal("airing season topic not due")
	}
	if err := schedules.SetState(ctx, linked.ID, "waiting", ptrTime(today.Add(7*24*time.Hour))); err != nil {
		t.Fatal(err)
	}
	if got := dueIDs(t, topics, nil, linked.ID); got[linked.ID] {
		t.Fatal("imported episode still due while waiting")
	}
	if err := schedules.ActivateDue(ctx, instanceID, today.Add(8*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := dueIDs(t, topics, nil, linked.ID); !got[linked.ID] {
		t.Fatal("cached air date did not activate topic")
	}
	if err := topics.UpdateStatus(ctx, linked.ID, userID, domain.TopicStatusPaused); err != nil {
		t.Fatal(err)
	}
	if err := schedules.SetState(ctx, linked.ID, "checking", &today); err != nil {
		t.Fatal(err)
	}
	if err := topics.VerifyCheckState(ctx, reload(t, pool, linked.ID)); err != ErrStaleCheckResult {
		t.Fatalf("paused topic allowed client delivery: %v", err)
	}
	if got := dueIDs(t, topics, nil, linked.ID); got[linked.ID] {
		t.Fatal("manually paused topic became due")
	}
	if err := topics.UpdateStatus(ctx, linked.ID, userID, domain.TopicStatusActive); err != nil {
		t.Fatal(err)
	}
	if got := dueIDs(t, topics, nil, linked.ID); !got[linked.ID] {
		t.Fatal("resumed airing topic not due")
	}
	if err := schedules.SetState(ctx, linked.ID, "season_complete", nil); err != nil {
		t.Fatal(err)
	}
	if got := dueIDs(t, topics, nil, linked.ID); got[linked.ID] {
		t.Fatal("completed season still due")
	}
	list, err := schedules.ListByUser(ctx, userID)
	if err != nil || len(list) != 1 || list[0].SeriesID != 7 || list[0].SeasonNumber != 2 {
		t.Fatalf("schedule list=%v err=%v", list, err)
	}
}

func ptrTime(t time.Time) *time.Time { return &t }

func TestIntegration_ManualSonarrBindingAndImportClaim(t *testing.T) {
	pool := integrationPool(t)
	ctx := context.Background()
	userID := seedUser(t, pool)
	topic := seedTopic(t, pool, userID, domain.TopicStatusActive, nil)
	var instanceID uuid.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO sonarr_instances (name, enabled, url, owner_user_id)
 VALUES ($1,true,'http://sonarr.invalid',$2) RETURNING id`, "manual-"+uuid.NewString(), userID).Scan(&instanceID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM sonarr_instances WHERE id=$1`, instanceID) })
	schedules := NewSonarrSchedules(pool)
	if err := schedules.BindManual(ctx, topic.ID, instanceID, 7, 2); err != nil {
		t.Fatal(err)
	}
	got, err := schedules.GetByTopic(ctx, topic.ID)
	if err != nil || got == nil || got.SeriesID != 7 || got.SeasonNumber != 2 {
		t.Fatalf("manual binding: %+v, %v", got, err)
	}
	if err := schedules.SetWarning(ctx, topic.ID, "test warning"); err != nil {
		t.Fatal(err)
	}
	got, err = schedules.GetByTopic(ctx, topic.ID)
	if err != nil || got.LastWarning != "test warning" {
		t.Fatalf("warning: %+v, %v", got, err)
	}
	claimed, err := schedules.ClaimImport(ctx, topic.ID, "hash", "/file.mkv", 30*time.Minute)
	if err != nil || !claimed {
		t.Fatalf("first claim=%v, %v", claimed, err)
	}
	claimed, err = schedules.ClaimImport(ctx, topic.ID, "hash", "/file.mkv", 30*time.Minute)
	if err != nil || claimed {
		t.Fatalf("duplicate claim=%v, %v", claimed, err)
	}
	if err := schedules.ReleaseImport(ctx, topic.ID, "hash", "/file.mkv"); err != nil {
		t.Fatal(err)
	}
	claimed, err = schedules.ClaimImport(ctx, topic.ID, "hash", "/file.mkv", 30*time.Minute)
	if err != nil || !claimed {
		t.Fatalf("retry claim=%v, %v", claimed, err)
	}
	if err := schedules.SetState(ctx, topic.ID, "waiting", ptrTime(time.Now().Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	if err := schedules.BindManual(ctx, topic.ID, instanceID, 7, 1); err != nil {
		t.Fatal(err)
	}
	got, err = schedules.GetByTopic(ctx, topic.ID)
	if err != nil || got.SeasonNumber != 1 || got.State != "pending" || got.NextEpisodeAt != nil {
		t.Fatalf("rebind: %+v, %v", got, err)
	}
	if err := schedules.Unbind(ctx, topic.ID, userID); err != nil {
		t.Fatal(err)
	}
	got, err = schedules.GetByTopic(ctx, topic.ID)
	if err != nil || got != nil {
		t.Fatalf("unbind: %+v, %v", got, err)
	}
}
