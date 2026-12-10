package bridge

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	usageTimezone      = "Asia/Shanghai"
	usageVersion       = 1
	usageFactRetention = 35 * 24 * time.Hour
	usageReportWeeks   = 26
	usageGroup         = "group"
	usagePrivate       = "private"
	usageAll           = "all"
)

// The reporting period is entirely after China's last DST transition.
var usageLocation = time.FixedZone(usageTimezone, 8*60*60)

type isolatedUsage struct {
	db       *sql.DB
	bridgeID string
	key      []byte
	gap      atomic.Int64
}

const usageSchema = `
	CREATE TABLE IF NOT EXISTS feishu_usage_key (
		id INTEGER PRIMARY KEY CHECK (id=1), secret BLOB NOT NULL
	);
	INSERT OR IGNORE INTO feishu_usage_key VALUES (1, randomblob(32));
	CREATE TABLE IF NOT EXISTS feishu_usage_events (
		event_key TEXT PRIMARY KEY, bridge_id TEXT NOT NULL, scope TEXT NOT NULL,
		kind TEXT NOT NULL, started_at INTEGER NOT NULL, occurred_at INTEGER NOT NULL DEFAULT 0,
		session_key TEXT NOT NULL, user_key TEXT NOT NULL
	);
	CREATE INDEX IF NOT EXISTS feishu_usage_by_date
		ON feishu_usage_events(bridge_id, occurred_at, started_at);
	CREATE UNIQUE INDEX IF NOT EXISTS feishu_usage_created_once
		ON feishu_usage_events(session_key) WHERE kind='creation' AND occurred_at>0;
	CREATE INDEX IF NOT EXISTS feishu_turn_links_usage_expiry
		ON feishu_turn_links(bridge_id, usage_accepted_at) WHERE usage_accepted_at>0;
	CREATE TABLE IF NOT EXISTS feishu_usage_coverage (
		bridge_id TEXT NOT NULL, started_at INTEGER NOT NULL, checked_at INTEGER NOT NULL,
		PRIMARY KEY(bridge_id, started_at)
	);
	CREATE TABLE IF NOT EXISTS feishu_usage_reports (
		bridge_id TEXT NOT NULL, scope TEXT NOT NULL, week TEXT NOT NULL, version INTEGER NOT NULL,
		report TEXT NOT NULL, PRIMARY KEY(bridge_id, scope, week, version)
	);
`

func openIsolatedUsage(db *sql.DB, bridgeID string) (*isolatedUsage, error) {
	if _, err := db.Exec(usageSchema); err != nil {
		return nil, err
	}
	u := &isolatedUsage{db: db, bridgeID: bridgeID}
	if err := db.QueryRow(`SELECT secret FROM feishu_usage_key WHERE id=1`).Scan(&u.key); err != nil {
		return nil, err
	}
	return u, nil
}

func (u *isolatedUsage) digest(kind string, fields ...string) string {
	hash := hmac.New(sha256.New, u.key)
	// Length prefixes preserve field boundaries even for arbitrary IDs.
	for _, value := range append([]string{kind}, fields...) {
		io.WriteString(hash, strconv.Itoa(len(value)))
		io.WriteString(hash, ":")
		io.WriteString(hash, value)
	}
	return hex.EncodeToString(hash.Sum(nil))
}

type usageEvent struct {
	key, kind, scope, user string
	new                    bool
}

func (u *isolatedUsage) stage(ctx context.Context, events []usageEvent, at time.Time) error {
	tx, err := u.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for i, event := range events {
		result, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO feishu_usage_events
			(event_key, bridge_id, scope, kind, started_at, session_key, user_key)
			VALUES (?, ?, ?, ?, ?, '', ?)`, event.key, u.bridgeID, event.scope, event.kind, at.Unix(), event.user)
		if err != nil {
			return err
		}
		inserted, err := result.RowsAffected()
		if err != nil {
			return err
		}
		events[i].new = inserted == 1
	}
	return tx.Commit()
}

func (u *isolatedUsage) discard(ctx context.Context, events []usageEvent) error {
	tx, err := u.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, event := range events {
		if !event.new {
			continue
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM feishu_usage_events WHERE event_key=? AND occurred_at=0`, event.key); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (u *isolatedUsage) noteError(at time.Time, err error) {
	if err != nil {
		u.gap.CompareAndSwap(0, at.Unix())
		log.Warn().Err(err).Msg("bridge: isolated usage collection")
	}
}

type usageWeek struct {
	Start          string  `json:"start"`
	End            string  `json:"end"`
	State          string  `json:"state"`
	CoveredFrom    int64   `json:"covered_from,omitempty"`
	CoveredTo      int64   `json:"covered_to,omitempty"`
	UpdatedAt      int64   `json:"updated_at,omitempty"`
	NewSessions    int     `json:"new_sessions"`
	ActiveUsers    int     `json:"active_users"`
	ActiveSessions int     `json:"active_sessions"`
	Inputs         int     `json:"inputs"`
	DailyActive    [7]*int `json:"daily_active"`
	Participants   [3]int  `json:"participants"`
}

type consoleUsage struct {
	Timezone string      `json:"timezone"`
	Version  int         `json:"version"`
	Weeks    []usageWeek `json:"weeks"`
}

func (b *Bridge) consoleIsolatedUsage(ctx context.Context, scope string, now time.Time) (*consoleUsage, error) {
	switch scope {
	case "":
		scope = usageAll
	case usageAll, usageGroup, usagePrivate:
	default:
		return nil, status.Error(codes.InvalidArgument, "console_invalid_payload")
	}
	if b.usage == nil {
		return nil, status.Error(codes.Unavailable, "console_usage_unavailable")
	}
	weeks, err := b.usage.reports(ctx, scope, usageWeekStart(now))
	if err != nil {
		return nil, consoleDBError(ctx, err)
	}
	return &consoleUsage{Timezone: usageTimezone, Version: usageVersion, Weeks: weeks}, nil
}

func usageWeekStart(t time.Time) time.Time {
	t = t.In(usageLocation)
	midnight := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, usageLocation)
	return midnight.AddDate(0, 0, -((int(t.Weekday()) + 6) % 7))
}

func newUsageWeek(start time.Time) usageWeek {
	return usageWeek{Start: start.Format(time.DateOnly), End: start.AddDate(0, 0, 7).Format(time.DateOnly), State: "no_data"}
}

// Coverage intervals allow a missed collection period to remain visible after
// pending facts and their identifier keys have expired.
func (u *isolatedUsage) checkpoint(ctx context.Context, now time.Time) error {
	tx, err := u.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	at := now.Unix()
	var start, end int64
	err = tx.QueryRowContext(ctx, `SELECT started_at,checked_at FROM feishu_usage_coverage
		WHERE bridge_id=? ORDER BY started_at DESC LIMIT 1`, u.bridgeID).Scan(&start, &end)
	switch {
	case err == nil && at <= end:
	case err == nil && at-end <= int64(2*time.Minute/time.Second):
		_, err = tx.ExecContext(ctx, `UPDATE feishu_usage_coverage SET checked_at=? WHERE bridge_id=? AND started_at=?`, at, u.bridgeID, start)
	case err == nil || errors.Is(err, sql.ErrNoRows):
		_, err = tx.ExecContext(ctx, `INSERT INTO feishu_usage_coverage VALUES (?,?,?)`, u.bridgeID, at, at)
	}
	if err != nil {
		return err
	}
	gap := u.gap.Load()
	if gap > 0 {
		_, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO feishu_usage_events
			(event_key,bridge_id,scope,kind,started_at,session_key,user_key)
			VALUES (?,?,'','gap',?,'','')`, u.digest("gap", u.bridgeID, time.Unix(gap, 0).Format(time.RFC3339)), u.bridgeID, gap)
		if err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	u.gap.CompareAndSwap(gap, 0)
	return nil
}

func (u *isolatedUsage) aggregate(ctx context.Context, tx *sql.Tx, start, now time.Time, scope string) (usageWeek, error) {
	report := newUsageWeek(start)
	end := start.AddDate(0, 0, 7)
	from, to := start.Unix(), end.Unix()
	var runCount, pending int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(MIN(started_at),0), COALESCE(MAX(checked_at),0)
		FROM feishu_usage_coverage WHERE bridge_id=? AND started_at<? AND checked_at>=?`,
		u.bridgeID, to, from).Scan(&runCount, &report.CoveredFrom, &report.CoveredTo); err != nil {
		return report, err
	}
	if runCount == 0 {
		return report, nil
	}
	report.CoveredFrom = max(report.CoveredFrom, from)
	report.CoveredTo = min(report.CoveredTo, to)
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM feishu_usage_events
		WHERE bridge_id=? AND occurred_at=0 AND started_at>=? AND started_at<? AND started_at<=?
		AND (?='all' OR scope=? OR scope='')`, u.bridgeID, from, to, now.Add(-time.Minute).Unix(), scope, scope).Scan(&pending); err != nil {
		return report, err
	}
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FILTER(WHERE kind='creation'),
		COUNT(DISTINCT user_key) FILTER(WHERE kind='input'), COUNT(DISTINCT session_key) FILTER(WHERE kind='input'),
		COUNT(*) FILTER(WHERE kind='input')
		FROM feishu_usage_events WHERE bridge_id=? AND occurred_at>=? AND occurred_at<? AND (?='all' OR scope=?)`,
		u.bridgeID, from, to, scope, scope).Scan(&report.NewSessions, &report.ActiveUsers, &report.ActiveSessions, &report.Inputs); err != nil {
		return report, err
	}
	if scope != usagePrivate {
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FILTER(WHERE users=1), COUNT(*) FILTER(WHERE users=2), COUNT(*) FILTER(WHERE users>=3)
			FROM (SELECT COUNT(DISTINCT user_key) AS users FROM feishu_usage_events
			WHERE bridge_id=? AND scope='group' AND kind='input' AND occurred_at>=? AND occurred_at<? GROUP BY session_key)`,
			u.bridgeID, from, to).Scan(&report.Participants[0], &report.Participants[1], &report.Participants[2]); err != nil {
			return report, err
		}
	}
	for day := range report.DailyActive {
		a, b := start.AddDate(0, 0, day).Unix(), start.AddDate(0, 0, day+1).Unix()
		coveredTo := min(b, now.Unix())
		if coveredTo < a || b <= report.CoveredFrom || a > report.CoveredTo {
			continue
		}
		var count int
		var fullyCovered bool
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(DISTINCT user_key),
			EXISTS(SELECT 1 FROM feishu_usage_coverage WHERE bridge_id=? AND started_at<=? AND checked_at>=?)
			AND NOT EXISTS(SELECT 1 FROM feishu_usage_events WHERE bridge_id=? AND started_at>=? AND started_at<?
				AND occurred_at=0 AND started_at<=? AND (?='all' OR scope=? OR scope=''))
			FROM feishu_usage_events
			WHERE bridge_id=? AND kind='input' AND occurred_at>=? AND occurred_at<? AND (?='all' OR scope=?)`,
			u.bridgeID, a, coveredTo, u.bridgeID, a, b, now.Add(-time.Minute).Unix(), scope, scope,
			u.bridgeID, a, b, scope, scope).Scan(&count, &fullyCovered); err != nil {
			return report, err
		}
		if count > 0 || fullyCovered {
			report.DailyActive[day] = &count
		}
	}
	switch {
	case pending > 0 || runCount > 1 || report.CoveredFrom > from || (!now.Before(end) && report.CoveredTo < to):
		report.State = "partial"
	case now.Before(end):
		report.State = "in_progress"
	case now.Before(end.Add(48 * time.Hour)):
		report.State = "settling"
	default:
		report.State = "settled"
	}
	report.UpdatedAt = now.Unix()
	return report, nil
}

func (u *isolatedUsage) rebuild(ctx context.Context, reader *sql.DB, now time.Time) error {
	// Recover accepted inputs from the original Bridge receipts before reading
	// aggregates. Later delivery/replay upserts do not change first acceptance.
	if _, err := u.db.ExecContext(ctx, `UPDATE feishu_usage_events AS e
		SET (occurred_at, session_key)=(SELECT t.usage_accepted_at, t.usage_session_key
			FROM feishu_turn_links AS t WHERE t.usage_event_key=e.event_key)
		WHERE e.bridge_id=? AND e.kind='input' AND e.occurred_at=0 AND EXISTS
		(SELECT 1 FROM feishu_turn_links AS t WHERE t.usage_event_key=e.event_key AND t.usage_accepted_at>0 AND t.usage_session_key<>'')`, u.bridgeID); err != nil {
		return err
	}
	current := usageWeekStart(now)
	cutoff := usageWeekStart(now.Add(-usageFactRetention))
	read, err := reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer read.Rollback()
	type snapshot struct {
		scope string
		week  usageWeek
	}
	var snapshots []snapshot
	for start := current; !start.Before(cutoff); start = start.AddDate(0, 0, -7) {
		for _, scope := range []string{usageAll, usageGroup, usagePrivate} {
			week, err := u.aggregate(ctx, read, start, now, scope)
			if err != nil {
				return err
			}
			if week.State != "no_data" {
				snapshots = append(snapshots, snapshot{scope, week})
			}
		}
	}
	if err := read.Commit(); err != nil {
		return err
	}
	write, err := u.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer write.Rollback()
	for _, item := range snapshots {
		data, err := json.Marshal(item.week)
		if err != nil {
			return err
		}
		if _, err := write.ExecContext(ctx, `INSERT INTO feishu_usage_reports VALUES (?,?,?,?,?)
			ON CONFLICT(bridge_id,scope,week,version) DO UPDATE SET report=excluded.report`,
			u.bridgeID, item.scope, item.week.Start, usageVersion, data); err != nil {
			return err
		}
	}
	// Keep a whole week's facts until it leaves the 35-day recomputation
	// window, so a restart never recomputes from a truncated week.
	if _, err := write.ExecContext(ctx, `DELETE FROM feishu_usage_events WHERE bridge_id=?
		AND started_at<? AND occurred_at<?`, u.bridgeID, cutoff.Unix(), cutoff.Unix()); err != nil {
		return err
	}
	if _, err := write.ExecContext(ctx, `UPDATE feishu_turn_links
		SET usage_event_key='', usage_session_key='', usage_accepted_at=0
		WHERE bridge_id=? AND usage_accepted_at>0 AND usage_accepted_at<?`, u.bridgeID, cutoff.Unix()); err != nil {
		return err
	}
	if _, err := write.ExecContext(ctx, `DELETE FROM feishu_usage_coverage WHERE bridge_id=? AND checked_at<?`,
		u.bridgeID, cutoff.Unix()); err != nil {
		return err
	}
	if _, err := write.ExecContext(ctx, `DELETE FROM feishu_usage_reports WHERE bridge_id=? AND week<?`,
		u.bridgeID, current.AddDate(0, 0, -7*(usageReportWeeks-1)).Format(time.DateOnly)); err != nil {
		return err
	}
	return write.Commit()
}

func (u *isolatedUsage) run(ctx context.Context, path string) {
	reader, err := sql.Open("sqlite", bridgeReadOnlyDSN(path))
	if err != nil {
		u.noteError(time.Now(), err)
		return
	}
	defer reader.Close()
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	var lastReport time.Time
	for {
		now := time.Now()
		err = u.checkpoint(ctx, now)
		if err == nil && now.Truncate(time.Hour).After(lastReport) {
			err = u.rebuild(ctx, reader, now)
			if err == nil {
				lastReport = now.Truncate(time.Hour)
			}
		}
		if err != nil && ctx.Err() == nil {
			log.Warn().Err(err).Msg("bridge: update isolated usage reports")
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (u *isolatedUsage) reports(ctx context.Context, scope string, current time.Time) ([]usageWeek, error) {
	rows, err := u.db.QueryContext(ctx, `SELECT report FROM feishu_usage_reports
		WHERE bridge_id=? AND scope=? AND version=? AND week>=? AND week<=? ORDER BY week`,
		u.bridgeID, scope, usageVersion, current.AddDate(0, 0, -7*(usageReportWeeks-1)).Format(time.DateOnly), current.Format(time.DateOnly))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	reports := make(map[string]usageWeek, usageReportWeeks)
	for rows.Next() {
		var data []byte
		var week usageWeek
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(data, &week); err != nil {
			return nil, err
		}
		reports[week.Start] = week
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	result := make([]usageWeek, usageReportWeeks)
	for i := range result {
		week := newUsageWeek(current.AddDate(0, 0, -7*i))
		if stored, found := reports[week.Start]; found {
			week = stored
		}
		result[i] = week
	}
	return result, nil
}
