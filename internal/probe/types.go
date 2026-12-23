// Package probe sends real Claude requests to an endpoint and judges the
// replies. A probe only observes: it never changes anything on the endpoint.
package probe

import (
	"fmt"
	"net/http"
)

// Verdicts of a probe run.
const (
	StatusPass = "pass"
	StatusFail = "fail"
	// StatusInconclusive means the probe could not reach a verdict, for
	// example when the model declined the probe prompt.
	StatusInconclusive = "inconclusive"
	// StatusSkipped marks a check the probe does not run on a channel.
	StatusSkipped = "skipped"
)

// Reasons a probe gives for a fail or inconclusive verdict. The board and the
// alert print them, so they are part of the API.
const (
	ReasonRequestFailed    = "request_failed"
	ReasonRateLimited      = "rate_limited"
	ReasonRefused          = "refused"
	ReasonOutputLimit      = "output_limit"
	ReasonEmptyReply       = "empty_reply"
	ReasonStreamCut        = "stream_cut"
	ReasonSlowFirstToken   = "slow_first_token"
	ReasonStreamStalled    = "stream_stalled"
	ReasonModelMismatch    = "model_mismatch"
	ReasonInputInflated    = "input_tokens_inflated"
	ReasonWrongAnswer      = "wrong_answer"
	ReasonNoThinking       = "no_thinking_signature"
	ReasonForgedAccepted   = "forged_signature_accepted"
	ReasonValidRejected    = "valid_signature_rejected"
	ReasonContextLost      = "context_lost"
	ReasonContextTruncated = "context_truncated"
	ReasonCacheNotWritten  = "cache_not_written"
	ReasonCacheNotRead     = "cache_not_read"
)

// Names of the conditions a probe checks. The run detail prints them, so they
// are part of the API.
const (
	CheckReply           = "reply"
	CheckFirstText       = "first_text"
	CheckMaxGap          = "max_gap"
	CheckModel           = "model"
	CheckInputTokens     = "input_tokens"
	CheckAnswer          = "answer"
	CheckForgedSignature = "forged_signature"
	CheckValidSignature  = "valid_signature"
	CheckRecallCode      = "recall_code"
	CheckContextGrows    = "context_grows"
	CheckCacheWrite      = "cache_write"
	CheckCacheRead       = "cache_read"
)

// Metrics are the measurements one probe run or request takes. A field stays
// 0 when the probe kind does not measure it.
type Metrics struct {
	// FirstTokenMs is the time to the first content of any kind, thinking
	// included; FirstTextMs is the time to the first visible text.
	FirstTokenMs     int64 `json:"first_token_ms"`
	FirstTextMs      int64 `json:"first_text_ms"`
	TotalMs          int64 `json:"total_ms"`
	MaxGapMs         int64 `json:"max_gap_ms"`
	InputTokens      int   `json:"input_tokens"`
	OutputTokens     int   `json:"output_tokens"`
	CacheReadTokens  int   `json:"cache_read_tokens"`
	CacheWriteTokens int   `json:"cache_write_tokens"`
}

// Check is one condition a probe run verified: what it expected and what it
// saw. Step is the request the check is about, counted from 1, or 0 when it is
// about the whole run.
type Check struct {
	Name     string `json:"name"`
	Step     int    `json:"step"`
	Status   string `json:"status"`
	Expected string `json:"expected"`
	Actual   string `json:"actual"`
}

// Request is one request a probe run sent, kept so a verdict can be compared
// with what was sent and what came back.
type Request struct {
	Step              int    `json:"step"`
	RequestID         string `json:"request_id"`
	UpstreamRequestID string `json:"upstream_request_id"`
	StatusCode        int    `json:"status_code"`
	ErrorMessage      string `json:"error_message"`
	Metrics
	RequestBody  string `json:"request_body"`
	ResponseBody string `json:"response_body"`
}

// Outcome is the verdict of one probe run.
type Outcome struct {
	Status  string
	Reason  string
	Detail  string
	Metrics Metrics
}

// Trace collects what one probe run did: every request it sent and every
// condition it checked.
type Trace struct {
	Requests []Request
	Checks   []Check
}

// check records one condition about the request sent last, or about the whole
// run when no request was sent yet.
func (t *Trace) check(name string, status string, expected string, actual string) {
	t.Checks = append(t.Checks, Check{Name: name, Step: len(t.Requests), Status: status, Expected: expected, Actual: actual})
}

// verify records a condition that either holds or fails the probe.
func (t *Trace) verify(name string, ok bool, expected string, actual string) {
	status := StatusPass
	if !ok {
		status = StatusFail
	}
	t.check(name, status, expected, actual)
}

func pass(detail string, metrics Metrics) Outcome {
	return Outcome{Status: StatusPass, Detail: detail, Metrics: metrics}
}

func fail(reason string, detail string, metrics Metrics) Outcome {
	return Outcome{Status: StatusFail, Reason: reason, Detail: detail, Metrics: metrics}
}

func inconclusive(reason string, detail string, metrics Metrics) Outcome {
	return Outcome{Status: StatusInconclusive, Reason: reason, Detail: detail, Metrics: metrics}
}

// Usage is the token usage a Claude stream reports.
type Usage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	OutputTokensDetails      struct {
		ThinkingTokens *int `json:"thinking_tokens"`
	} `json:"output_tokens_details"`
}

// ThinkingTokens is the thinking the upstream reports for the reply, or -1
// when it does not report it.
func (u Usage) ThinkingTokens() int {
	if u.OutputTokensDetails.ThinkingTokens == nil {
		return -1
	}
	return *u.OutputTokensDetails.ThinkingTokens
}

// Reply is what one probe request returned.
type Reply struct {
	// StatusCode is 200 on success and the upstream status on failure; 0 means
	// the request failed before the upstream answered.
	StatusCode   int
	ErrMessage   string
	Model        string
	StopReason   string
	SawStop      bool
	Text         string
	Content      []map[string]any
	Usage        Usage
	FirstTokenMs int64
	FirstTextMs  int64
	TotalMs      int64
	MaxGapMs     int64
}

func (r Reply) ok() bool { return r.StatusCode == http.StatusOK }

// promptTokens is the size of the request as the upstream counted it, cached
// or not. An upstream that caches on its own moves tokens out of input_tokens.
func (r Reply) promptTokens() int {
	return r.Usage.InputTokens + r.Usage.CacheReadInputTokens + r.Usage.CacheCreationInputTokens
}

func (r Reply) metrics() Metrics {
	return Metrics{
		FirstTokenMs:     r.FirstTokenMs,
		FirstTextMs:      r.FirstTextMs,
		TotalMs:          r.TotalMs,
		MaxGapMs:         r.MaxGapMs,
		InputTokens:      r.Usage.InputTokens,
		OutputTokens:     r.Usage.OutputTokens,
		CacheReadTokens:  r.Usage.CacheReadInputTokens,
		CacheWriteTokens: r.Usage.CacheCreationInputTokens,
	}
}

// requestFailure turns a failed request into an outcome. A 429 or 529 says
// the upstream is out of capacity; a customer request would have failed the
// same way, so it fails the probe under its own reason.
func (r Reply) requestFailure() Outcome {
	detail := fmt.Sprintf("status %d: %s", r.StatusCode, r.ErrMessage)
	if r.StatusCode == http.StatusTooManyRequests || r.StatusCode == 529 {
		return fail(ReasonRateLimited, detail, r.metrics())
	}
	return fail(ReasonRequestFailed, detail, r.metrics())
}

// Target is one endpoint and model a probe runs against.
type Target struct {
	// Model is the name sent to the endpoint and compared with the name the
	// upstream reports back.
	Model string
}

// Message is one turn of a Claude conversation. Content is a string or a list
// of content blocks.
type Message struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

// Thinking is the thinking parameter of a Claude request.
type Thinking struct {
	Type         string `json:"type"`
	BudgetTokens int    `json:"budget_tokens,omitempty"`
	Display      string `json:"display,omitempty"`
}

// ClaudeRequest is the body of a /v1/messages request. Model and Stream are
// set by the sender.
type ClaudeRequest struct {
	Model        string         `json:"model"`
	MaxTokens    int            `json:"max_tokens"`
	System       any            `json:"system,omitempty"`
	Messages     []Message      `json:"messages"`
	Thinking     *Thinking      `json:"thinking,omitempty"`
	OutputConfig map[string]any `json:"output_config,omitempty"`
	Stream       bool           `json:"stream"`
}
