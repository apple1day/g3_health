# Snapshot API v1

The exact JSON field names and nesting are illustrated in `snapshot.example.json`.
Every top-level section is REQUIRED; numeric/date/detail fields may be JSON null.
Native encoders may omit optional null-valued detail keys; consumers must accept omission as null.
`schemaVersion` is 1. `dataMode` is `healthkit` or `demo`.
`generatedAt` is the time the iPhone queried and assembled the snapshot (ISO 8601 UTC), NOT the sensor time.
`day` is the iPhone local calendar day YYYY-MM-DD (2000..2200); `timeZone` is an explicit IANA zone or UTC, never the server's `Local` zone. Together they identify an independent daily bucket.
Historical days may precede the date of `generatedAt` in `timeZone`; future buckets are invalid. `generatedAt` retains the five-minute device-clock allowance. Re-reading a historical day uses the actual query/assembly time, not a fabricated end-of-day time. Legacy clients using that day's end time remain accepted, but changing their content at the same revision time is a conflict.
`sourcePolicy` is `healthKit`: activity uses HealthKit statistics/system activity summary, not raw-source addition.
Each section status is `ok`, `empty`, or `error`; do not interpret empty/null as zero or as a known permission denial.
All numeric values must be finite and nonnegative. heartRate.bpm must be positive when provided.
Sleep uses an overnight window ending at local noon (most recent noon boundary appropriate to the current morning), excludes inBed, selects one preferred source (Apple Watch if available), and unions overlapping sleep intervals. This day bucket can include naps; label it sleep summary rather than a single continuous night. Do not add awake to totalMinutes. `sourceName` describes the selected sleep source.
Activity ring goal values are optional and read from HealthKit. `moveMode` is `energy`, `time`, or `unknown`; use moveMinutes/moveGoalMinutes for time mode.
heartRate.measuredAt is the sensor sample time; always render it alongside the latest bpm.
`heartRate.averageBpm`, `minimumBpm`, and `maximumBpm` are optional positive, finite daily aggregates. They do not require an instantaneous `bpm`/`measuredAt`; when present, minimum <= average <= maximum must hold for the available values. Missing aggregates remain missing, and must not be presented as instantaneous readings.
workout is the most recent completed workout within the last 30 days; fields may be absent for unknown distance/energy.
`warnings` contains user-facing, non-sensitive problem descriptions; never tokens or raw HTTP response bodies.

## Local single-user relay (app/server 0.3)

**No identity authentication. Trusted LAN only. Every client that can reach the server can read, upload and delete all history. Do not expose it publicly. HTTPS and CORS are not authentication.**

- `GET /healthz`: `{ "status": "ok", "apiVersion": 1, "snapshotProtocolVersion": 2 }`. The snapshot extension is additive; `apiVersion` and payload `schemaVersion` remain 1. A missing extension field means the legacy server contract.
- `PUT /v1/snapshot`: no token; full JSON snapshot, dataMode=healthkit only, limit 128 KiB.
- `GET /v1/snapshot`: no token; returns `{ "snapshot": <snapshot>, "receivedAt": <server timestamp> }`; 404 if none.
- `DELETE /v1/snapshot`: no token; deletes ALL MySQL snapshot history and latest pointer; idempotent 204.
- `/api/admin/*`: no token. `/api/admin/me` reports `authMode: none`, not an authenticated identity.
- Legacy Authorization headers are ignored. Old security YAML keys are accepted but not enforced; new configs generate no tokens.
- Browser origins are checked on requests; /v1 CORS allowlist remains configurable, admin is same-origin. Native clients without Origin are accepted. No cookies.
- Errors retain `{ "detail": "human-readable message" }` without echoed health content. Snapshot conflicts additionally identify `code: "snapshot_revision_conflict"` and `snapshotProtocolVersion: 2`.
- Snapshot freshness is checked within the same `(day, timeZone)` bucket, not against the global latest snapshot; see the revision rules below.
- Responses remain no-store; payload checks, null semantics and schema version are unchanged.

## Daily backfill extension, snapshotProtocolVersion 2

### Upload, revision identity and acknowledgement

Keep using `PUT /v1/snapshot` with a complete schema-v1 payload. The revision identity is `(day, timeZone, generatedAt)`; `generatedAt` is compared as an instant, so equivalent UTC offsets identify the same revision. A day is not limited to the last seven days: clients may resume older queued dates.

| Incoming request | Result |
| --- | --- |
| First snapshot for a day/zone, including dates older than the global latest | Store and return 200 |
| Same stored revision and same canonical content, even after newer revisions arrive | Return 200 with the original `receivedAt`; do not add another row |
| Same stored revision, different content | 409; no write and no successful receipt |
| New revision later than the bucket's latest revision | Store a new historical row and return 200 |
| Unrecorded revision older than the bucket's latest revision | 409; it cannot replace newer data |
| Invalid payload / storage failure | 422 / 503; no successful receipt |

Success is returned only after the transaction commits, or after an exact previously committed retry is found. Response:

```json
{
  "receivedAt": "2026-12-11T08:00:01Z",
  "snapshotProtocolVersion": 2,
  "day": "2026-12-08",
  "timeZone": "Asia/Shanghai",
  "generatedAt": "2026-12-11T08:00:00Z"
}
```

Old clients can continue decoding `receivedAt` alone. Clients that negotiated extension 2 must verify all identity fields and the extension version before acknowledging their queue item. An invalid or lost receipt must not be inferred to mean either success or failure.

### Exact readback after an uncertain upload

`GET /v1/snapshot?day=2026-12-08&timeZone=Asia%2FShanghai&generatedAt=2026-12-11T08%3A00%3A00Z` returns that exact revision and its original `receivedAt`, using the existing `{snapshot, receivedAt}` envelope. It returns 404 when that revision does not exist, even if a newer revision of that day exists. Compare the complete decoded snapshot against the attempted payload before marking it confirmed.

Omit only `generatedAt` to retrieve the latest revision for one day/zone. `day` and `timeZone` are both required whenever lookup parameters are supplied. Empty, repeated, unknown or malformed parameters return 400; there is no silent fallback to a different snapshot. URL-encode query values, including `+` in timestamp offsets or zone names.

`GET /v1/snapshot` without parameters retains the global latest envelope. The global latest is ordered by `day`, then `generatedAt`, then insertion ID. This makes an old day's newly generated correction independent of today's display. Equal generation times in separate buckets are allowed. The admin daily chart continues returning one latest revision per calendar day (across zones), selected by generation time and ID; it never sums uploads.

A legacy server may ignore lookup parameters and return its global latest. A client must therefore compare full content, including date, time zone and generation time; a successful HTTP status or a newer snapshot alone is not proof of a historical upload. On 409, retain the pending date unless the exact attempted content is confirmed. To correct the day, re-query its source data and use a new generation time after capability discovery.

### Migration and rollout

Stop the old Gin process before running the migration, then start the new process. Migration replaces the global `uq_generated` unique index with `uq_day_zone_generated (local_day, time_zone, generated_ns)`, preserves all rows/IDs/receipts, recomputes the latest pointer and marks snapshot schema 2. It is repeatable. No health records or saved configuration are cleared. Starting the new binary against an unmigrated database fails with an instruction to migrate, rather than advertising a capability it cannot provide.

Do not run the old and new binaries concurrently against the upgraded schema: the old binary still applies global freshness and assumes globally unique generation times. The historical Python implementation retains its separate old contract. See [deployment and validation steps](../docs/SNAPSHOT_BACKFILL.md).

## UX

Native App reads locally without relay configuration. Upload remains opt-in and demo never uploads.
Phone and plugin require only the service base URL. URLs may not contain credentials or query strings.
Vue opens the dashboard directly and reloads without login. Local-use warnings are visible.
Old phone keychain relay credentials are removed within the app's own service/account scope; saved URL/cache are retained.
The plugin migrates old saved config to `{origin}` only and discards the old secret.
On failure keep prior data visibly marked cached with timestamps; never replace errors with demo data.
Deleting remote history requires confirmation in iPhone UI; the API itself is deliberately unauthenticated.

The historical Python implementation under server/ retains its old scoped-token contract; it is not the current default and cannot be used with 0.3 clients without authentication changes.
