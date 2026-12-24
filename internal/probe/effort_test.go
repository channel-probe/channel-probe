package probe

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func runEffort(serverURL string) (Outcome, *Trace) {
	trace := &Trace{}
	send := NewSender(http.DefaultClient, Endpoint{BaseURL: serverURL, APIKey: "sk-test-key-0123456789"}, 20*time.Second, trace)
	return Effort(context.Background(), send, trace, Target{Model: "claude-opus-5-5"}), trace
}

func TestEffort(t *testing.T) {
	cases := []struct {
		name     string
		grid     []int
		long     []int
		status   string
		reason   string
		requests int
	}{
		{"low is applied", []int{235, 122, 724}, []int{1621, 2375}, StatusPass, "", 5},
		{"one long reply over the limit", []int{235, 122, 724}, []int{4287, 1620, 125}, StatusPass, "", 6},
		{"low is dropped", []int{158, 4818}, nil, StatusFail, ReasonEffortIgnored, 2},
		{"low is dropped on long replies only", []int{235, 122, 724}, []int{5080, 1620, 4287}, StatusFail, ReasonEffortIgnored, 6},
		{"thinking is not reported", []int{-1}, nil, StatusInconclusive, ReasonThinkingUnreported, 1},
		{"thinking at the limit", []int{effortLowLimit, 0, 0}, []int{effortLowLimit, effortLowLimit}, StatusPass, "", 5},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upstream, server := newFakeUpstream(t)
			upstream.thinkingTokens = slices.Concat(tc.grid, tc.long)
			outcome, trace := runEffort(server.URL)
			if outcome.Status != tc.status || outcome.Reason != tc.reason {
				t.Fatalf("got %s/%s (%s), want %s/%s", outcome.Status, outcome.Reason, outcome.Detail, tc.status, tc.reason)
			}
			if len(trace.Requests) != tc.requests {
				t.Errorf("sent %d requests, want %d", len(trace.Requests), tc.requests)
			}
			if last := trace.Checks[len(trace.Checks)-1]; last.Status != tc.status {
				t.Errorf("the last check is %s, want %s", last.Status, tc.status)
			}
			for i, request := range trace.Requests {
				if !strings.Contains(request.RequestBody, `"effort":"low"`) {
					t.Errorf("request %d does not ask for effort low", i+1)
				}
				// Only the long replies are stored without their text.
				if kept := strings.Contains(request.ResponseBody, "content_block_delta"); kept != (i < effortGridRuns) {
					t.Errorf("request %d keeps its text: %v", i+1, kept)
				}
				if !strings.Contains(request.ResponseBody, "message_delta") {
					t.Errorf("request %d lost its usage event", i+1)
				}
			}
		})
	}
}

func TestEffortRepliesWithoutAVerdict(t *testing.T) {
	cases := []struct {
		name   string
		fault  func(*fakeUpstream)
		status string
		reason string
	}{
		{"out of capacity", func(u *fakeUpstream) { u.status = 429 }, StatusFail, ReasonRateLimited},
		{"failed", func(u *fakeUpstream) { u.status = 500 }, StatusFail, ReasonRequestFailed},
		{"refused", func(u *fakeUpstream) { u.stopReason = "refusal" }, StatusInconclusive, ReasonRefused},
		{"cut", func(u *fakeUpstream) { u.cutStream = true }, StatusFail, ReasonStreamCut},
		{"thinking fills max_tokens", func(u *fakeUpstream) { u.stopReason = "max_tokens"; u.thinkingTokens = []int{8192} }, StatusFail, ReasonEffortIgnored},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upstream, server := newFakeUpstream(t)
			tc.fault(upstream)
			outcome, _ := runEffort(server.URL)
			if outcome.Status != tc.status || outcome.Reason != tc.reason {
				t.Fatalf("got %s/%s (%s), want %s/%s", outcome.Status, outcome.Reason, outcome.Detail, tc.status, tc.reason)
			}
		})
	}
}

func TestSupportsEffort(t *testing.T) {
	for name, want := range map[string]bool{
		"claude-opus-5-5": true, "us.anthropic.claude-opus-5-5-v1:0": true,
		"claude-opus-5-6": true, "us.anthropic.claude-sonnet-5-6": true, "claude-opus-4-8": true, "claude-haiku-5-5": true,
		"claude-sonnet-5": false, "claude-sonnet-5-5": false, "gpt-5.5": false,
	} {
		if SupportsEffort(name) != want {
			t.Errorf("SupportsEffort(%q) is %v", name, !want)
		}
	}
}
