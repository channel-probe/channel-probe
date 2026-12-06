package probe

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"
)

const testModel = "claude-sonnet-4-6"

var testLimits = Limits{SlowFirstTokenMs: 10000, StallGapMs: 3000}

// runKind runs one probe kind against a fake upstream and returns its outcome
// and trace.
func runKind(t *testing.T, serverURL string, kind string, baseline int, signature bool) (Outcome, *Trace) {
	t.Helper()
	trace := &Trace{}
	send := NewSender(http.DefaultClient, Endpoint{BaseURL: serverURL, APIKey: "sk-test-key-0123456789", AnthropicVersion: "2023-06-01"}, 20*time.Second, trace)
	target := Target{Model: testModel}
	ctx := context.Background()
	switch kind {
	case "liveness":
		return Liveness(ctx, send, trace, target), trace
	case "stream":
		return Stream(ctx, send, trace, target, testLimits), trace
	case "authenticity":
		return Authenticity(ctx, send, trace, target, baseline, signature), trace
	case "recall":
		return Recall(ctx, send, trace, target, "A1B2C3D4"), trace
	case "cache":
		return Cache(ctx, send, trace, target, "nonce-"+t.Name()), trace
	}
	t.Fatalf("unknown kind %s", kind)
	return Outcome{}, nil
}

func checkStatus(trace *Trace, name string) string {
	status := ""
	for _, check := range trace.Checks {
		if check.Name == name {
			status = check.Status
		}
	}
	return status
}

func TestProbesPassOnAHealthyUpstream(t *testing.T) {
	upstream, server := newFakeUpstream(t)
	wantRequests := map[string]int{"liveness": 1, "stream": 1, "authenticity": 3, "recall": 5, "cache": 2}
	for _, kind := range []string{"liveness", "stream", "authenticity", "recall", "cache"} {
		before := upstream.count()
		outcome, trace := runKind(t, server.URL, kind, 0, true)
		if outcome.Status != StatusPass {
			t.Errorf("%s: status %s, reason %s, detail %s", kind, outcome.Status, outcome.Reason, outcome.Detail)
		}
		if sent := upstream.count() - before; sent != wantRequests[kind] {
			t.Errorf("%s: sent %d requests, want %d", kind, sent, wantRequests[kind])
		}
		if len(trace.Requests) != wantRequests[kind] {
			t.Errorf("%s: trace holds %d requests, want %d", kind, len(trace.Requests), wantRequests[kind])
		}
		for i, request := range trace.Requests {
			if request.Step != i+1 || request.RequestID == "" || request.RequestBody == "" || request.ResponseBody == "" {
				t.Errorf("%s: request %d is incomplete: step %d id %q", kind, i, request.Step, request.RequestID)
			}
			if !strings.HasPrefix(request.UpstreamRequestID, "req_fake_") {
				t.Errorf("%s: upstream request id %q", kind, request.UpstreamRequestID)
			}
			if strings.Contains(request.RequestBody, "sk-test-key") || strings.Contains(request.ResponseBody, "sk-test-key") {
				t.Errorf("%s: a stored body holds the key", kind)
			}
		}
	}

	// The request carries the key and the version the endpoint needs, and
	// asks for a stream of the configured model.
	header := upstream.headers[0]
	if header.Get("x-api-key") != "sk-test-key-0123456789" || header.Get("anthropic-version") != "2023-06-01" {
		t.Errorf("headers: x-api-key %q, anthropic-version %q", header.Get("x-api-key"), header.Get("anthropic-version"))
	}
	if upstream.requests[0]["model"] != testModel || upstream.requests[0]["stream"] != true {
		t.Errorf("first request: model %v stream %v", upstream.requests[0]["model"], upstream.requests[0]["stream"])
	}
}

func TestAuthenticityRecordsWhatItCouldNotCheck(t *testing.T) {
	_, server := newFakeUpstream(t)
	outcome, trace := runKind(t, server.URL, "authenticity", 0, false)
	if outcome.Status != StatusPass {
		t.Fatalf("status %s: %s", outcome.Status, outcome.Detail)
	}
	for _, name := range []string{CheckInputTokens, CheckForgedSignature, CheckValidSignature} {
		if got := checkStatus(trace, name); got != StatusSkipped {
			t.Errorf("check %s is %q, want skipped", name, got)
		}
	}
	if len(trace.Requests) != 1 {
		t.Errorf("sent %d requests, want 1 without the signature replay", len(trace.Requests))
	}
	if outcome.Metrics.InputTokens == 0 {
		t.Error("the run must report the input tokens that become the baseline")
	}

	// With the signature check on, both replays are verified.
	outcome, trace = runKind(t, server.URL, "authenticity", outcome.Metrics.InputTokens, true)
	if outcome.Status != StatusPass || !strings.Contains(outcome.Detail, "signature verified") {
		t.Fatalf("status %s: %s", outcome.Status, outcome.Detail)
	}
	for _, name := range []string{CheckModel, CheckInputTokens, CheckAnswer, CheckForgedSignature, CheckValidSignature} {
		if got := checkStatus(trace, name); got != StatusPass {
			t.Errorf("check %s is %q, want pass", name, got)
		}
	}
}

// Healthy upstreams count the fixed prompt a few tokens apart, so a count
// within the tolerance of the baseline passes and one past it fails.
func TestAuthenticityInputTokensTolerance(t *testing.T) {
	upstream, server := newFakeUpstream(t)
	healthy, _ := runKind(t, server.URL, "authenticity", 0, false)
	if healthy.Status != StatusPass || healthy.Metrics.InputTokens == 0 {
		t.Fatalf("status %s, %d input tokens: %s", healthy.Status, healthy.Metrics.InputTokens, healthy.Detail)
	}
	baseline := healthy.Metrics.InputTokens

	upstream.extraInputTokens = InjectionTokens
	within, trace := runKind(t, server.URL, "authenticity", baseline, false)
	if within.Status != StatusPass {
		t.Errorf("%d tokens over the baseline: got %s/%s (%s), want pass", InjectionTokens, within.Status, within.Reason, within.Detail)
	}
	if got := checkStatus(trace, CheckInputTokens); got != StatusPass {
		t.Errorf("check %s is %q, want pass", CheckInputTokens, got)
	}

	upstream.extraInputTokens = InjectionTokens + 1
	past, trace := runKind(t, server.URL, "authenticity", baseline, false)
	if past.Status != StatusFail || past.Reason != ReasonInputInflated {
		t.Errorf("%d tokens over the baseline: got %s/%s (%s), want fail/%s", InjectionTokens+1, past.Status, past.Reason, past.Detail, ReasonInputInflated)
	}
	if got := checkStatus(trace, CheckInputTokens); got != StatusFail {
		t.Errorf("check %s is %q, want fail", CheckInputTokens, got)
	}
}

func TestProbesFindUpstreamFaults(t *testing.T) {
	// The input token baseline of the fixed prompt on a healthy upstream.
	_, healthy := newFakeUpstream(t)
	clean, _ := runKind(t, healthy.URL, "authenticity", 0, false)
	baseline := clean.Metrics.InputTokens

	cases := []struct {
		name       string
		kind       string
		fault      func(*fakeUpstream)
		signature  bool
		wantStatus string
		wantReason string
		wantCheck  string
	}{
		{"another model is served", "authenticity", func(u *fakeUpstream) { u.servedModel = "claude-haiku-4-5-20251001" }, false, StatusFail, ReasonModelMismatch, CheckModel},
		{"a dated id of the same model", "authenticity", func(u *fakeUpstream) { u.servedModel = "claude-sonnet-4-6-20260101" }, false, StatusPass, "", ""},
		{"a provider id of the same model", "authenticity", func(u *fakeUpstream) { u.servedModel = "us.anthropic.claude-sonnet-4-6-v1:0" }, false, StatusPass, "", ""},
		{"hidden content inflates the prompt", "authenticity", func(u *fakeUpstream) { u.extraInputTokens = 400 }, false, StatusFail, ReasonInputInflated, CheckInputTokens},
		{"the answer is wrong", "authenticity", func(u *fakeUpstream) { u.wrongAnswer = true }, false, StatusFail, ReasonWrongAnswer, CheckAnswer},
		{"a forged signature is accepted", "authenticity", func(u *fakeUpstream) { u.acceptForged = true }, true, StatusFail, ReasonForgedAccepted, CheckForgedSignature},
		{"out of capacity on the signature replay", "authenticity", func(u *fakeUpstream) { u.statusOnReplay = 429 }, true, StatusFail, ReasonRateLimited, CheckForgedSignature},
		{"early turns are dropped", "recall", func(u *fakeUpstream) { u.dropEarlyTurns = true }, false, StatusFail, ReasonContextLost, CheckRecallCode},
		{"the cache is never written", "cache", func(u *fakeUpstream) { u.noCacheWrite = true; u.noCacheRead = true }, false, StatusFail, ReasonCacheNotWritten, CheckCacheWrite},
		{"the cache is never read", "cache", func(u *fakeUpstream) { u.noCacheRead = true }, false, StatusFail, ReasonCacheNotRead, CheckCacheRead},
		{"the stream is cut", "stream", func(u *fakeUpstream) { u.cutStream = true }, false, StatusFail, ReasonStreamCut, CheckReply},
		{"the reply is empty", "liveness", func(u *fakeUpstream) { u.emptyReply = true }, false, StatusFail, ReasonEmptyReply, CheckReply},
		{"the upstream is out of capacity", "stream", func(u *fakeUpstream) { u.status = 429 }, false, StatusFail, ReasonRateLimited, CheckReply},
		{"the upstream is overloaded", "liveness", func(u *fakeUpstream) { u.status = 529 }, false, StatusFail, ReasonRateLimited, CheckReply},
		{"the upstream fails", "liveness", func(u *fakeUpstream) { u.status = 500 }, false, StatusFail, ReasonRequestFailed, CheckReply},
		{"an error arrives inside the stream", "liveness", func(u *fakeUpstream) { u.errorInStream = "api_error" }, false, StatusFail, ReasonRequestFailed, CheckReply},
		{"an overload arrives inside the stream", "liveness", func(u *fakeUpstream) { u.errorInStream = "overloaded_error" }, false, StatusFail, ReasonRateLimited, CheckReply},
		{"the reply hits the output limit", "stream", func(u *fakeUpstream) { u.stopReason = "max_tokens" }, false, StatusInconclusive, ReasonOutputLimit, CheckReply},
		{"the model declines", "liveness", func(u *fakeUpstream) { u.stopReason = "refusal" }, false, StatusInconclusive, ReasonRefused, CheckReply},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upstream, server := newFakeUpstream(t)
			tc.fault(upstream)
			outcome, trace := runKind(t, server.URL, tc.kind, baseline, tc.signature)
			if outcome.Status != tc.wantStatus || outcome.Reason != tc.wantReason {
				t.Fatalf("got %s/%s (%s), want %s/%s", outcome.Status, outcome.Reason, outcome.Detail, tc.wantStatus, tc.wantReason)
			}
			if tc.wantCheck != "" {
				if got := checkStatus(trace, tc.wantCheck); got != tc.wantStatus {
					t.Errorf("check %s is %q, want %s", tc.wantCheck, got, tc.wantStatus)
				}
			}
		})
	}
}

func TestStreamProbeTimesFirstTextAndStalls(t *testing.T) {
	limits := Limits{SlowFirstTokenMs: 300, StallGapMs: 300}
	run := func(fault func(*fakeUpstream)) (Outcome, *Trace) {
		upstream, server := newFakeUpstream(t)
		fault(upstream)
		trace := &Trace{}
		send := NewSender(http.DefaultClient, Endpoint{BaseURL: server.URL, APIKey: "sk-test-key-0123456789"}, 20*time.Second, trace)
		return Stream(context.Background(), send, trace, Target{Model: testModel}, limits), trace
	}

	outcome, _ := run(func(*fakeUpstream) {})
	if outcome.Status != StatusPass || outcome.Metrics.FirstTextMs <= 0 || outcome.Metrics.OutputTokens == 0 {
		t.Fatalf("healthy stream: %s/%s first text %dms", outcome.Status, outcome.Reason, outcome.Metrics.FirstTextMs)
	}

	outcome, trace := run(func(u *fakeUpstream) { u.firstTextDelay = 900 * time.Millisecond })
	if outcome.Reason != ReasonSlowFirstToken || outcome.Metrics.FirstTextMs < 900 {
		t.Fatalf("slow first text: %s/%s first text %dms", outcome.Status, outcome.Reason, outcome.Metrics.FirstTextMs)
	}
	if checkStatus(trace, CheckFirstText) != StatusFail {
		t.Error("the first_text check must fail")
	}

	// The pause is timed between two reads, so it can come out a little
	// shorter than the upstream slept.
	outcome, trace = run(func(u *fakeUpstream) { u.midGap = 900 * time.Millisecond })
	if outcome.Reason != ReasonStreamStalled || outcome.Metrics.MaxGapMs < 600 {
		t.Fatalf("stalled stream: %s/%s max gap %dms", outcome.Status, outcome.Reason, outcome.Metrics.MaxGapMs)
	}
	if checkStatus(trace, CheckMaxGap) != StatusFail || checkStatus(trace, CheckFirstText) != StatusPass {
		t.Error("only the max_gap check must fail")
	}
}

func TestSenderHandlesAnUnreachableEndpointAndBearerAuth(t *testing.T) {
	trace := &Trace{}
	send := NewSender(http.DefaultClient, Endpoint{BaseURL: "http://127.0.0.1:1", APIKey: "sk-test-key-0123456789"}, 5*time.Second, trace)
	outcome := Liveness(context.Background(), send, trace, Target{Model: testModel})
	if outcome.Status != StatusFail || outcome.Reason != ReasonRequestFailed || !strings.HasPrefix(outcome.Detail, "status 0:") {
		t.Fatalf("unreachable endpoint: %s/%s %s", outcome.Status, outcome.Reason, outcome.Detail)
	}
	if len(trace.Requests) != 1 || trace.Requests[0].StatusCode != 0 || trace.Requests[0].ErrorMessage == "" {
		t.Fatalf("the failed request must be kept: %+v", trace.Requests)
	}

	upstream, server := newFakeUpstream(t)
	trace = &Trace{}
	send = NewSender(http.DefaultClient, Endpoint{BaseURL: server.URL, APIKey: "sk-test-key-0123456789", Auth: "bearer", Headers: map[string]string{"X-Tenant": "acme"}}, 5*time.Second, trace)
	if outcome := Liveness(context.Background(), send, trace, Target{Model: testModel}); outcome.Status != StatusPass {
		t.Fatalf("bearer auth: %s %s", outcome.Status, outcome.Detail)
	}
	header := upstream.headers[0]
	if header.Get("Authorization") != "Bearer sk-test-key-0123456789" || header.Get("x-api-key") != "" || header.Get("X-Tenant") != "acme" {
		t.Errorf("headers: authorization %q, x-api-key %q, x-tenant %q", header.Get("Authorization"), header.Get("x-api-key"), header.Get("X-Tenant"))
	}
}

func TestFamilyAndLivenessModel(t *testing.T) {
	families := map[string]string{
		"claude-sonnet-4-6":                         "claude-sonnet-4-6",
		"us.anthropic.claude-sonnet-4-6-v1:0":       "claude-sonnet-4-6",
		"claude-haiku-4-5-20251001":                 "claude-haiku-4-5",
		"claude-opus-4-1@20250805":                  "claude-opus-4-1",
		"anthropic.claude-3-7-sonnet-20250219-v1:0": "claude-3-7-sonnet",
		"claude-opus-5-thinking":                    "claude-opus-5",
		"gpt-5":                                     "",
	}
	for name, want := range families {
		if got := Family(name); got != want {
			t.Errorf("Family(%q) = %q, want %q", name, got, want)
		}
	}
	if got := LivenessModel([]string{"claude-opus-5", "claude-sonnet-5", "us.anthropic.claude-haiku-4-5-v1:0"}); got != 2 {
		t.Errorf("a Haiku comes first, got index %d", got)
	}
	if got := LivenessModel([]string{"claude-opus-5", "claude-sonnet-5"}); got != 1 {
		t.Errorf("then a Sonnet, got index %d", got)
	}
	if got := LivenessModel([]string{"claude-opus-5", "claude-opus-4-8"}); got != 0 {
		t.Errorf("else the first model, got index %d", got)
	}
	if got := LivenessModel(nil); got != -1 {
		t.Errorf("no models, got index %d", got)
	}
}
