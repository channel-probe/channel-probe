package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/channel-probe/channel-probe/internal/board"
	"github.com/channel-probe/channel-probe/internal/config"
	"github.com/channel-probe/channel-probe/internal/scheduler"
	"github.com/channel-probe/channel-probe/internal/store"
)

// upstream is a minimal Claude endpoint: it answers every prompt with a short
// stream, or with a fixed status when failing is set.
type upstream struct {
	mu      sync.Mutex
	failing int
	hits    int
}

func (u *upstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body struct {
		Model    string `json:"model"`
		Messages []struct {
			Content any `json:"content"`
		} `json:"messages"`
	}
	_ = json.Unmarshal(raw, &body)
	u.mu.Lock()
	u.hits++
	failing := u.failing
	u.mu.Unlock()
	if failing != 0 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(failing)
		fmt.Fprint(w, `{"type":"error","error":{"type":"api_error","message":"the upstream failed, key sk-secret-key-123456"}}`)
		return
	}
	prompt, _ := body.Messages[len(body.Messages)-1].Content.(string)
	answer := "pong"
	if strings.HasPrefix(prompt, "Count from 1 to 60") {
		answer = "1\n2\n3\n4\n5\n6"
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("request-id", "req_up_1")
	flusher := w.(http.Flusher)
	send := func(data string) {
		fmt.Fprintf(w, "data: %s\n\n", data)
		flusher.Flush()
	}
	send(fmt.Sprintf(`{"type":"message_start","message":{"model":%q,"usage":{"input_tokens":12,"output_tokens":1}}}`, body.Model))
	send(`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
	encoded, _ := json.Marshal(answer)
	send(fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":%s}}`, encoded))
	time.Sleep(5 * time.Millisecond)
	send(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"\n"}}`)
	send(`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":20}}`)
	send(`{"type":"message_stop"}`)
}

type alertRecorder struct {
	mu       sync.Mutex
	findings [][]scheduler.Finding
	// built are the alert settings every sender was built from.
	built []config.Alert
	// failWith is returned by Send when it is set.
	failWith error
}

// sender returns the recorder as the alert sender for settings, noting them.
func (a *alertRecorder) sender(settings config.Alert) scheduler.Alerter {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.built = append(a.built, settings)
	return a
}

func (a *alertRecorder) Send(_ context.Context, findings []scheduler.Finding) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.findings = append(a.findings, findings)
	return a.failWith
}

type fixture struct {
	cfg     config.Config
	store   *store.Store
	sched   *scheduler.Scheduler
	alerts  *alertRecorder
	good    *upstream
	bad     *upstream
	handler http.Handler
}

// newFixture configures two channels that both serve claude-sonnet-4-6, one of
// which also serves a Haiku under a provider name, with only the liveness and
// stream probes on.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	good, bad := &upstream{}, &upstream{}
	goodServer, badServer := httptest.NewServer(good), httptest.NewServer(bad)
	t.Cleanup(goodServer.Close)
	t.Cleanup(badServer.Close)
	yaml := fmt.Sprintf(`
server:
  access_token: board-token
database:
  path: %q
probe:
  authenticity_interval_seconds: 0
  recall_interval_seconds: 0
  cache_interval_seconds: 0
  effort_interval_seconds: 0
  concurrency: 2
alert:
  threshold: 2
  cooldown_minutes: 60
channels:
  - id: aws-main
    name: AWS main
    base_url: %s/v1/messages
    api_key: ${GOOD_KEY}
    models:
      - claude-sonnet-4-6
      - name: claude-haiku-4-5
        upstream: us.anthropic.claude-haiku-4-5-v1:0
  - id: relay-b
    base_url: %s
    api_key: sk-secret-key-123456
    auth: bearer
    models: [claude-sonnet-4-6]
  - id: retired
    base_url: %s
    api_key: sk-secret-key-123456
    disabled: true
    models: [claude-sonnet-4-6]
`, filepath.ToSlash(filepath.Join(t.TempDir(), "probe.db")), goodServer.URL, badServer.URL, badServer.URL)
	cfg, err := config.Parse([]byte(yaml), func(name string) string {
		if name == "GOOD_KEY" {
			return "sk-good-key-123456"
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(cfg.Database.Path, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SeedChannels(context.Background(), cfg.Channels); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	alerts := &alertRecorder{}
	sched := scheduler.New(cfg, st, http.DefaultClient, alerts.sender)
	web := fstest.MapFS{"index.html": {Data: []byte("<!doctype html><title>board</title>")}}
	return &fixture{cfg: cfg, store: st, sched: sched, alerts: alerts, good: good, bad: bad,
		handler: New(context.Background(), cfg, st, sched, web, alerts.sender).Handler()}
}

// call sends a request to the API and decodes the data of the answer into out.
func (f *fixture) call(t *testing.T, method string, path string, token string, body string, out any) (int, string) {
	t.Helper()
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	recorder := httptest.NewRecorder()
	f.handler.ServeHTTP(recorder, request)
	var envelope struct {
		Success bool            `json:"success"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if strings.HasPrefix(recorder.Header().Get("Content-Type"), "application/json") {
		if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
			t.Fatalf("%s %s: %v: %s", method, path, err, recorder.Body.String())
		}
		if out != nil && len(envelope.Data) > 0 {
			if err := json.Unmarshal(envelope.Data, out); err != nil {
				t.Fatalf("%s %s: %v", method, path, err)
			}
		}
	}
	return recorder.Code, envelope.Message
}

func TestConfigurationIsReadAsWritten(t *testing.T) {
	f := newFixture(t)
	if len(f.cfg.Channels) != 3 || f.cfg.Channels[0].BaseURL == "" || strings.HasSuffix(f.cfg.Channels[0].BaseURL, "/v1/messages") {
		t.Fatalf("channels: %+v", f.cfg.Channels)
	}
	if f.cfg.Channels[0].APIKey != "sk-good-key-123456" {
		t.Errorf("the key must come from the environment, got %q", f.cfg.Channels[0].APIKey)
	}
	if f.cfg.Channels[1].Name != "relay-b" || f.cfg.Channels[1].Auth != "bearer" {
		t.Errorf("channel defaults: %+v", f.cfg.Channels[1])
	}
	if got := f.cfg.Channels[0].Models[1].UpstreamName(); got != "us.anthropic.claude-haiku-4-5-v1:0" {
		t.Errorf("upstream model %q", got)
	}
	if off := f.cfg.Probe.OffKinds(); len(off) != 4 {
		t.Errorf("off kinds %v", off)
	}

	targets := scheduler.Targets(f.cfg)
	if len(targets) != 3 {
		t.Fatalf("a disabled channel is not probed: %d targets", len(targets))
	}
	// Liveness runs on one model per channel: the Haiku where there is one.
	kinds := map[string][]string{}
	for _, target := range targets {
		kinds[target.Channel.ID+"/"+target.Model.Name] = scheduler.KindsFor(target)
	}
	if got := fmt.Sprint(kinds["aws-main/claude-sonnet-4-6"]); !strings.Contains(got, "stream") || strings.Contains(got, "liveness") {
		t.Errorf("aws-main sonnet kinds %s", got)
	}
	if got := fmt.Sprint(kinds["aws-main/claude-haiku-4-5"]); !strings.Contains(got, "liveness") {
		t.Errorf("aws-main haiku kinds %s", got)
	}

	for name, yaml := range map[string]string{
		"no token":      "channels: [{id: a, base_url: 'http://x', api_key: k, models: [m]}]",
		"bad id":        "server: {access_token: t}\nchannels: [{id: 'a b', base_url: 'http://x', api_key: k, models: [m]}]",
		"twice":         "server: {access_token: t}\nchannels: [{id: a, base_url: 'http://x', api_key: k, models: [m]}, {id: a, base_url: 'http://x', api_key: k, models: [m]}]",
		"no models":     "server: {access_token: t}\nchannels: [{id: a, base_url: 'http://x', api_key: k}]",
		"bad url":       "server: {access_token: t}\nchannels: [{id: a, base_url: 'x', api_key: k, models: [m]}]",
		"unset env key": "server: {access_token: t}\nchannels: [{id: a, base_url: 'http://x', api_key: '${NOT_SET}', models: [m]}]",
	} {
		if _, err := config.Parse([]byte(yaml), func(string) string { return "" }); err == nil {
			t.Errorf("%s: the configuration must be rejected", name)
		}
	}
}

func TestBoardSumsUpEveryChannelOfAModel(t *testing.T) {
	f := newFixture(t)
	f.bad.failing = 500
	ctx := context.Background()

	if code, _ := f.call(t, http.MethodGet, "/api/board", "", "", nil); code != http.StatusUnauthorized {
		t.Fatalf("without a token: status %d", code)
	}
	if code, _ := f.call(t, http.MethodGet, "/api/board", "wrong", "", nil); code != http.StatusUnauthorized {
		t.Fatalf("with a wrong token: status %d", code)
	}

	// Before any probe ran, every row is pending.
	var empty board.Board
	if code, _ := f.call(t, http.MethodGet, "/api/board", "board-token", "", &empty); code != http.StatusOK {
		t.Fatalf("board: status %d", code)
	}
	if len(empty.Models) != 2 || empty.Models[0].Status != board.StatusPending || empty.Models[0].Pending != empty.Models[0].Channels {
		t.Fatalf("empty board: %+v", empty.Models[0])
	}

	first := f.sched.Tick(ctx)
	// aws-main: stream on Sonnet, liveness and stream on Haiku; relay-b:
	// liveness and stream on Sonnet.
	if first.Probed != 5 || first.Passed != 3 || first.Failed != 2 {
		t.Fatalf("first round: %+v", first)
	}
	if len(f.alerts.findings) != 0 {
		t.Fatalf("one failure is below the alert threshold: %+v", f.alerts.findings)
	}
	// Nothing is due right after a round.
	if again := f.sched.Tick(ctx); again.Probed != 0 {
		t.Fatalf("a second tick ran %d probes", again.Probed)
	}

	var got board.Board
	f.call(t, http.MethodGet, "/api/board?hours=24", "board-token", "", &got)
	if len(got.OffKinds) != 4 || len(got.Kinds) != 6 {
		t.Errorf("kinds %v off %v", got.Kinds, got.OffKinds)
	}
	// The model with a failing channel comes first.
	sonnet, haiku := got.Models[0], got.Models[1]
	if sonnet.Model != "claude-sonnet-4-6" || sonnet.Status != "fail" || sonnet.Channels != 2 || sonnet.Passed != 1 || sonnet.Failed != 1 {
		t.Fatalf("sonnet summary: %+v", sonnet)
	}
	if sonnet.Runs != 3 || sonnet.RunsPassed != 1 {
		t.Errorf("sonnet availability %d/%d, want 1/3", sonnet.RunsPassed, sonnet.Runs)
	}
	failing := sonnet.Rows[0]
	if failing.ChannelID != "relay-b" || failing.Status != "fail" || fmt.Sprint(failing.FailedKinds) != "[liveness stream]" {
		t.Fatalf("the failing channel comes first with its failed kinds: %+v", failing)
	}
	if state := failing.Kinds["stream"]; state.Reason != "request_failed" || state.ConsecutiveFailures != 1 || state.LastRunID == "" {
		t.Errorf("failing stream state: %+v", state)
	}
	if strings.Contains(failing.Kinds["stream"].Detail, "sk-secret-key") {
		t.Error("the board must not show the key an upstream echoed")
	}
	passing := sonnet.Rows[1]
	if passing.ChannelID != "aws-main" || passing.ChannelName != "AWS main" || passing.Status != "pass" || len(passing.FailedKinds) != 0 {
		t.Fatalf("passing channel: %+v", passing)
	}
	if _, has := passing.Kinds["liveness"]; has {
		t.Error("liveness does not run on the Sonnet of a channel that has a Haiku")
	}
	if passing.FirstTextP50Ms <= 0 || passing.OutputSpeed <= 0 {
		t.Errorf("stream timing: p50 %d speed %f", passing.FirstTextP50Ms, passing.OutputSpeed)
	}
	if haiku.Model != "claude-haiku-4-5" || haiku.Status != "pass" || haiku.Channels != 1 || haiku.Rows[0].UpstreamModel != "us.anthropic.claude-haiku-4-5-v1:0" {
		t.Fatalf("haiku summary: %+v", haiku)
	}

	// The run detail holds the checks and the requests, without the key.
	var run store.Run
	if code, _ := f.call(t, http.MethodGet, "/api/runs/"+failing.Kinds["stream"].LastRunID, "board-token", "", &run); code != http.StatusOK {
		t.Fatalf("run detail: status %d", code)
	}
	if run.ChannelID != "relay-b" || run.Kind != "stream" || run.Status != "fail" || len(run.Checks) != 1 || len(run.Requests) != 1 {
		t.Fatalf("run detail: %+v", run)
	}
	request := run.Requests[0]
	if request.StatusCode != 500 || !strings.Contains(request.RequestBody, `"stream":true`) || strings.Contains(request.ResponseBody, "sk-secret-key") || strings.Contains(request.ErrorMessage, "sk-secret-key") {
		t.Errorf("kept request: %+v", request)
	}
	if code, _ := f.call(t, http.MethodGet, "/api/runs/r_missing", "board-token", "", nil); code != http.StatusNotFound {
		t.Errorf("a missing run: status %d", code)
	}
	var listed struct {
		Items []store.Run `json:"items"`
	}
	f.call(t, http.MethodGet, "/api/runs?status=fail&channel_id=relay-b", "board-token", "", &listed)
	if len(listed.Items) != 2 || listed.Items[0].Requests != nil {
		t.Errorf("listed runs: %d", len(listed.Items))
	}

	// A manual round probes everything again; the second failure in a row
	// raises one alert with both findings.
	var queued struct {
		Queued int `json:"queued"`
	}
	if code, message := f.call(t, http.MethodPost, "/api/probe", "board-token", `{"channel_id":"relay-b"}`, &queued); code != http.StatusOK || queued.Queued != 2 {
		t.Fatalf("manual round: status %d queued %d %s", code, queued.Queued, message)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		f.alerts.mu.Lock()
		sent := len(f.alerts.findings)
		f.alerts.mu.Unlock()
		if sent > 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	f.alerts.mu.Lock()
	defer f.alerts.mu.Unlock()
	if len(f.alerts.findings) != 1 || len(f.alerts.findings[0]) != 2 {
		t.Fatalf("alerts after the second failure: %+v", f.alerts.findings)
	}
	if finding := f.alerts.findings[0][0]; finding.ChannelID != "relay-b" || finding.State.ConsecutiveFailures != 2 {
		t.Errorf("finding: %+v", finding)
	}
}

func TestStaticPageAndHealth(t *testing.T) {
	f := newFixture(t)
	recorder := httptest.NewRecorder()
	f.handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/", nil))
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), "<title>board</title>") {
		t.Fatalf("page: status %d", recorder.Code)
	}
	if recorder.Header().Get("X-Frame-Options") != "DENY" {
		t.Error("the page must not be framed")
	}
	if code, _ := f.call(t, http.MethodGet, "/healthz", "", "", nil); code != http.StatusOK {
		t.Errorf("health: status %d", code)
	}
	if code, _ := f.call(t, http.MethodGet, "/api/unknown", "board-token", "", nil); code != http.StatusNotFound {
		t.Errorf("unknown API: status %d", code)
	}
}
