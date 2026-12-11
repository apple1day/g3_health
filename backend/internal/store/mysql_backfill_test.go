package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/apple1day/g3_health/backend/internal/snapshot"
)

func backfillValue(t *testing.T, day, zone string, generated time.Time, steps float64) snapshot.Snapshot {
	t.Helper()
	v := value(t, generated)
	v.Day, v.TimeZone = day, zone
	v.Activity.Steps = &steps
	v.HeartRate.Status = "empty"
	v.HeartRate.BPM, v.HeartRate.MeasuredAt = nil, nil
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	v, err = snapshot.Parse(raw, time.Now())
	if err != nil {
		t.Fatal("invalid synthetic backfill fixture", err)
	}
	return v
}

func assertSnapshot(t *testing.T, got Record, want snapshot.Snapshot, receipt time.Time) {
	t.Helper()
	a, err := json.Marshal(got.Snapshot)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) || !got.ReceivedAt.Equal(receipt) {
		t.Fatal("readback changed the snapshot or its original acknowledgement")
	}
}

func TestMySQLBackfillOutOfOrderAndExactReadback(t *testing.T) {
	s := testDB(t)
	ctx := context.Background()
	base := time.Now().UTC().Truncate(24 * time.Hour).Add(-48 * time.Hour)
	items := []snapshot.Snapshot{
		value(t, base.Add(12*time.Hour)),
		value(t, base.Add(-30*24*time.Hour+12*time.Hour)),
		value(t, base.Add(-24*time.Hour+12*time.Hour)),
	}
	receipts := make([]time.Time, len(items))
	for i, v := range items {
		received, err := s.Put(ctx, v)
		if err != nil {
			t.Fatalf("out-of-order day %s was rejected: %v", v.Day, err)
		}
		receipts[i] = received
		latest, err := s.Latest(ctx)
		if err != nil || latest.Snapshot.Day != items[0].Day {
			t.Fatal("historical insertion moved the latest pointer backwards", err)
		}
	}
	for i, v := range items {
		for _, revision := range []*time.Time{nil, &v.GeneratedAt} {
			row, err := s.Snapshot(ctx, v.Day, v.TimeZone, revision)
			if err != nil {
				t.Fatal("could not read back a stored historical day", err)
			}
			assertSnapshot(t, row, v, receipts[i])
		}
	}
	want := items[1]
	missingRevision := want.GeneratedAt.Add(time.Nanosecond)
	for _, query := range []struct {
		day, zone string
		revision  *time.Time
	}{
		{want.Day, want.TimeZone, &missingRevision},
		{items[2].Day, want.TimeZone, &want.GeneratedAt},
		{want.Day, "Asia/Shanghai", &want.GeneratedAt},
		{"2000-01-01", "UTC", nil},
	} {
		if _, err := s.Snapshot(ctx, query.day, query.zone, query.revision); !errors.Is(err, ErrNotFound) {
			t.Fatal("readback substituted another day, timezone or revision", err)
		}
	}
	if err := s.DeleteAll(ctx); err != nil {
		t.Fatal(err)
	}
	for _, v := range items {
		for _, revision := range []*time.Time{nil, &v.GeneratedAt} {
			if _, err := s.Snapshot(ctx, v.Day, v.TimeZone, revision); !errors.Is(err, ErrNotFound) {
				t.Fatal("deleted historical snapshot remained readable", err)
			}
		}
	}
	if _, err := s.Latest(ctx); !errors.Is(err, ErrNotFound) {
		t.Fatal("latest survived deletion", err)
	}
}

func TestMySQLBackfillCorrectionsAndImmutableRetries(t *testing.T) {
	s := testDB(t)
	ctx := context.Background()
	base := time.Now().UTC().Truncate(24 * time.Hour).Add(-48 * time.Hour)
	oldDay := base.AddDate(0, 0, -3).Format("2006-01-02")
	original := backfillValue(t, oldDay, "UTC", base.Add(-60*time.Hour), 100)
	originalReceipt, err := s.Put(ctx, original)
	if err != nil {
		t.Fatal(err)
	}
	current := value(t, base.Add(time.Hour))
	currentReceipt, err := s.Put(ctx, current)
	if err != nil {
		t.Fatal(err)
	}
	correction := backfillValue(t, oldDay, "UTC", base.Add(2*time.Hour), 900)
	correctionReceipt, err := s.Put(ctx, correction)
	if err != nil {
		t.Fatal("a later reading could not correct its historical day", err)
	}
	latest, err := s.Latest(ctx)
	if err != nil {
		t.Fatal(err)
	}
	assertSnapshot(t, latest, current, currentReceipt)
	dayLatest, err := s.Snapshot(ctx, oldDay, "UTC", nil)
	if err != nil {
		t.Fatal(err)
	}
	assertSnapshot(t, dayLatest, correction, correctionReceipt)
	for _, candidate := range []struct {
		value   snapshot.Snapshot
		receipt time.Time
	}{{original, originalReceipt}, {correction, correctionReceipt}} {
		received, err := s.Put(ctx, candidate.value)
		if err != nil || !received.Equal(candidate.receipt) {
			t.Fatal("stored revision retry was not idempotent after a correction", err)
		}
		readback, err := s.Snapshot(ctx, oldDay, "UTC", &candidate.value.GeneratedAt)
		if err != nil {
			t.Fatal(err)
		}
		assertSnapshot(t, readback, candidate.value, candidate.receipt)
	}
	for _, conflict := range []snapshot.Snapshot{
		backfillValue(t, oldDay, "UTC", original.GeneratedAt, 101),
		backfillValue(t, oldDay, "UTC", correction.GeneratedAt, 901),
		backfillValue(t, oldDay, "UTC", correction.GeneratedAt.Add(-time.Nanosecond), 800),
	} {
		if _, err := s.Put(ctx, conflict); !errors.Is(err, ErrConflict) {
			t.Fatal("different content reused a revision or an unrecorded stale revision was accepted", err)
		}
	}
	page, err := s.List(ctx, Filter{Page: 1, PageSize: 20})
	if err != nil || page.Total != 3 {
		t.Fatal("retries or conflicts created additional records", page.Total, err)
	}
}

func TestMySQLSameTimestampAcrossDaysAndTimeZones(t *testing.T) {
	s := testDB(t)
	ctx := context.Background()
	generated := time.Now().UTC().Truncate(24 * time.Hour).Add(-36 * time.Hour)
	day := generated.Format("2006-01-02")
	earlier := generated.AddDate(0, 0, -1).Format("2006-01-02")
	items := []snapshot.Snapshot{
		backfillValue(t, day, "UTC", generated, 100),
		backfillValue(t, earlier, "UTC", generated, 200),
		backfillValue(t, day, "Asia/Shanghai", generated, 300),
	}
	ids := make([]int64, 0, len(items))
	for _, v := range items {
		receipt, err := s.Put(ctx, v)
		if err != nil {
			t.Fatal("timestamp collision across distinct day/timezone buckets", err)
		}
		row, err := s.Snapshot(ctx, v.Day, v.TimeZone, &v.GeneratedAt)
		if err != nil {
			t.Fatal(err)
		}
		assertSnapshot(t, row, v, receipt)
		ids = append(ids, row.ID)
	}
	rows, err := s.Days(ctx, Filter{From: earlier, To: day})
	if err != nil || len(rows) != 2 {
		t.Fatal("daily aggregation joined unrelated rows with the same timestamp", len(rows), err)
	}
	if rows[0].Snapshot.Day != earlier || rows[1].Snapshot.Day != day || rows[1].Snapshot.TimeZone != "Asia/Shanghai" || *rows[1].Snapshot.Activity.Steps != 300 {
		t.Fatal("daily aggregation lost deterministic latest-revision selection")
	}
	latest, err := s.Latest(ctx)
	if err != nil || latest.ID != rows[1].ID {
		t.Fatal("global latest disagrees with day/revision/id ordering", err)
	}
	for n := 1; n <= len(items); n++ {
		page, err := s.List(ctx, Filter{Page: n, PageSize: 1})
		if err != nil || page.Total != 3 || len(page.Items) != 1 || page.Items[0].ID != ids[len(items)-n] {
			t.Fatal("equal-timestamp pagination dropped or repeated a distinct bucket", n, err)
		}
	}
}

func TestMySQLConcurrentBackfillsAndDuplicateReceipts(t *testing.T) {
	s := testDB(t)
	ctx := context.Background()
	generated := time.Now().UTC().Truncate(24 * time.Hour).Add(-36 * time.Hour)
	const buckets, copies = 12, 3
	items := make([]snapshot.Snapshot, buckets)
	for i := range items {
		items[i] = backfillValue(t, generated.AddDate(0, 0, -i).Format("2006-01-02"), "UTC", generated, float64(i+1))
	}
	type result struct {
		bucket  int
		receipt time.Time
		err     error
	}
	results := make(chan result, buckets*copies)
	var workers sync.WaitGroup
	for i, v := range items {
		for j := 0; j < copies; j++ {
			workers.Add(1)
			go func(bucket int, candidate snapshot.Snapshot) {
				defer workers.Done()
				receipt, err := s.Put(ctx, candidate)
				results <- result{bucket, receipt, err}
			}(i, v)
		}
	}
	workers.Wait()
	close(results)
	first := map[int]time.Time{}
	for got := range results {
		if got.err != nil {
			t.Fatal("concurrent distinct-day write or identical retry failed", got.err)
		}
		if receipt, ok := first[got.bucket]; ok && !got.receipt.Equal(receipt) {
			t.Fatal("concurrent retries received different acknowledgements")
		}
		first[got.bucket] = got.receipt
	}
	latest, err := s.Latest(ctx)
	if err != nil || latest.Snapshot.Day != items[0].Day {
		t.Fatal("concurrent backfill replaced the newest local day", err)
	}
	page, err := s.List(ctx, Filter{Page: 1, PageSize: 20})
	if err != nil || page.Total != buckets {
		t.Fatal("concurrent retries duplicated or dropped historical days", page.Total, err)
	}
}

func TestMySQLSnapshotWriteRollsBackWhenLatestUpdateFails(t *testing.T) {
	s := testDB(t)
	ctx := context.Background()
	base := time.Now().UTC().Truncate(24 * time.Hour).Add(-48 * time.Hour)
	original := value(t, base.Add(time.Hour))
	receipt, err := s.Put(ctx, original)
	if err != nil {
		t.Fatal(err)
	}
	trigger := "`" + strings.Trim(s.state, "`") + "_reject_update`"
	if _, err := s.DB.ExecContext(ctx, "CREATE TRIGGER "+trigger+" BEFORE UPDATE ON "+s.state+" FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='synthetic latest update failure'"); err != nil {
		t.Fatal(err)
	}
	candidate := value(t, base.Add(25*time.Hour))
	if _, err := s.Put(ctx, candidate); err == nil {
		t.Fatal("failed transaction was acknowledged")
	}
	if _, err := s.Snapshot(ctx, candidate.Day, candidate.TimeZone, &candidate.GeneratedAt); !errors.Is(err, ErrNotFound) {
		t.Fatal("failed latest update left an uncommitted snapshot readable", err)
	}
	latest, err := s.Latest(ctx)
	if err != nil {
		t.Fatal(err)
	}
	assertSnapshot(t, latest, original, receipt)
}

func TestMySQLMigrateLegacySnapshotsPreservesRecordsAndReceipts(t *testing.T) {
	s := testDB(t)
	ctx := context.Background()
	// Recreate only this test's isolated table with the original unique timestamp
	// index. No production database or pre-existing user table is ever selected.
	if _, err := s.DB.ExecContext(ctx, "DROP TABLE "+s.table); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecContext(ctx, `CREATE TABLE `+s.table+` (
 id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
 generated_ns BIGINT NOT NULL,
 received_ns BIGINT NOT NULL,
 local_day CHAR(10) NOT NULL,
 time_zone VARCHAR(80) NOT NULL,
 digest CHAR(64) NOT NULL,
 steps DOUBLE NULL,
 sleep_minutes DOUBLE NULL,
 active_energy_kcal DOUBLE NULL,
 heart_rate_bpm DOUBLE NULL,
 payload JSON NOT NULL,
 UNIQUE KEY uq_generated (generated_ns),
 KEY idx_day_generated (local_day,generated_ns)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4`); err != nil {
		t.Fatal(err)
	}
	base := time.Now().UTC().Truncate(24 * time.Hour).Add(-72 * time.Hour)
	values := []snapshot.Snapshot{value(t, base.Add(time.Hour)), value(t, base.Add(25*time.Hour))}
	receipts := []time.Time{base.Add(2 * time.Hour), base.Add(26 * time.Hour)}
	digests := make([]string, len(values))
	for i, v := range values {
		payload, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		// Prior versions had no daily heart-rate keys at all. Keep the old
		// canonical bytes even if a future encoder starts emitting null keys.
		for _, key := range []string{"averageBpm", "minimumBpm", "maximumBpm"} {
			payload = bytes.ReplaceAll(payload, []byte(`,"`+key+`":null`), nil)
		}
		hash := sha256.Sum256(payload)
		digests[i] = hex.EncodeToString(hash[:])
		if _, err := s.DB.ExecContext(ctx, "INSERT INTO "+s.table+" (id,generated_ns,received_ns,local_day,time_zone,digest,payload) VALUES (?,?,?,?,?,?,?)", 40+i, v.GeneratedAt.UnixNano(), receipts[i].UnixNano(), v.Day, v.TimeZone, digests[i], string(payload)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.DB.ExecContext(ctx, "UPDATE "+s.state+" SET latest_id=41,schema_version=1 WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	if err := s.CheckSnapshotSchema(ctx); err == nil {
		t.Fatal("unmigrated storage advertised the new snapshot protocol")
	}
	for i := 0; i < 2; i++ {
		if err := s.migrateSnapshots(ctx); err != nil {
			t.Fatal("legacy migration was not repeatable", err)
		}
	}
	if err := s.CheckSnapshotSchema(ctx); err != nil {
		t.Fatal("successfully migrated storage was not ready", err)
	}
	for i, v := range values {
		row, err := s.Snapshot(ctx, v.Day, v.TimeZone, &v.GeneratedAt)
		if err != nil || row.ID != int64(40+i) {
			t.Fatal("migration lost a row or changed its ID", err)
		}
		assertSnapshot(t, row, v, receipts[i])
		var digest string
		if err := s.DB.QueryRowContext(ctx, "SELECT digest FROM "+s.table+" WHERE id=?", row.ID).Scan(&digest); err != nil || digest != digests[i] {
			t.Fatal("migration rewrote the old content digest", err)
		}
		retried, err := s.Put(ctx, v)
		if err != nil || !retried.Equal(receipts[i]) {
			t.Fatal("legacy receipt could not confirm an exact retry", err)
		}
	}
	// Equal timestamps in a new bucket must now work, proving the old global
	// uniqueness constraint is gone while the stored legacy rows remain.
	other := backfillValue(t, base.AddDate(0, 0, -1).Format("2006-01-02"), "UTC", values[1].GeneratedAt, 77)
	if _, err := s.Put(ctx, other); err != nil {
		t.Fatal("migrated database still rejects cross-day timestamp reuse", err)
	}
	page, err := s.List(ctx, Filter{Page: 1, PageSize: 20})
	if err != nil || page.Total != 3 {
		t.Fatal("migration/retry changed the number of legacy records", err)
	}
	latest, err := s.Latest(ctx)
	if err != nil || latest.ID != 41 {
		t.Fatal("migration or subsequent backfill regressed the current snapshot", err)
	}
}
