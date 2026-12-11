package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"testing"
	"time"

	"github.com/apple1day/g3_health/backend/internal/config"
	"github.com/apple1day/g3_health/backend/internal/snapshot"
	"github.com/apple1day/g3_health/backend/internal/store"
	"github.com/apple1day/g3_health/backend/internal/testutil"
)

func backfillBody(t *testing.T, generated time.Time, day, zone string) []byte {
	t.Helper()
	var v map[string]any
	if e := json.Unmarshal(testutil.Raw(generated), &v); e != nil {
		t.Fatal(e)
	}
	v["day"], v["timeZone"] = day, zone
	v["heartRate"] = map[string]any{"status": "ok", "averageBpm": 68, "minimumBpm": 50, "maximumBpm": 115}
	raw, e := json.Marshal(v)
	if e != nil {
		t.Fatal(e)
	}
	return raw
}

func readbackURL(day, zone string, generated *time.Time) string {
	query := url.Values{"day": {day}, "timeZone": {zone}}
	if generated != nil {
		query.Set("generatedAt", generated.Format(time.RFC3339Nano))
	}
	return "/v1/snapshot?" + query.Encode()
}

func TestBackfillContractReceiptsReadbackAndLatest(t *testing.T) {
	repo := &fake{}
	router := New(config.Default(), repo)
	generated := time.Now().UTC().Add(-time.Minute)
	day := generated.Format("2006-01-02")
	past := generated.AddDate(0, 0, -2)
	pastDay := past.Format("2006-01-02")
	zone := "UTC"

	var health struct {
		Status                  string `json:"status"`
		APIVersion              int    `json:"apiVersion"`
		SnapshotProtocolVersion int    `json:"snapshotProtocolVersion"`
	}
	w := call(router, "GET", "/healthz", "", nil)
	if e := json.Unmarshal(w.Body.Bytes(), &health); e != nil || health.Status != "ok" || health.APIVersion != 1 || health.SnapshotProtocolVersion != 2 {
		t.Fatalf("capability discovery failed: %s (%v)", w.Body.String(), e)
	}
	if w = call(router, "PUT", "/v1/snapshot", "", testutil.Raw(generated)); w.Code != 200 {
		t.Fatal("today upload failed", w.Code)
	}
	// This has the old client's historical generation time, plus Cassette's
	// optional aggregate heart-rate fields. Today's upload cannot reject it.
	raw := backfillBody(t, past, pastDay, zone)
	w = call(router, "PUT", "/v1/snapshot", "", raw)
	if w.Code != 200 {
		t.Fatalf("historical upload failed: %d %s", w.Code, w.Body.String())
	}
	var receipt struct {
		ReceivedAt  time.Time `json:"receivedAt"`
		GeneratedAt time.Time `json:"generatedAt"`
		Day         string    `json:"day"`
		TimeZone    string    `json:"timeZone"`
		Protocol    int       `json:"snapshotProtocolVersion"`
	}
	if e := json.Unmarshal(w.Body.Bytes(), &receipt); e != nil || receipt.ReceivedAt.IsZero() || receipt.Protocol != 2 || receipt.Day != pastDay || receipt.TimeZone != zone || !receipt.GeneratedAt.Equal(past) {
		t.Fatalf("receipt is not bound to the uploaded revision: %s (%v)", w.Body.String(), e)
	}
	firstReceipt := receipt.ReceivedAt
	// An existing iPhone decoding only receivedAt still accepts this response.
	var legacyReceipt struct {
		ReceivedAt time.Time `json:"receivedAt"`
	}
	if e := json.Unmarshal(w.Body.Bytes(), &legacyReceipt); e != nil || !legacyReceipt.ReceivedAt.Equal(firstReceipt) {
		t.Fatal("legacy receipt compatibility lost", e)
	}
	// A late-arriving correction is assembled today but belongs to the past day.
	correctionTime := generated.Add(20 * time.Second)
	correction := backfillBody(t, correctionTime, pastDay, zone)
	if w = call(router, "PUT", "/v1/snapshot", "", correction); w.Code != 200 {
		t.Fatal("historical correction rejected", w.Code, w.Body.String())
	}
	for _, tc := range []struct {
		path, wantDay string
		wantGenerated time.Time
	}{
		{"/v1/snapshot", day, generated},
		{readbackURL(pastDay, zone, nil), pastDay, correctionTime},
		{readbackURL(pastDay, zone, &past), pastDay, past},
	} {
		w = call(router, "GET", tc.path, "", nil)
		var record store.Record
		if e := json.Unmarshal(w.Body.Bytes(), &record); w.Code != 200 || e != nil || record.Snapshot.Day != tc.wantDay || !record.Snapshot.GeneratedAt.Equal(tc.wantGenerated) {
			t.Fatalf("wrong snapshot at %s: %d %s (%v)", tc.path, w.Code, w.Body.String(), e)
		}
		if tc.wantDay == pastDay && record.Snapshot.HeartRate.AverageBPM == nil {
			t.Fatal("daily heart-rate fields lost during storage/readback")
		}
		if tc.wantGenerated.Equal(past) && !record.ReceivedAt.Equal(firstReceipt) {
			t.Fatal("exact readback did not recover the original upload receipt")
		}
	}
	// A response-lost retry is idempotent even after this day was superseded.
	w = call(router, "PUT", "/v1/snapshot", "", raw)
	if e := json.Unmarshal(w.Body.Bytes(), &receipt); w.Code != 200 || e != nil || !receipt.ReceivedAt.Equal(firstReceipt) || len(repo.records) != 3 {
		t.Fatalf("old revision retry duplicated or lost its receipt: %d %s (%v)", w.Code, w.Body.String(), e)
	}
	missing := past.Add(time.Second)
	if w = call(router, "GET", readbackURL(pastDay, zone, &missing), "", nil); w.Code != 404 {
		t.Fatal("missing exact revision silently returned a different one", w.Code)
	}
	if w = call(router, "GET", readbackURL(pastDay, "Asia/Shanghai", &past), "", nil); w.Code != 404 {
		t.Fatal("readback crossed time-zone bucket", w.Code)
	}
	if w = call(router, "DELETE", "/v1/snapshot", "", nil); w.Code != 204 {
		t.Fatal("delete failed", w.Code)
	}
	if w = call(router, "GET", readbackURL(pastDay, zone, &past), "", nil); w.Code != 404 {
		t.Fatal("deleted revision still readable", w.Code)
	}
}

func TestBackfillConflictIsScopedAndDoesNotClaimSuccess(t *testing.T) {
	router := New(config.Default(), &fake{})
	generated := time.Now().UTC().Add(-time.Minute)
	day := generated.AddDate(0, 0, -2).Format("2006-01-02")
	raw := backfillBody(t, generated, day, "UTC")
	if w := call(router, "PUT", "/v1/snapshot", "", raw); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var changed map[string]any
	json.Unmarshal(raw, &changed)
	changed["activity"].(map[string]any)["steps"] = 9000
	different, _ := json.Marshal(changed)
	for _, body := range [][]byte{different, backfillBody(t, generated.Add(-time.Second), day, "UTC")} {
		w := call(router, "PUT", "/v1/snapshot", "", body)
		var conflict map[string]any
		if e := json.Unmarshal(w.Body.Bytes(), &conflict); w.Code != 409 || e != nil || conflict["code"] != "snapshot_revision_conflict" || conflict["receivedAt"] != nil {
			t.Fatalf("conflict must retain the unconfirmed upload: %d %s (%v)", w.Code, w.Body.String(), e)
		}
	}
	// The same timestamp in other independent date/zone buckets is valid.
	for _, raw := range [][]byte{
		backfillBody(t, generated, day, "Asia/Shanghai"),
		backfillBody(t, generated, generated.AddDate(0, 0, -3).Format("2006-01-02"), "UTC"),
	} {
		if w := call(router, "PUT", "/v1/snapshot", "", raw); w.Code != 200 {
			t.Fatal("independent bucket rejected", w.Code, w.Body.String())
		}
	}
}

func TestSnapshotLookupRejectsAmbiguousOrInvalidSelectors(t *testing.T) {
	router := New(config.Default(), &fake{})
	for _, query := range []string{
		"day=2026-11-10", "timeZone=UTC", "day=&timeZone=UTC",
		"day=2026-02-30&timeZone=UTC", "day=1999-12-31&timeZone=UTC",
		"day=2026-11-10&timeZone=Local", "day=2026-11-10&timeZone=bad-zone",
		"day=2026-11-10&timeZone=UTC&timeZone=Asia%2FShanghai",
		"day=2026-11-10&day=2026-11-11&timeZone=UTC",
		"day=2026-11-10&timeZone=UTC&generatedAt=bad",
		"day=2026-11-10&timeZone=UTC&generatedAt=",
		"day=2026-11-10&timeZone=UTC&generatedAt=2500-01-01T00%3A00%3A00Z",
		"generatedAt=2026-11-10T00%3A00%3A00Z", "unknown=true",
		"day=2026-11-10&timeZone=UTC&unknown=true", "day=%FF&timeZone=UTC",
		"day=2026-11-10;timeZone=UTC",
	} {
		t.Run(query, func(t *testing.T) {
			if w := call(router, "GET", "/v1/snapshot?"+query, "", nil); w.Code != 400 {
				t.Fatalf("invalid/ambiguous lookup returned %d: %s", w.Code, w.Body.String())
			}
		})
	}
	// An offset is converted to the same instant before exact revision lookup.
	q := "day=2026-11-10&timeZone=Asia%2FShanghai&generatedAt=2026-11-10T08%3A00%3A00%2B08%3A00"
	lookup, e := parseSnapshotLookup(q)
	want := time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)
	if e != nil || lookup.generatedAt == nil || !lookup.generatedAt.Equal(want) {
		t.Fatal("offset timestamp not normalized", e)
	}
}

type unavailableSnapshots struct{ fake }

func (*unavailableSnapshots) Put(context.Context, snapshot.Snapshot) (time.Time, error) {
	return time.Time{}, errors.New("private storage error")
}
func (*unavailableSnapshots) Snapshot(context.Context, string, string, *time.Time) (store.Record, error) {
	return store.Record{}, errors.New("private storage error")
}

func TestBackfillStorageFailureHasNoSuccessReceipt(t *testing.T) {
	router := New(config.Default(), &unavailableSnapshots{})
	w := call(router, "PUT", "/v1/snapshot", "", testutil.Raw(time.Now().Add(-time.Minute)))
	if w.Code != 503 {
		t.Fatal("failed storage acknowledged", w.Code)
	}
	var body map[string]any
	if e := json.Unmarshal(w.Body.Bytes(), &body); e != nil || body["receivedAt"] != nil || body["detail"] == "private storage error" {
		t.Fatal("failed storage returned receipt or private error", e)
	}
	if w = call(router, "GET", readbackURL("2026-11-10", "UTC", nil), "", nil); w.Code != 503 {
		t.Fatal("storage failure mistaken for missing revision", w.Code)
	}
}
