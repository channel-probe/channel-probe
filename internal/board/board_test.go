package board

import (
	"fmt"
	"testing"

	"github.com/channel-probe/channel-probe/internal/config"
	"github.com/channel-probe/channel-probe/internal/probe"
	"github.com/channel-probe/channel-probe/internal/store"
)

func boardConfig(t *testing.T) config.Config {
	t.Helper()
	cfg, err := config.Parse([]byte(`
server: {access_token: t}
probe:
  recall_interval_seconds: 0
channels:
  - id: c-aws
    name: AWS
    base_url: http://aws.test
    api_key: k
    models:
      - claude-sonnet-4-6
      - {name: claude-opus-5, upstream: us.anthropic.claude-opus-5-v1:0}
  - id: b-relay
    name: Relay B
    base_url: http://relay.test
    api_key: k
    models: [claude-sonnet-4-6, claude-opus-5]
  - id: a-vertex
    name: Vertex
    base_url: http://vertex.test
    api_key: k
    models: [claude-sonnet-4-6, claude-haiku-4-5]
  - id: off
    base_url: http://off.test
    api_key: k
    disabled: true
    models: [claude-sonnet-4-6]
`), func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func state(channel string, model string, kind string, status string, reason string) store.State {
	return store.State{ChannelID: channel, Model: model, Kind: kind, Status: status, Reason: reason, LastRunID: "r_" + channel + kind}
}

func TestBuildSumsUpChannelsByModel(t *testing.T) {
	cfg := boardConfig(t)
	states := []store.State{
		// Sonnet: one channel passes, one fails two kinds, one has no verdict.
		state("c-aws", "claude-sonnet-4-6", "stream", "pass", ""),
		state("c-aws", "claude-sonnet-4-6", "authenticity", "pass", ""),
		state("b-relay", "claude-sonnet-4-6", "stream", "fail", "slow_first_token"),
		state("b-relay", "claude-sonnet-4-6", "authenticity", "pass", ""),
		state("b-relay", "claude-sonnet-4-6", "cache", "fail", "cache_not_read"),
		state("a-vertex", "claude-sonnet-4-6", "stream", "pass", ""),
		state("a-vertex", "claude-sonnet-4-6", "authenticity", "inconclusive", "refused"),
		// Opus: every channel passes.
		state("c-aws", "claude-opus-5", "stream", "pass", ""),
		state("b-relay", "claude-opus-5", "stream", "pass", ""),
		// A kind that is turned off, a removed channel and a disabled one do
		// not show.
		state("c-aws", "claude-sonnet-4-6", "recall", "fail", "context_lost"),
		state("gone", "claude-sonnet-4-6", "stream", "fail", "request_failed"),
		state("off", "claude-sonnet-4-6", "stream", "fail", "request_failed"),
	}
	counts := []store.RunCount{
		{ChannelID: "c-aws", Model: "claude-sonnet-4-6", Kind: "stream", Status: "pass", Runs: 40},
		{ChannelID: "b-relay", Model: "claude-sonnet-4-6", Kind: "stream", Status: "pass", Runs: 30},
		{ChannelID: "b-relay", Model: "claude-sonnet-4-6", Kind: "stream", Status: "fail", Runs: 10},
		{ChannelID: "b-relay", Model: "claude-sonnet-4-6", Kind: "liveness", Status: "fail", Runs: 20},
		// Runs without a verdict and the daily kinds do not count toward
		// availability.
		{ChannelID: "b-relay", Model: "claude-sonnet-4-6", Kind: "stream", Status: "inconclusive", Runs: 7},
		{ChannelID: "b-relay", Model: "claude-sonnet-4-6", Kind: "cache", Status: "fail", Runs: 3},
		{ChannelID: "gone", Model: "claude-sonnet-4-6", Kind: "stream", Status: "fail", Runs: 99},
	}
	samples := []store.StreamSample{
		{ChannelID: "c-aws", Model: "claude-sonnet-4-6", FirstTextMs: 1000, TotalMs: 3000, OutputTokens: 200},
		{ChannelID: "c-aws", Model: "claude-sonnet-4-6", FirstTextMs: 2000, TotalMs: 4000, OutputTokens: 200},
		{ChannelID: "b-relay", Model: "claude-sonnet-4-6", FirstTextMs: 9000, TotalMs: 11000, OutputTokens: 100},
		{ChannelID: "gone", Model: "claude-sonnet-4-6", FirstTextMs: 1, TotalMs: 2, OutputTokens: 1},
	}
	origins := []store.OriginCount{
		{ChannelID: "c-aws", Model: "claude-sonnet-4-6", Origin: probe.OriginBedrock, Runs: 40, LastRunAt: 1_799_999_000},
		// A relay that answers from two platforms, mostly from one.
		{ChannelID: "b-relay", Model: "claude-sonnet-4-6", Origin: probe.OriginAnthropic, Runs: 6, LastRunAt: 1_799_990_000},
		{ChannelID: "b-relay", Model: "claude-sonnet-4-6", Origin: probe.OriginBedrock, Runs: 34, LastRunAt: 1_799_999_500},
		{ChannelID: "gone", Model: "claude-sonnet-4-6", Origin: probe.OriginVertex, Runs: 9, LastRunAt: 1},
	}
	got := Build(cfg, states, counts, samples, origins, 24, 1_800_000_000)
	shown := make(map[string]string)
	for _, row := range got.Models[0].Rows {
		shown[row.ChannelID] = fmt.Sprintf("%s %v", row.Origin, row.Origins)
	}
	wantOrigins := map[string]string{
		"c-aws":    "bedrock [{bedrock 40 1799999000}]",
		"b-relay":  "mixed [{bedrock 34 1799999500} {anthropic 6 1799990000}]",
		"a-vertex": " []",
	}
	if fmt.Sprint(shown) != fmt.Sprint(wantOrigins) {
		t.Errorf("origins of the sonnet rows:\n got %v\nwant %v", shown, wantOrigins)
	}

	if got.WindowHours != 24 || got.GeneratedAt != 1_800_000_000 || fmt.Sprint(got.OffKinds) != "[recall]" || len(got.Kinds) != 5 {
		t.Fatalf("header: %+v", got)
	}
	// Models: the failing one first, then by status and name; pending last.
	order := make([]string, 0)
	for _, model := range got.Models {
		order = append(order, model.Model+"="+model.Status)
	}
	if fmt.Sprint(order) != "[claude-sonnet-4-6=fail claude-opus-5=pass claude-haiku-4-5=pending]" {
		t.Fatalf("model order: %v", order)
	}

	sonnet := got.Models[0]
	if sonnet.Channels != 3 || sonnet.Passed != 1 || sonnet.Failed != 1 || sonnet.Inconclusive != 1 || sonnet.Pending != 0 {
		t.Fatalf("sonnet counts: %+v", sonnet)
	}
	if sonnet.Runs != 100 || sonnet.RunsPassed != 70 {
		t.Errorf("sonnet availability %d/%d, want 70/100", sonnet.RunsPassed, sonnet.Runs)
	}
	// P50 of {1000, 2000, 9000} is 2000; speed is 500 tokens over 6 seconds.
	if sonnet.FirstTextP50Ms != 2000 || sonnet.FirstTextP95Ms != 2000 || fmt.Sprintf("%.1f", sonnet.OutputSpeed) != "83.3" {
		t.Errorf("sonnet timing: p50 %d p95 %d speed %f", sonnet.FirstTextP50Ms, sonnet.FirstTextP95Ms, sonnet.OutputSpeed)
	}
	// Rows: failed, then inconclusive, then passed.
	rows := make([]string, 0)
	for _, row := range sonnet.Rows {
		rows = append(rows, row.ChannelID+"="+row.Status)
	}
	if fmt.Sprint(rows) != "[b-relay=fail a-vertex=inconclusive c-aws=pass]" {
		t.Fatalf("row order: %v", rows)
	}
	failing := sonnet.Rows[0]
	if failing.ChannelName != "Relay B" || fmt.Sprint(failing.FailedKinds) != "[stream cache]" {
		t.Errorf("failing row: %+v", failing)
	}
	if failing.Runs != 60 || failing.RunsPassed != 30 || failing.FirstTextP50Ms != 9000 {
		t.Errorf("failing row timing: %+v", failing.Timing)
	}
	if failing.Kinds["cache"].Reason != "cache_not_read" || failing.Kinds["stream"].LastRunID != "r_b-relaystream" {
		t.Errorf("failing row kinds: %+v", failing.Kinds)
	}
	passing := sonnet.Rows[2]
	if _, shown := passing.Kinds["recall"]; shown || len(passing.Kinds) != 2 {
		t.Errorf("a kind that is off must not show: %+v", passing.Kinds)
	}

	opus := got.Models[1]
	if opus.Channels != 2 || opus.Passed != 2 || opus.Runs != 0 || opus.FirstTextP50Ms != 0 {
		t.Errorf("opus: %+v", opus)
	}
	// Rows of equal status are ordered by channel id.
	if opus.Rows[0].ChannelID != "b-relay" || opus.Rows[1].UpstreamModel != "us.anthropic.claude-opus-5-v1:0" {
		t.Errorf("opus rows: %+v %+v", opus.Rows[0], opus.Rows[1])
	}
	haiku := got.Models[2]
	if haiku.Channels != 1 || haiku.Pending != 1 || haiku.Rows[0].Status != StatusPending || len(haiku.Rows[0].FailedKinds) != 0 {
		t.Errorf("haiku: %+v", haiku)
	}

	// The same rows grouped by supplier: what needs attention first.
	order = order[:0]
	for _, supplier := range got.Suppliers {
		order = append(order, supplier.ChannelID+"="+supplier.Status)
	}
	if fmt.Sprint(order) != "[b-relay=fail a-vertex=inconclusive c-aws=pass]" {
		t.Fatalf("supplier order: %v (a disabled or removed channel must not show)", order)
	}

	// Relay B fails on Sonnet and passes on Opus.
	relay := got.Suppliers[0]
	if relay.ChannelName != "Relay B" || relay.Models != 2 || relay.Passed != 1 || relay.Failed != 1 || relay.Inconclusive != 0 || relay.Pending != 0 {
		t.Fatalf("relay summary: %+v", relay)
	}
	if relay.Runs != 60 || relay.RunsPassed != 30 || relay.FirstTextP50Ms != 9000 {
		t.Errorf("relay timing: %+v", relay.Timing)
	}
	// Its failing model comes first, with the kinds it fails.
	if relay.Rows[0].Model != "claude-sonnet-4-6" || relay.Rows[0].Status != "fail" || fmt.Sprint(relay.Rows[0].FailedKinds) != "[stream cache]" {
		t.Errorf("relay failing model: %+v", relay.Rows[0])
	}
	if relay.Rows[1].Model != "claude-opus-5" || relay.Rows[1].Status != "pass" {
		t.Errorf("relay passing model: %+v", relay.Rows[1])
	}

	// Vertex has no verdict on Sonnet and no result yet on Haiku.
	vertex := got.Suppliers[1]
	if vertex.Models != 2 || vertex.Passed != 0 || vertex.Failed != 0 || vertex.Inconclusive != 1 || vertex.Pending != 1 {
		t.Fatalf("vertex summary: %+v", vertex)
	}
	if vertex.Rows[0].Model != "claude-sonnet-4-6" || vertex.Rows[1].Model != "claude-haiku-4-5" || vertex.Rows[1].Status != StatusPending {
		t.Errorf("vertex rows: %+v %+v", vertex.Rows[0], vertex.Rows[1])
	}

	// AWS passes on both of its models; the timing is over both.
	aws := got.Suppliers[2]
	if aws.Models != 2 || aws.Passed != 2 || aws.Runs != 40 || aws.RunsPassed != 40 || aws.FirstTextP50Ms != 1000 || fmt.Sprintf("%.1f", aws.OutputSpeed) != "100.0" {
		t.Fatalf("aws summary: %+v", aws)
	}
	// Models of equal status are ordered by name.
	if aws.Rows[0].Model != "claude-opus-5" || aws.Rows[0].UpstreamModel != "us.anthropic.claude-opus-5-v1:0" || aws.Rows[1].Model != "claude-sonnet-4-6" {
		t.Errorf("aws rows: %+v %+v", aws.Rows[0], aws.Rows[1])
	}

	// Both groupings count the same rows: the totals must agree.
	type totals struct{ rows, passed, failed, inconclusive, pending, runs, runsPassed int }
	var byModel, bySupplier totals
	for _, m := range got.Models {
		byModel = totals{byModel.rows + m.Channels, byModel.passed + m.Passed, byModel.failed + m.Failed, byModel.inconclusive + m.Inconclusive, byModel.pending + m.Pending, byModel.runs + m.Runs, byModel.runsPassed + m.RunsPassed}
	}
	for _, s := range got.Suppliers {
		bySupplier = totals{bySupplier.rows + s.Models, bySupplier.passed + s.Passed, bySupplier.failed + s.Failed, bySupplier.inconclusive + s.Inconclusive, bySupplier.pending + s.Pending, bySupplier.runs + s.Runs, bySupplier.runsPassed + s.RunsPassed}
	}
	if byModel != bySupplier || byModel.rows != 6 {
		t.Fatalf("the two groupings disagree: by model %+v, by supplier %+v", byModel, bySupplier)
	}
	// A row is one object in both groupings, not a copy.
	if got.Models[0].Rows[0] != relay.Rows[0] {
		t.Error("the failing Sonnet row of Relay B must be the same row under its model and under its supplier")
	}
}

func TestBuildWithoutResults(t *testing.T) {
	got := Build(boardConfig(t), nil, nil, nil, nil, 168, 1)
	if len(got.Models) != 3 {
		t.Fatalf("models: %d", len(got.Models))
	}
	if len(got.Suppliers) != 3 {
		t.Fatalf("suppliers: %d", len(got.Suppliers))
	}
	for _, supplier := range got.Suppliers {
		if supplier.Status != StatusPending || supplier.Pending != supplier.Models || supplier.Rows == nil {
			t.Errorf("%s: %+v", supplier.ChannelID, supplier)
		}
	}
	// Pending suppliers are ordered by channel id.
	if got.Suppliers[0].ChannelID != "a-vertex" || got.Suppliers[2].ChannelID != "c-aws" {
		t.Errorf("supplier order: %s, %s, %s", got.Suppliers[0].ChannelID, got.Suppliers[1].ChannelID, got.Suppliers[2].ChannelID)
	}
	for _, model := range got.Models {
		if model.Status != StatusPending || model.Pending != model.Channels || model.Rows == nil {
			t.Errorf("%s: %+v", model.Model, model)
		}
	}
	// Pending models are ordered by name.
	if got.Models[0].Model != "claude-haiku-4-5" || got.Models[2].Model != "claude-sonnet-4-6" {
		t.Errorf("order: %s, %s, %s", got.Models[0].Model, got.Models[1].Model, got.Models[2].Model)
	}
}
