package store

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/channel-probe/channel-probe/internal/probe"
)

// A database written before runs had an origin keeps its runs and takes new
// ones with an origin.
func TestOpenAddsTheOriginColumnToAnOlderDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "probe.db")
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	// probe_runs as the first release created it.
	if _, err := old.Exec(`CREATE TABLE probe_runs (
		run_id TEXT PRIMARY KEY, run_at INTEGER NOT NULL, channel_id TEXT NOT NULL, channel_name TEXT NOT NULL DEFAULT '',
		model TEXT NOT NULL, upstream_model TEXT NOT NULL DEFAULT '', kind TEXT NOT NULL, status TEXT NOT NULL,
		reason TEXT NOT NULL DEFAULT '', detail TEXT NOT NULL DEFAULT '',
		first_token_ms INTEGER NOT NULL DEFAULT 0, first_text_ms INTEGER NOT NULL DEFAULT 0, total_ms INTEGER NOT NULL DEFAULT 0,
		max_gap_ms INTEGER NOT NULL DEFAULT 0, input_tokens INTEGER NOT NULL DEFAULT 0, output_tokens INTEGER NOT NULL DEFAULT 0,
		cache_read_tokens INTEGER NOT NULL DEFAULT 0, cache_write_tokens INTEGER NOT NULL DEFAULT 0, checks TEXT NOT NULL DEFAULT '[]');
		INSERT INTO probe_runs (run_id, run_at, channel_id, model, kind, status) VALUES ('r_old', 100, 'a', 'claude-sonnet-4-6', 'stream', 'pass')`); err != nil {
		t.Fatal(err)
	}
	old.Close()

	ctx := context.Background()
	// Opening twice shows the column is added once.
	for range 2 {
		st, err := Open(path, "")
		if err != nil {
			t.Fatal(err)
		}
		st.Close()
	}
	st, err := Open(path, "")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	kept, err := st.GetRun(ctx, "r_old")
	if err != nil || kept.Status != probe.StatusPass || kept.Origin != "" {
		t.Fatalf("the old run: %+v, %v", kept, err)
	}
	if known, err := st.KnownOrigins(ctx, "a", "claude-sonnet-4-6"); err != nil || len(known) != 0 {
		t.Fatalf("a run without an origin is not a known origin: %v, %v", known, err)
	}

	save := func(runID string, at int64, origin string) {
		t.Helper()
		state := State{ChannelID: "a", Model: "claude-sonnet-4-6", Kind: "stream", Status: probe.StatusPass, LastRunAt: at, LastRunID: runID}
		run := Run{RunID: runID, RunAt: at, ChannelID: "a", Model: "claude-sonnet-4-6", Kind: "stream", Status: probe.StatusPass, Origin: origin}
		if err := st.SaveResult(ctx, state, run); err != nil {
			t.Fatal(err)
		}
	}
	save("r_1", 200, probe.OriginBedrock)
	save("r_2", 300, probe.OriginBedrock)
	save("r_3", 400, probe.OriginAnthropic)
	save("r_4", 500, "")

	if got, err := st.GetRun(ctx, "r_3"); err != nil || got.Origin != probe.OriginAnthropic {
		t.Fatalf("a new run: %+v, %v", got, err)
	}
	if known, err := st.KnownOrigins(ctx, "a", "claude-sonnet-4-6"); err != nil || fmt.Sprint(known) != "[anthropic bedrock]" {
		t.Fatalf("known origins: %v, %v", known, err)
	}
	if known, _ := st.KnownOrigins(ctx, "a", "claude-opus-5"); len(known) != 0 {
		t.Fatalf("another model has its own origins: %v", known)
	}
	// Only the runs of the window count, and a run without an origin never.
	origins, err := st.Origins(ctx, 300)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(origins) != "[{a claude-sonnet-4-6 anthropic 1 400} {a claude-sonnet-4-6 bedrock 1 300}]" {
		t.Fatalf("origins since 300: %v", origins)
	}
}
