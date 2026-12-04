// Package store keeps probe results in SQLite: the latest state of every
// channel, model and kind, every run, and every request a run sent.
package store

import (
	"context"
	"crypto/cipher"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/channel-probe/channel-probe/internal/probe"

	_ "modernc.org/sqlite"
)

// ErrNotFound says the store holds no row for the request.
var ErrNotFound = errors.New("not found")

// State is the latest result of one probe kind for one channel and model.
type State struct {
	ChannelID string `json:"-"`
	Model     string `json:"-"`
	Kind      string `json:"-"`
	// Family is the Claude model the channel sends upstream, without date or
	// provider prefix, so channels that name the same model differently
	// compare with each other.
	Family string `json:"-"`
	Status string `json:"status"`
	Reason string `json:"reason"`
	Detail string `json:"detail"`
	probe.Metrics
	// BaselineInputTokens is the input token count of the fixed authenticity
	// prompt at the first passing run; a later, larger count means the
	// upstream started to add content to the request.
	BaselineInputTokens int    `json:"-"`
	ConsecutiveFailures int    `json:"consecutive_failures"`
	LastRunAt           int64  `json:"last_run_at"`
	LastPassAt          int64  `json:"last_pass_at"`
	LastAlertAt         int64  `json:"-"`
	LastRunID           string `json:"last_run_id"`
}

// Run is one probe run. Checks and Requests are filled by GetRun only.
type Run struct {
	RunID         string `json:"run_id"`
	RunAt         int64  `json:"run_at"`
	ChannelID     string `json:"channel_id"`
	ChannelName   string `json:"channel_name"`
	Model         string `json:"model"`
	UpstreamModel string `json:"upstream_model"`
	Kind          string `json:"kind"`
	Status        string `json:"status"`
	Reason        string `json:"reason"`
	Detail        string `json:"detail"`
	// Origin is the origin of the run, see probe.Trace.Origin; it is empty
	// when no request was answered.
	Origin string `json:"origin"`
	probe.Metrics
	Checks   []probe.Check   `json:"checks,omitempty"`
	Requests []probe.Request `json:"requests,omitempty"`
}

// RunCount is how many runs of one channel, model, kind and status a time
// window holds.
type RunCount struct {
	ChannelID string
	Model     string
	Kind      string
	Status    string
	Runs      int
}

// OriginCount is how many runs of one channel and model an origin answered
// since a time, and when it answered last.
type OriginCount struct {
	ChannelID string
	Model     string
	Origin    string
	Runs      int
	LastRunAt int64
}

// StreamSample is the timing of one passing stream run.
type StreamSample struct {
	ChannelID    string
	Model        string
	FirstTextMs  int64
	TotalMs      int64
	OutputTokens int
}

// RunFilter narrows ListRuns; an empty field does not filter.
type RunFilter struct {
	ChannelID string
	Model     string
	Kind      string
	Status    string
	Limit     int
}

// Store is the SQLite database of the probe service.
type Store struct {
	db *sql.DB
	// aead encrypts the key and headers of a stored channel.
	aead cipher.AEAD
}

const schema = `
CREATE TABLE IF NOT EXISTS probe_states (
	channel_id TEXT NOT NULL,
	model TEXT NOT NULL,
	kind TEXT NOT NULL,
	family TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT '',
	reason TEXT NOT NULL DEFAULT '',
	detail TEXT NOT NULL DEFAULT '',
	first_token_ms INTEGER NOT NULL DEFAULT 0,
	first_text_ms INTEGER NOT NULL DEFAULT 0,
	total_ms INTEGER NOT NULL DEFAULT 0,
	max_gap_ms INTEGER NOT NULL DEFAULT 0,
	input_tokens INTEGER NOT NULL DEFAULT 0,
	output_tokens INTEGER NOT NULL DEFAULT 0,
	cache_read_tokens INTEGER NOT NULL DEFAULT 0,
	cache_write_tokens INTEGER NOT NULL DEFAULT 0,
	baseline_input_tokens INTEGER NOT NULL DEFAULT 0,
	consecutive_failures INTEGER NOT NULL DEFAULT 0,
	last_run_at INTEGER NOT NULL DEFAULT 0,
	last_pass_at INTEGER NOT NULL DEFAULT 0,
	last_alert_at INTEGER NOT NULL DEFAULT 0,
	last_run_id TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (channel_id, model, kind)
);
CREATE TABLE IF NOT EXISTS probe_runs (
	run_id TEXT PRIMARY KEY,
	run_at INTEGER NOT NULL,
	channel_id TEXT NOT NULL,
	channel_name TEXT NOT NULL DEFAULT '',
	model TEXT NOT NULL,
	upstream_model TEXT NOT NULL DEFAULT '',
	kind TEXT NOT NULL,
	status TEXT NOT NULL,
	reason TEXT NOT NULL DEFAULT '',
	detail TEXT NOT NULL DEFAULT '',
	first_token_ms INTEGER NOT NULL DEFAULT 0,
	first_text_ms INTEGER NOT NULL DEFAULT 0,
	total_ms INTEGER NOT NULL DEFAULT 0,
	max_gap_ms INTEGER NOT NULL DEFAULT 0,
	input_tokens INTEGER NOT NULL DEFAULT 0,
	output_tokens INTEGER NOT NULL DEFAULT 0,
	cache_read_tokens INTEGER NOT NULL DEFAULT 0,
	cache_write_tokens INTEGER NOT NULL DEFAULT 0,
	checks TEXT NOT NULL DEFAULT '[]',
	origin TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_probe_runs_run_at ON probe_runs (run_at);
CREATE INDEX IF NOT EXISTS idx_probe_runs_pair ON probe_runs (channel_id, model);
CREATE TABLE IF NOT EXISTS probe_requests (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	run_id TEXT NOT NULL,
	run_at INTEGER NOT NULL,
	step INTEGER NOT NULL DEFAULT 0,
	request_id TEXT NOT NULL DEFAULT '',
	upstream_request_id TEXT NOT NULL DEFAULT '',
	status_code INTEGER NOT NULL DEFAULT 0,
	error_message TEXT NOT NULL DEFAULT '',
	first_token_ms INTEGER NOT NULL DEFAULT 0,
	first_text_ms INTEGER NOT NULL DEFAULT 0,
	total_ms INTEGER NOT NULL DEFAULT 0,
	max_gap_ms INTEGER NOT NULL DEFAULT 0,
	input_tokens INTEGER NOT NULL DEFAULT 0,
	output_tokens INTEGER NOT NULL DEFAULT 0,
	cache_read_tokens INTEGER NOT NULL DEFAULT 0,
	cache_write_tokens INTEGER NOT NULL DEFAULT 0,
	request_body TEXT NOT NULL DEFAULT '',
	response_body TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_probe_requests_run_id ON probe_requests (run_id);
CREATE INDEX IF NOT EXISTS idx_probe_requests_run_at ON probe_requests (run_at);
`

// Open opens the database at path, creating the file, its directory and the
// tables when they do not exist. secret is what the keys of stored channels
// are encrypted with; when it is empty a random key is kept in a file beside
// the database.
func Open(path string, secret string) (*Store, error) {
	if dir := filepath.Dir(path); dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
	}
	key, err := loadKey(path, secret)
	if err != nil {
		return nil, err
	}
	aead, err := newAEAD(key)
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)")
	if err != nil {
		return nil, err
	}
	// One connection keeps writers from colliding; the service is small.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema + channelSchema + settingsSchema + tokenSchema); err != nil {
		db.Close()
		return nil, err
	}
	// A database created before runs had an origin gets the column here.
	var hasOrigin int
	err = db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('probe_runs') WHERE name = 'origin'`).Scan(&hasOrigin)
	if err == nil && hasOrigin == 0 {
		_, err = db.Exec(`ALTER TABLE probe_runs ADD COLUMN origin TEXT NOT NULL DEFAULT ''`)
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db, aead: aead}, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

const metricColumns = "first_token_ms, first_text_ms, total_ms, max_gap_ms, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens"

func metricArgs(m probe.Metrics) []any {
	return []any{m.FirstTokenMs, m.FirstTextMs, m.TotalMs, m.MaxGapMs, m.InputTokens, m.OutputTokens, m.CacheReadTokens, m.CacheWriteTokens}
}

func metricDest(m *probe.Metrics) []any {
	return []any{&m.FirstTokenMs, &m.FirstTextMs, &m.TotalMs, &m.MaxGapMs, &m.InputTokens, &m.OutputTokens, &m.CacheReadTokens, &m.CacheWriteTokens}
}

// States returns the latest state of every channel, model and kind.
func (s *Store) States(ctx context.Context) ([]State, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT channel_id, model, kind, family, status, reason, detail, `+metricColumns+`,
		baseline_input_tokens, consecutive_failures, last_run_at, last_pass_at, last_alert_at, last_run_id FROM probe_states`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	states := make([]State, 0)
	for rows.Next() {
		var st State
		dest := append([]any{&st.ChannelID, &st.Model, &st.Kind, &st.Family, &st.Status, &st.Reason, &st.Detail}, metricDest(&st.Metrics)...)
		dest = append(dest, &st.BaselineInputTokens, &st.ConsecutiveFailures, &st.LastRunAt, &st.LastPassAt, &st.LastAlertAt, &st.LastRunID)
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		states = append(states, st)
	}
	return states, rows.Err()
}

// SaveResult stores the state a run leaves, the run and its requests together.
func (s *Store) SaveResult(ctx context.Context, state State, run Run) error {
	checks, err := json.Marshal(run.Checks)
	if err != nil {
		return err
	}
	if run.Checks == nil {
		checks = []byte("[]")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	args := append([]any{state.ChannelID, state.Model, state.Kind, state.Family, state.Status, state.Reason, state.Detail}, metricArgs(state.Metrics)...)
	args = append(args, state.BaselineInputTokens, state.ConsecutiveFailures, state.LastRunAt, state.LastPassAt, state.LastAlertAt, state.LastRunID)
	if _, err := tx.ExecContext(ctx, `INSERT INTO probe_states (channel_id, model, kind, family, status, reason, detail, `+metricColumns+`,
		baseline_input_tokens, consecutive_failures, last_run_at, last_pass_at, last_alert_at, last_run_id)
		VALUES (`+placeholders(len(args))+`)
		ON CONFLICT (channel_id, model, kind) DO UPDATE SET
			family = excluded.family, status = excluded.status, reason = excluded.reason, detail = excluded.detail,
			first_token_ms = excluded.first_token_ms, first_text_ms = excluded.first_text_ms, total_ms = excluded.total_ms,
			max_gap_ms = excluded.max_gap_ms, input_tokens = excluded.input_tokens, output_tokens = excluded.output_tokens,
			cache_read_tokens = excluded.cache_read_tokens, cache_write_tokens = excluded.cache_write_tokens,
			baseline_input_tokens = excluded.baseline_input_tokens, consecutive_failures = excluded.consecutive_failures,
			last_run_at = excluded.last_run_at, last_pass_at = excluded.last_pass_at, last_alert_at = excluded.last_alert_at,
			last_run_id = excluded.last_run_id`, args...); err != nil {
		return err
	}

	args = append([]any{run.RunID, run.RunAt, run.ChannelID, run.ChannelName, run.Model, run.UpstreamModel, run.Kind, run.Status, run.Reason, run.Detail}, metricArgs(run.Metrics)...)
	args = append(args, string(checks), run.Origin)
	if _, err := tx.ExecContext(ctx, `INSERT INTO probe_runs (run_id, run_at, channel_id, channel_name, model, upstream_model, kind, status, reason, detail, `+metricColumns+`, checks, origin)
		VALUES (`+placeholders(len(args))+`)`, args...); err != nil {
		return err
	}
	for _, request := range run.Requests {
		args = append([]any{run.RunID, run.RunAt, request.Step, request.RequestID, request.UpstreamRequestID, request.StatusCode, request.ErrorMessage}, metricArgs(request.Metrics)...)
		args = append(args, request.RequestBody, request.ResponseBody)
		if _, err := tx.ExecContext(ctx, `INSERT INTO probe_requests (run_id, run_at, step, request_id, upstream_request_id, status_code, error_message, `+metricColumns+`, request_body, response_body)
			VALUES (`+placeholders(len(args))+`)`, args...); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?, ", n), ", ")
}

const runColumns = "run_id, run_at, channel_id, channel_name, model, upstream_model, kind, status, reason, detail, origin, " + metricColumns

func runDest(run *Run) []any {
	return append([]any{&run.RunID, &run.RunAt, &run.ChannelID, &run.ChannelName, &run.Model, &run.UpstreamModel, &run.Kind, &run.Status, &run.Reason, &run.Detail, &run.Origin}, metricDest(&run.Metrics)...)
}

// GetRun returns one run with its checks and requests.
func (s *Store) GetRun(ctx context.Context, runID string) (Run, error) {
	var run Run
	var checks string
	err := s.db.QueryRowContext(ctx, `SELECT `+runColumns+`, checks FROM probe_runs WHERE run_id = ?`, runID).Scan(append(runDest(&run), &checks)...)
	if errors.Is(err, sql.ErrNoRows) {
		return run, ErrNotFound
	}
	if err != nil {
		return run, err
	}
	run.Checks = make([]probe.Check, 0)
	_ = json.Unmarshal([]byte(checks), &run.Checks)

	rows, err := s.db.QueryContext(ctx, `SELECT step, request_id, upstream_request_id, status_code, error_message, `+metricColumns+`, request_body, response_body
		FROM probe_requests WHERE run_id = ? ORDER BY step, id`, runID)
	if err != nil {
		return run, err
	}
	defer rows.Close()
	run.Requests = make([]probe.Request, 0)
	for rows.Next() {
		var request probe.Request
		dest := append([]any{&request.Step, &request.RequestID, &request.UpstreamRequestID, &request.StatusCode, &request.ErrorMessage}, metricDest(&request.Metrics)...)
		dest = append(dest, &request.RequestBody, &request.ResponseBody)
		if err := rows.Scan(dest...); err != nil {
			return run, err
		}
		run.Requests = append(run.Requests, request)
	}
	return run, rows.Err()
}

// ListRuns returns the latest runs matching filter, newest first, without
// their checks and requests.
func (s *Store) ListRuns(ctx context.Context, filter RunFilter) ([]Run, error) {
	where := make([]string, 0, 4)
	args := make([]any, 0, 5)
	for column, value := range map[string]string{"channel_id": filter.ChannelID, "model": filter.Model, "kind": filter.Kind, "status": filter.Status} {
		if value != "" {
			where = append(where, column+" = ?")
			args = append(args, value)
		}
	}
	query := `SELECT ` + runColumns + ` FROM probe_runs`
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY run_at DESC, run_id DESC LIMIT ?"
	args = append(args, min(max(filter.Limit, 1), 200))
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	runs := make([]Run, 0)
	for rows.Next() {
		var run Run
		if err := rows.Scan(runDest(&run)...); err != nil {
			return nil, err
		}
		runs = append(runs, run)
	}
	return runs, rows.Err()
}

// RunCounts counts the runs since a time, by channel, model, kind and status.
func (s *Store) RunCounts(ctx context.Context, since int64) ([]RunCount, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT channel_id, model, kind, status, COUNT(*) FROM probe_runs
		WHERE run_at >= ? GROUP BY channel_id, model, kind, status`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := make([]RunCount, 0)
	for rows.Next() {
		var count RunCount
		if err := rows.Scan(&count.ChannelID, &count.Model, &count.Kind, &count.Status, &count.Runs); err != nil {
			return nil, err
		}
		counts = append(counts, count)
	}
	return counts, rows.Err()
}

// Origins counts the runs since a time by channel, model and origin. A run
// whose requests were answered by different origins counts under
// probe.OriginMixed.
func (s *Store) Origins(ctx context.Context, since int64) ([]OriginCount, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT channel_id, model, origin, COUNT(*), MAX(run_at) FROM probe_runs
		WHERE run_at >= ? AND origin <> '' GROUP BY channel_id, model, origin`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := make([]OriginCount, 0)
	for rows.Next() {
		var count OriginCount
		if err := rows.Scan(&count.ChannelID, &count.Model, &count.Origin, &count.Runs, &count.LastRunAt); err != nil {
			return nil, err
		}
		counts = append(counts, count)
	}
	return counts, rows.Err()
}

// KnownOrigins lists the origins the stored runs of one channel and model
// show.
func (s *Store) KnownOrigins(ctx context.Context, channelID string, model string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT origin FROM probe_runs
		WHERE channel_id = ? AND model = ? AND origin <> '' ORDER BY origin`, channelID, model)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	origins := make([]string, 0)
	for rows.Next() {
		var origin string
		if err := rows.Scan(&origin); err != nil {
			return nil, err
		}
		origins = append(origins, origin)
	}
	return origins, rows.Err()
}

// StreamSamples returns the timing of every passing run of kind since a time.
func (s *Store) StreamSamples(ctx context.Context, kind string, since int64) ([]StreamSample, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT channel_id, model, first_text_ms, total_ms, output_tokens FROM probe_runs
		WHERE run_at >= ? AND kind = ? AND status = ? AND first_text_ms > 0`, since, kind, probe.StatusPass)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	samples := make([]StreamSample, 0)
	for rows.Next() {
		var sample StreamSample
		if err := rows.Scan(&sample.ChannelID, &sample.Model, &sample.FirstTextMs, &sample.TotalMs, &sample.OutputTokens); err != nil {
			return nil, err
		}
		samples = append(samples, sample)
	}
	return samples, rows.Err()
}

// MinPeerInputTokens is the smallest input token count another channel
// measured for the same model family in a passing run of kind since a time,
// or 0 when no other channel has one.
func (s *Store) MinPeerInputTokens(ctx context.Context, kind string, family string, exceptChannelID string, since int64) (int, error) {
	if family == "" {
		return 0, nil
	}
	var tokens sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT MIN(input_tokens) FROM probe_states
		WHERE kind = ? AND family = ? AND channel_id <> ? AND status = ? AND input_tokens > 0 AND last_pass_at >= ?`,
		kind, family, exceptChannelID, probe.StatusPass, since).Scan(&tokens)
	return int(tokens.Int64), err
}

// DeleteBefore removes the runs and requests older than a time.
func (s *Store) DeleteBefore(ctx context.Context, before int64) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM probe_requests WHERE run_at < ?`, before); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM probe_runs WHERE run_at < ?`, before)
	return err
}
