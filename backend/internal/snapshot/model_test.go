package snapshot

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"
)

const fixture = `{"schemaVersion":1,"dataMode":"healthkit","generatedAt":"2026-11-10T02:00:00Z","timeZone":"Asia/Shanghai","day":"2026-11-10","sourcePolicy":"healthKit","sleep":{"status":"empty"},"activity":{"status":"ok","steps":0,"moveMode":"energy"},"heartRate":{"status":"empty"},"workout":{"status":"empty"},"warnings":[]}`

func TestValidOptionalNulls(t *testing.T) {
	s, e := Parse([]byte(fixture), time.Date(2026, 11, 10, 2, 1, 0, 0, time.UTC))
	if e != nil {
		t.Fatal(e)
	}
	if s.Sleep.TotalMinutes != nil || s.Activity.Steps == nil || *s.Activity.Steps != 0 {
		t.Fatal("null / zero distinction lost")
	}
}
func TestValidation(t *testing.T) {
	cases := map[string]string{
		"demo":             strings.Replace(fixture, `"healthkit"`, `"demo"`, 1),
		"duplicate":        strings.Replace(fixture, `"steps":0`, `"steps":0,"steps":1`, 1),
		"escapedDuplicate": strings.Replace(fixture, `"steps":0`, `"steps":0,"st\u0065ps":1`, 1),
		"unknown":          strings.Replace(fixture, `"steps":0`, `"steps":0,"token":"secret"`, 1),
		"negative":         strings.Replace(fixture, `"steps":0`, `"steps":-1`, 1),
		"nan":              strings.Replace(fixture, `"steps":0`, `"steps":NaN`, 1),
		"stringNumber":     strings.Replace(fixture, `"steps":0`, `"steps":"10"`, 1),
		"nullSection":      strings.Replace(fixture, `"sleep":{"status":"empty"}`, `"sleep":null`, 1),
		"badZone":          strings.Replace(fixture, `Asia/Shanghai`, `Invalid/Zone`, 1),
		"futureDay":        strings.Replace(fixture, `"day":"2026-11-10"`, `"day":"2026-11-11"`, 1),
		"booleanVersion":   strings.Replace(fixture, `"schemaVersion":1`, `"schemaVersion":true`, 1),
		"floatVersion":     strings.Replace(fixture, `"schemaVersion":1`, `"schemaVersion":1.0`, 1),
		"heartNoTime":      strings.Replace(fixture, `"heartRate":{"status":"empty"}`, `"heartRate":{"status":"ok","bpm":70}`, 1),
		"naiveTime":        strings.Replace(fixture, `02:00:00Z`, `02:00:00`, 1),
		"nullWarnings":     strings.Replace(fixture, `"warnings":[]`, `"warnings":null`, 1),
		"trailing":         fixture + `{}`,
		"badInterval":      strings.Replace(fixture, `"sleep":{"status":"empty"}`, `"sleep":{"status":"ok","startedAt":"2026-11-10T02:00:00Z","endedAt":"2026-11-09T02:00:00Z"}`, 1),
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			if _, e := Parse([]byte(raw), time.Date(2026, 11, 10, 2, 1, 0, 0, time.UTC)); e == nil {
				t.Fatal("accepted invalid data")
			}
		})
	}
}
func TestFutureRejected(t *testing.T) {
	if _, e := Parse([]byte(fixture), time.Date(2026, 11, 9, 2, 1, 0, 0, time.UTC)); e == nil {
		t.Fatal("future accepted")
	}
}
func TestCredentialRejected(t *testing.T) {
	raw := strings.Replace(fixture, `"warnings":[]`, `"warnings":["test-upload-credential-00000000000000000"]`, 1)
	if _, e := Parse([]byte(raw), time.Date(2026, 11, 10, 2, 1, 0, 0, time.UTC), "test-upload-credential-00000000000000000"); e == nil {
		t.Fatal("credential accepted")
	}
}
func TestCanonicalTimeOffsets(t *testing.T) {
	now := time.Date(2026, 11, 10, 2, 1, 0, 0, time.UTC)
	a, _ := Parse([]byte(fixture), now)
	b, e := Parse([]byte(strings.Replace(fixture, "02:00:00Z", "10:00:00+08:00", 1)), now)
	if e != nil {
		t.Fatal(e)
	}
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	if string(x) != string(y) {
		t.Fatal("canonical representations differ")
	}
}

func fixtureSnapshot(t *testing.T) Snapshot {
	t.Helper()
	var s Snapshot
	if err := json.Unmarshal([]byte(fixture), &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestBackfillDayAndTimeZoneValidation(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name, generated, zone, day string
		valid                      bool
	}{
		{"current day", "2026-12-11T09:00:00Z", "Asia/Shanghai", "2026-12-11", true},
		{"rebuild historical day now", "2026-12-11T09:00:00Z", "Asia/Shanghai", "2026-12-01", true},
		{"legacy historical day end", "2026-12-08T15:59:59.999Z", "Asia/Shanghai", "2026-12-08", true},
		{"positive offset next UTC day", "2026-12-10T16:05:00Z", "Asia/Shanghai", "2026-12-11", true},
		{"negative offset previous UTC day", "2026-12-11T03:00:00Z", "America/Los_Angeles", "2026-12-10", true},
		{"future day positive offset", "2026-12-10T15:59:59Z", "Asia/Shanghai", "2026-12-11", false},
		{"future day negative offset", "2026-12-11T03:00:00Z", "America/Los_Angeles", "2026-12-11", false},
		{"DST spring legacy day end", "2026-03-09T03:59:59.999Z", "America/New_York", "2026-03-08", true},
		{"DST spring future bucket", "2026-03-09T03:59:59Z", "America/New_York", "2026-03-09", false},
		{"DST spring rebuild", "2026-03-09T04:00:00Z", "America/New_York", "2026-03-08", true},
		{"DST fall legacy day end", "2026-11-02T04:59:59.999Z", "America/New_York", "2026-11-01", true},
		{"DST fall future bucket", "2026-11-02T04:59:59Z", "America/New_York", "2026-11-02", false},
		{"first supported day", "2026-12-11T09:00:00Z", "UTC", "2000-01-01", true},
		{"before supported day", "2026-12-11T09:00:00Z", "UTC", "1999-12-31", false},
		{"invalid leap day", "2026-12-11T09:00:00Z", "UTC", "2026-02-29", false},
		{"noncanonical date", "2026-12-11T09:00:00Z", "UTC", "2026-2-03", false},
		{"implicit server zone", "2026-12-11T09:00:00Z", "Local", "2026-12-01", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := fixtureSnapshot(t)
			var err error
			s.GeneratedAt, err = time.Parse(time.RFC3339Nano, tc.generated)
			if err != nil {
				t.Fatal(err)
			}
			s.Day, s.TimeZone = tc.day, tc.zone
			raw, err := json.Marshal(s)
			if err != nil {
				t.Fatal(err)
			}
			got, err := Parse(raw, now)
			if (err == nil) != tc.valid {
				t.Fatalf("valid = %v, want %v: %v", err == nil, tc.valid, err)
			}
			if tc.valid && (got.Day != tc.day || got.TimeZone != tc.zone || !got.GeneratedAt.Equal(s.GeneratedAt)) {
				t.Fatal("backfill changed the bucket or query time")
			}
		})
	}
}

func TestBucketValidationHelpers(t *testing.T) {
	for day, valid := range map[string]bool{
		"2000-02-29": true, "2200-12-31": true,
		"1999-12-31": false, "2201-01-01": false, "2100-02-29": false,
		"2026-02-30": false, "2026-13-01": false, "2026-12-00": false,
		"": false, "2026-2-01": false, "2026-12-01 ": false,
	} {
		if ValidDay(day) != valid {
			t.Errorf("ValidDay(%q) != %v", day, valid)
		}
	}
	for zone, valid := range map[string]bool{
		"UTC": true, "Asia/Shanghai": true, "America/New_York": true, "Etc/GMT+12": true,
		"": false, "Local": false, "Invalid/Zone": false, "../UTC": false,
		"/UTC": false, "UTC\\": false, "UTC ": false,
	} {
		if ValidTimeZone(zone) != valid {
			t.Errorf("ValidTimeZone(%q) != %v", zone, valid)
		}
	}
}

func TestGeneratedAtClockTolerance(t *testing.T) {
	// Preserve the five-minute clock allowance even when it crosses midnight.
	now := time.Date(2026, 12, 11, 23, 58, 0, 0, time.UTC)
	for _, tc := range []struct {
		offset time.Duration
		valid  bool
	}{
		{-24 * time.Hour, true}, {0, true}, {5 * time.Minute, true},
		{5*time.Minute + time.Nanosecond, false},
	} {
		t.Run(tc.offset.String(), func(t *testing.T) {
			s := fixtureSnapshot(t)
			s.GeneratedAt = now.Add(tc.offset)
			s.Day, s.TimeZone = s.GeneratedAt.Format("2006-01-02"), "UTC"
			if err := s.Validate(now); (err == nil) != tc.valid {
				t.Fatalf("valid = %v, want %v: %v", err == nil, tc.valid, err)
			}
		})
	}
}

func TestHeartRateAggregates(t *testing.T) {
	now := time.Date(2026, 11, 10, 2, 1, 0, 0, time.UTC)
	cases := []struct {
		name, fields string
		valid        bool
	}{
		{"daily without instantaneous reading", `"averageBpm":72.5,"minimumBpm":55,"maximumBpm":120`, true},
		{"only average", `"averageBpm":72.5`, true},
		{"only minimum", `"minimumBpm":55`, true},
		{"only maximum", `"maximumBpm":120`, true},
		{"equal limits", `"averageBpm":70,"minimumBpm":70,"maximumBpm":70`, true},
		{"omitted aggregates", `"bpm":70,"measuredAt":"2026-11-10T02:00:00Z"`, true},
		{"null aggregates", `"averageBpm":null,"minimumBpm":null,"maximumBpm":null`, true},
		{"minimum above maximum", `"minimumBpm":90,"maximumBpm":80`, false},
		{"average below minimum", `"averageBpm":70,"minimumBpm":80`, false},
		{"average above maximum", `"averageBpm":90,"maximumBpm":80`, false},
		{"instantaneous reading still needs time", `"bpm":70,"averageBpm":70`, false},
		{"unknown extension", `"medianBpm":70`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := strings.Replace(fixture, `"heartRate":{"status":"empty"}`,
				`"heartRate":{"status":"ok",`+tc.fields+`}`, 1)
			s, err := Parse([]byte(raw), now)
			if (err == nil) != tc.valid {
				t.Fatalf("valid = %v, want %v: %v", err == nil, tc.valid, err)
			}
			if tc.name == "daily without instantaneous reading" {
				if s.HeartRate.AverageBPM == nil || *s.HeartRate.AverageBPM != 72.5 ||
					s.HeartRate.MinimumBPM == nil || *s.HeartRate.MinimumBPM != 55 ||
					s.HeartRate.MaximumBPM == nil || *s.HeartRate.MaximumBPM != 120 ||
					s.HeartRate.BPM != nil || s.HeartRate.MeasuredAt != nil {
					t.Fatal("daily aggregates were dropped or turned into an instantaneous reading")
				}
			}
		})
	}
}

func TestHeartRateAggregateInvalidValues(t *testing.T) {
	now := time.Date(2026, 11, 10, 2, 1, 0, 0, time.UTC)
	for _, field := range []string{"averageBpm", "minimumBpm", "maximumBpm"} {
		for _, value := range []string{"0", "-1", "1e309", `"72"`, "true"} {
			t.Run(field+"/"+value, func(t *testing.T) {
				raw := strings.Replace(fixture, `"heartRate":{"status":"empty"}`,
					fmt.Sprintf(`"heartRate":{"status":"ok",%q:%s}`, field, value), 1)
				if _, err := Parse([]byte(raw), now); err == nil {
					t.Fatal("invalid daily heart-rate value accepted")
				}
			})
		}
	}
	// Callers using Validate directly receive the same finite-value guarantee.
	for name, set := range map[string]func(*HeartRate, *float64){
		"average": func(h *HeartRate, v *float64) { h.AverageBPM = v },
		"minimum": func(h *HeartRate, v *float64) { h.MinimumBPM = v },
		"maximum": func(h *HeartRate, v *float64) { h.MaximumBPM = v },
	} {
		for _, value := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
			t.Run(fmt.Sprintf("%s/%v", name, value), func(t *testing.T) {
				s := fixtureSnapshot(t)
				set(s.HeartRate, &value)
				if err := s.Validate(now); err == nil {
					t.Fatal("non-finite daily heart-rate value accepted")
				}
			})
		}
	}
}

func TestLegacySnapshotDigestRemainsStable(t *testing.T) {
	// Frozen SHA-256 of fixture's canonical JSON using the pre-extension model.
	const legacyDigest = "616bd767b1673f37bdcef6b485bd6730a61ef2632160243ca5e96e05073b9994"
	now := time.Date(2026, 11, 10, 2, 1, 0, 0, time.UTC)
	withNulls := strings.Replace(fixture, `"heartRate":{"status":"empty"}`,
		`"heartRate":{"status":"empty","averageBpm":null,"minimumBpm":null,"maximumBpm":null}`, 1)
	for _, raw := range []string{fixture, withNulls} {
		s, err := Parse([]byte(raw), now)
		if err != nil {
			t.Fatal(err)
		}
		canonical, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		if got := fmt.Sprintf("%x", sha256.Sum256(canonical)); got != legacyDigest {
			t.Fatalf("old snapshot digest changed: got %s, want %s", got, legacyDigest)
		}
	}
}
