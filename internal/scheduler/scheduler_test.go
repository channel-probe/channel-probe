package scheduler

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/channel-probe/channel-probe/internal/config"
	"github.com/channel-probe/channel-probe/internal/probe"
	"github.com/channel-probe/channel-probe/internal/store"
)

func testConfig(t *testing.T, baseURL string, extra string) config.Config {
	t.Helper()
	yaml := fmt.Sprintf(`
server: {access_token: t}
database: {path: %q}
probe:
  authenticity_interval_seconds: 0
  recall_interval_seconds: 0
  cache_interval_seconds: 0
%s
channels:
  - id: a
    base_url: %s
    api_key: sk-key-0123456789
    models: [claude-sonnet-4-6]
`, filepath.ToSlash(filepath.Join(t.TempDir(), "probe.db")), extra, baseURL)
	cfg, err := config.Parse([]byte(yaml), func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func kindsOf(jobs []Job) string {
	kinds := make([]string, 0, len(jobs))
	for _, job := range jobs {
		kinds = append(kinds, job.Kind)
	}
	return fmt.Sprint(kinds)
}

func TestDueFollowsIntervalsRetriesAndFilters(t *testing.T) {
	cfg := testConfig(t, "http://127.0.0.1:1", "")
	now := time.Unix(1_800_000_000, 0)
	state := func(kind string, status string, reason string, ago int64) store.State {
		return store.State{ChannelID: "a", Model: "claude-sonnet-4-6", Kind: kind, Status: status, Reason: reason, LastRunAt: now.Unix() - ago}
	}

	// Nothing ran yet: every kind that is on is due.
	if got := kindsOf(Due(cfg, nil, Filter{}, false, now)); got != "[liveness stream]" {
		t.Fatalf("first round: %s", got)
	}
	// Liveness runs every 180s and stream every 1800s.
	states := []store.State{state("liveness", "pass", "", 100), state("stream", "pass", "", 100)}
	if got := kindsOf(Due(cfg, states, Filter{}, false, now)); got != "[]" {
		t.Errorf("100s later: %s", got)
	}
	states = []store.State{state("liveness", "pass", "", 170), state("stream", "pass", "", 170)}
	if got := kindsOf(Due(cfg, states, Filter{}, false, now)); got != "[liveness]" {
		t.Errorf("170s later, within half a tick of the interval: %s", got)
	}
	// The oldest probe comes first.
	states = []store.State{state("liveness", "pass", "", 200), state("stream", "pass", "", 5000)}
	if got := kindsOf(Due(cfg, states, Filter{}, false, now)); got != "[stream liveness]" {
		t.Errorf("oldest first: %s", got)
	}

	// A daily kind without a verdict, or throttled, is retried after the
	// retry interval instead of a day later.
	daily := testConfig(t, "http://127.0.0.1:1", "  retry_interval_seconds: 600")
	daily.Probe.LivenessIntervalSeconds, daily.Probe.StreamIntervalSeconds, daily.Probe.RecallIntervalSeconds = 0, 0, 86400
	recall := func(status string, reason string, ago int64) []store.State {
		s := state("recall", status, reason, ago)
		return []store.State{s}
	}
	if got := kindsOf(Due(daily, recall("pass", "", 700), Filter{}, false, now)); got != "[]" {
		t.Errorf("a passed daily probe waits a day: %s", got)
	}
	if got := kindsOf(Due(daily, recall("inconclusive", "refused", 700), Filter{}, false, now)); got != "[recall]" {
		t.Errorf("an inconclusive probe is retried: %s", got)
	}
	if got := kindsOf(Due(daily, recall("fail", probe.ReasonRateLimited, 700), Filter{}, false, now)); got != "[recall]" {
		t.Errorf("a throttled probe is retried: %s", got)
	}
	if got := kindsOf(Due(daily, recall("fail", probe.ReasonContextLost, 700), Filter{}, false, now)); got != "[]" {
		t.Errorf("another failure waits for its interval: %s", got)
	}

	// A manual round runs what matches the filter whether or not it is due,
	// but never a kind that is turned off.
	states = []store.State{state("liveness", "pass", "", 1), state("stream", "pass", "", 1)}
	if got := kindsOf(Due(cfg, states, Filter{}, true, now)); got != "[liveness stream]" {
		t.Errorf("forced: %s", got)
	}
	if got := kindsOf(Due(cfg, states, Filter{Kind: "stream"}, true, now)); got != "[stream]" {
		t.Errorf("forced with a kind: %s", got)
	}
	if got := kindsOf(Due(cfg, states, Filter{Kind: "recall"}, true, now)); got != "[]" {
		t.Errorf("a kind that is off: %s", got)
	}
	if got := kindsOf(Due(cfg, states, Filter{ChannelID: "other"}, true, now)); got != "[]" {
		t.Errorf("another channel: %s", got)
	}
	if got := kindsOf(Due(cfg, states, Filter{Model: "claude-opus-5"}, true, now)); got != "[]" {
		t.Errorf("another model: %s", got)
	}
}

func TestKindsForACacheLessChannel(t *testing.T) {
	off := false
	channel := config.Channel{ID: "a", Cache: &off, Models: []config.Model{{Name: "claude-opus-5"}, {Name: "claude-sonnet-5"}}}
	if got := fmt.Sprint(KindsFor(Target{Channel: channel, Model: channel.Models[0]})); got != "[stream authenticity recall]" {
		t.Errorf("opus: %s", got)
	}
	// Without a Haiku, liveness runs on the Sonnet.
	if got := fmt.Sprint(KindsFor(Target{Channel: channel, Model: channel.Models[1]})); got != "[liveness stream authenticity recall]" {
		t.Errorf("sonnet: %s", got)
	}
}

type recorder struct {
	mu       sync.Mutex
	findings [][]Finding
}

func (r *recorder) Send(_ context.Context, findings []Finding) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.findings = append(r.findings, findings)
	return nil
}

func TestAlertsAfterRepeatedFailuresCoolDownAndSkipThrottling(t *testing.T) {
	status := http.StatusInternalServerError
	var mu sync.Mutex
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		code := status
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		fmt.Fprint(w, `{"type":"error","error":{"type":"api_error","message":"down"}}`)
	}))
	defer upstream.Close()
	cfg := testConfig(t, upstream.URL, "  stream_interval_seconds: 0\nalert:\n  threshold: 2\n  cooldown_minutes: 60")
	st, err := store.Open(cfg.Database.Path, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SeedChannels(context.Background(), cfg.Channels); err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	alerts := &recorder{}
	sched := New(cfg, st, http.DefaultClient, func(config.Alert) Alerter { return alerts })
	clock := time.Unix(1_800_000_000, 0)
	sched.now = func() time.Time { return clock }
	ctx := context.Background()
	round := func(advance time.Duration) Summary {
		clock = clock.Add(advance)
		return sched.runRound(ctx, Filter{}, true)
	}
	sent := func() int {
		alerts.mu.Lock()
		defer alerts.mu.Unlock()
		return len(alerts.findings)
	}

	if summary := round(0); summary.Failed != 1 || summary.Alerted != 0 || sent() != 0 {
		t.Fatalf("the first failure is below the threshold: %+v", summary)
	}
	if summary := round(3 * time.Minute); summary.Alerted != 1 || sent() != 1 {
		t.Fatalf("the second failure in a row alerts: %+v", summary)
	}
	finding := alerts.findings[0][0]
	if finding.ChannelID != "a" || finding.State.Kind != "liveness" || finding.State.ConsecutiveFailures != 2 || finding.State.Reason != probe.ReasonRequestFailed {
		t.Errorf("finding: %+v", finding)
	}
	if summary := round(3 * time.Minute); summary.Alerted != 0 || sent() != 1 {
		t.Fatalf("no second alert within the cooldown: %+v", summary)
	}
	if summary := round(61 * time.Minute); summary.Alerted != 1 || sent() != 2 {
		t.Fatalf("an alert again after the cooldown: %+v", summary)
	}

	// Out of capacity fails the probe but is not worth an alert.
	mu.Lock()
	status = http.StatusTooManyRequests
	mu.Unlock()
	if summary := round(2 * time.Hour); summary.Failed != 1 || summary.Alerted != 0 || sent() != 2 {
		t.Fatalf("a 429 must not alert: %+v", summary)
	}
	states, _ := st.States(ctx)
	if len(states) != 1 || states[0].Reason != probe.ReasonRateLimited || states[0].ConsecutiveFailures != 5 {
		t.Fatalf("state after the 429: %+v", states)
	}

	// Results past retention are removed; the latest state stays.
	clock = clock.Add(20 * 24 * time.Hour)
	mu.Lock()
	status = http.StatusInternalServerError
	mu.Unlock()
	sched.Tick(ctx)
	runs, _ := st.ListRuns(ctx, store.RunFilter{Limit: 200})
	if len(runs) != 1 {
		t.Fatalf("only the run of the last tick is kept, got %d", len(runs))
	}
	if _, err := st.GetRun(ctx, runs[0].RunID); err != nil {
		t.Fatalf("the kept run must be readable: %v", err)
	}
}

func TestANewOriginIsReportedOnce(t *testing.T) {
	messageID := "msg_bdrk_01ABCdefGHIjkl"
	var mu sync.Mutex
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		id := messageID
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		for _, event := range []string{
			`{"type":"message_start","message":{"id":"` + id + `","model":"claude-sonnet-4-6","usage":{"input_tokens":9,"output_tokens":1}}}`,
			`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"pong"}}`,
			`{"type":"content_block_stop","index":0}`,
			`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}`,
			`{"type":"message_stop"}`,
		} {
			fmt.Fprintf(w, "data: %s\n\n", event)
		}
	}))
	defer upstream.Close()
	// Two kinds probe the pair in every round.
	cfg := testConfig(t, upstream.URL, "")
	st, err := store.Open(cfg.Database.Path, "")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.SeedChannels(context.Background(), cfg.Channels); err != nil {
		t.Fatal(err)
	}
	alerts := &recorder{}
	sched := New(cfg, st, http.DefaultClient, func(config.Alert) Alerter { return alerts })
	clock := time.Unix(1_800_000_000, 0)
	sched.now = func() time.Time { return clock }
	ctx := context.Background()
	round := func() Summary {
		clock = clock.Add(time.Hour)
		return sched.runRound(ctx, Filter{}, true)
	}

	// The first origin of a pair has nothing to differ from, and the same
	// origin again is no news.
	for range 2 {
		if summary := round(); summary.Probed != 2 || summary.Passed != 2 || summary.Alerted != 0 {
			t.Fatalf("an unchanged origin must not alert: %+v", summary)
		}
	}
	mu.Lock()
	messageID = "msg_01XFDUDYJgAACzvnptvVoYEL"
	mu.Unlock()
	if summary := round(); summary.Passed != 2 || summary.Alerted != 1 {
		t.Fatalf("a new origin alerts once although two probes saw it: %+v", summary)
	}
	finding := alerts.findings[0][0]
	if finding.ChannelID != "a" || finding.Model != "claude-sonnet-4-6" || finding.NewOrigin != probe.OriginAnthropic || fmt.Sprint(finding.KnownOrigins) != "[bedrock]" {
		t.Errorf("finding: %+v", finding)
	}
	if summary := round(); summary.Alerted != 0 {
		t.Fatalf("an origin that is known by now must not alert again: %+v", summary)
	}
	// Going back to an origin the pair showed before is not new either.
	mu.Lock()
	messageID = "msg_bdrk_01ABCdefGHIjkl"
	mu.Unlock()
	if summary := round(); summary.Alerted != 0 {
		t.Fatalf("a known origin must not alert: %+v", summary)
	}

	origins, err := st.Origins(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	counted := make(map[string]int)
	for _, origin := range origins {
		counted[origin.Origin] = origin.Runs
	}
	if fmt.Sprint(counted) != "map[anthropic:4 bedrock:6]" {
		t.Errorf("stored origins: %v", counted)
	}
}

func TestManualRoundIsRefusedWhileOneIsRunning(t *testing.T) {
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		<-release
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer upstream.Close()
	cfg := testConfig(t, upstream.URL, "")
	st, err := store.Open(cfg.Database.Path, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SeedChannels(context.Background(), cfg.Channels); err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sched := New(cfg, st, http.DefaultClient, nil)
	ctx := context.Background()

	queued, err := sched.Trigger(ctx, Filter{})
	if err != nil || queued != 2 {
		t.Fatalf("first manual round: queued %d, %v", queued, err)
	}
	if _, err := sched.Trigger(ctx, Filter{}); err != ErrBusy {
		t.Fatalf("a second manual round must be refused, got %v", err)
	}
	close(release)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if queued, err = sched.Trigger(ctx, Filter{Kind: "none"}); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil || queued != 0 {
		t.Fatalf("a manual round is accepted again once the first ended: queued %d, %v", queued, err)
	}
}
