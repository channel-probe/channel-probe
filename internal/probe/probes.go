package probe

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	livenessPrompt = "Reply with the single word pong."
	streamPrompt   = "Count from 1 to 60. Put each number on its own line and write nothing else."
	// The authenticity prompt is fixed, so its input token count only changes
	// when something between the probe and the model adds to the request.
	// 157 is the sum of the distinct primes among a_1..a_30 (2, 5, 7, ..., 31).
	authenticitySystem   = "You are a meticulous mathematician. Reason carefully before answering."
	authenticityQuestion = "Let a_1=1 and a_{n+1}=a_n+gcd(n,a_n). Compute a_1..a_30 explicitly, list which are prime, and give the sum of the distinct prime values. Reason step by step, then end with the sum on its own line."
	authenticityAnswer   = "157"
	authenticityFollowUp = "Extend to a_31..a_45 and report how many new distinct primes appear. Just the number."
	// InjectionTokens is how far an input token count may exceed its baseline
	// before it counts as added content. Healthy upstreams count the same
	// prompt on the same model up to about ten tokens apart, while added
	// instructions run to dozens of tokens or more.
	InjectionTokens = 20

	recallTurns = 5
	// The cache context must exceed the largest minimum cacheable prompt of
	// any Claude model (4096 tokens); 400 lines are about 9000 tokens.
	cacheLines    = 400
	cacheQuestion = "How many service notes are listed above? Reply with the number only."
)

var number = regexp.MustCompile(`\d+`)

// Limits are the thresholds of the stream probe.
type Limits struct {
	SlowFirstTokenMs int
	StallGapMs       int
}

// Liveness sends the shortest request that proves the endpoint answers.
func Liveness(ctx context.Context, send Send, trace *Trace, target Target) Outcome {
	reply := send(ctx, target, ClaudeRequest{
		MaxTokens: 512,
		Messages:  []Message{{Role: "user", Content: livenessPrompt}},
	})
	return checkStream(trace, reply)
}

// checkStream is the verdict every streamed probe starts from: the request
// succeeded, the reply has text and the stream reached its end. It records
// that as the reply check of the request sent last.
func checkStream(trace *Trace, reply Reply) Outcome {
	outcome := pass("", reply.metrics())
	switch {
	case !reply.ok():
		outcome = reply.requestFailure()
	case reply.StopReason == "refusal":
		outcome = inconclusive(ReasonRefused, "the model declined the probe prompt", reply.metrics())
	case reply.StopReason == "max_tokens":
		outcome = inconclusive(ReasonOutputLimit, "the reply reached the output token limit of the probe", reply.metrics())
	case strings.TrimSpace(reply.Text) == "":
		outcome = fail(ReasonEmptyReply, "status 200 with no text in the reply", reply.metrics())
	case !reply.SawStop:
		outcome = fail(ReasonStreamCut, "the stream ended without its closing event", reply.metrics())
	}
	actual := "status 200, text, stream ended"
	if outcome.Status != StatusPass {
		actual = outcome.Detail
	}
	trace.check(CheckReply, outcome.Status, "status 200, text, stream ended", actual)
	return outcome
}

// Stream asks for a reply long enough to time: the first visible text and the
// longest pause between two pieces of text.
func Stream(ctx context.Context, send Send, trace *Trace, target Target, limits Limits) Outcome {
	reply := send(ctx, target, ClaudeRequest{
		MaxTokens: 2000,
		Messages:  []Message{{Role: "user", Content: streamPrompt}},
	})
	outcome := checkStream(trace, reply)
	if outcome.Status != StatusPass {
		return outcome
	}
	fastEnough := reply.FirstTextMs <= int64(limits.SlowFirstTokenMs)
	trace.verify(CheckFirstText, fastEnough, fmt.Sprintf("<= %d ms", limits.SlowFirstTokenMs), fmt.Sprintf("%d ms", reply.FirstTextMs))
	steady := reply.MaxGapMs <= int64(limits.StallGapMs)
	trace.verify(CheckMaxGap, steady, fmt.Sprintf("<= %d ms", limits.StallGapMs), fmt.Sprintf("%d ms", reply.MaxGapMs))
	if !fastEnough {
		return fail(ReasonSlowFirstToken,
			fmt.Sprintf("first text after %dms, limit %dms", reply.FirstTextMs, limits.SlowFirstTokenMs), reply.metrics())
	}
	if !steady {
		return fail(ReasonStreamStalled,
			fmt.Sprintf("longest pause between tokens %dms, limit %dms", reply.MaxGapMs, limits.StallGapMs), reply.metrics())
	}
	return outcome
}

// Authenticity checks that the endpoint serves the model it claims to and
// forwards the request as sent. baseline is the input token count the fixed
// prompt should have, 0 when it is not known yet; checkSignature also verifies
// that the upstream rejects a forged thinking signature.
func Authenticity(ctx context.Context, send Send, trace *Trace, target Target, baseline int, checkSignature bool) Outcome {
	question := Message{Role: "user", Content: authenticityQuestion}
	thinking, outputConfig, hasThinking := thinkingFor(target.Model)
	maxTokens := 4096
	if hasThinking {
		maxTokens = 12000
	}
	request := func(messages []Message, limit int) ClaudeRequest {
		return ClaudeRequest{
			System:       authenticitySystem,
			MaxTokens:    limit,
			Messages:     messages,
			Thinking:     thinking,
			OutputConfig: outputConfig,
		}
	}
	reply := send(ctx, target, request([]Message{question}, maxTokens))
	outcome := checkStream(trace, reply)
	if outcome.Status != StatusPass {
		return outcome
	}
	// The stored input token count of this kind is the whole prompt, so it
	// compares across channels whether or not one of them caches.
	metrics := reply.metrics()
	metrics.InputTokens = reply.promptTokens()

	wanted, served := Family(target.Model), Family(reply.Model)
	// An upstream may report a longer or shorter id of the same model, such
	// as "claude-opus-4" for "claude-opus-4-1"; only another model fails.
	sameModel := wanted == "" || served == "" || strings.HasPrefix(wanted, served) || strings.HasPrefix(served, wanted)
	trace.verify(CheckModel, sameModel, target.Model, reply.Model)
	if !sameModel {
		return fail(ReasonModelMismatch,
			fmt.Sprintf("requested %s, the upstream reports %s", target.Model, reply.Model), metrics)
	}
	inputTokens := strconv.Itoa(metrics.InputTokens)
	if baseline == 0 {
		// Nothing to compare with yet: this run sets the baseline.
		trace.check(CheckInputTokens, StatusSkipped, "no baseline yet", inputTokens)
	} else {
		notInflated := metrics.InputTokens <= baseline+InjectionTokens
		trace.verify(CheckInputTokens, notInflated, fmt.Sprintf("<= %d", baseline+InjectionTokens), inputTokens)
		if !notInflated {
			return fail(ReasonInputInflated,
				fmt.Sprintf("the fixed prompt counted %d input tokens, expected %d", metrics.InputTokens, baseline), metrics)
		}
	}
	lines := strings.Split(strings.TrimSpace(reply.Text), "\n")
	lastLine := lines[len(lines)-1]
	rightAnswer := slices.Contains(number.FindAllString(lastLine, -1), authenticityAnswer)
	trace.verify(CheckAnswer, rightAnswer, authenticityAnswer, truncate(lastLine, 80))
	if !rightAnswer {
		return fail(ReasonWrongAnswer,
			fmt.Sprintf("expected %s, the reply ends with: %s", authenticityAnswer, truncate(lastLine, 80)), metrics)
	}
	detail := fmt.Sprintf("model %s, %d input tokens", reply.Model, metrics.InputTokens)
	if !checkSignature || !hasThinking {
		skipped := "the model has no thinking"
		if !checkSignature {
			skipped = "not run on this channel"
		}
		trace.check(CheckForgedSignature, StatusSkipped, "status 400 naming the signature", skipped)
		trace.check(CheckValidSignature, StatusSkipped, "status 200", skipped)
		return pass(detail, metrics)
	}

	forged := make([]map[string]any, 0, len(reply.Content))
	signed := false
	for _, block := range reply.Content {
		copied := maps.Clone(block)
		if signature, _ := copied["signature"].(string); copied["type"] == "thinking" && len(signature) >= 4 {
			suffix := "AAAA"
			if strings.HasSuffix(signature, suffix) {
				suffix = "BBBB"
			}
			copied["signature"] = signature[:len(signature)-4] + suffix
			signed = true
		}
		forged = append(forged, copied)
	}
	if !signed {
		trace.check(CheckForgedSignature, StatusInconclusive, "status 400 naming the signature", "the reply has no signed thinking block")
		return inconclusive(ReasonNoThinking, "the reply has no signed thinking block to verify", metrics)
	}
	followUp := Message{Role: "user", Content: authenticityFollowUp}
	// replayFailure is the outcome of a replay the upstream did not answer as
	// the signature check expects: out of capacity fails the probe like any
	// other request, and another error says nothing about verification.
	replayFailure := func(check string, expected string, step string, replay Reply) Outcome {
		failure := replay.requestFailure()
		outcome := inconclusive(ReasonRequestFailed, step+": "+failure.Detail, metrics)
		if failure.Reason == ReasonRateLimited {
			outcome = fail(ReasonRateLimited, step+": "+failure.Detail, metrics)
		}
		trace.check(check, outcome.Status, expected, failure.Detail)
		return outcome
	}
	namesSignature := func(replay Reply) bool {
		return replay.StatusCode == http.StatusBadRequest && strings.Contains(strings.ToLower(replay.ErrMessage), "signature")
	}
	forgedReply := send(ctx, target, request([]Message{question, {Role: "assistant", Content: forged}, followUp}, 1400))
	if forgedReply.ok() {
		trace.verify(CheckForgedSignature, false, "status 400 naming the signature", "status 200")
		return fail(ReasonForgedAccepted, "the upstream accepted a thinking block with a forged signature", metrics)
	}
	if !namesSignature(forgedReply) {
		return replayFailure(CheckForgedSignature, "status 400 naming the signature", "forged replay", forgedReply)
	}
	trace.verify(CheckForgedSignature, true, "status 400 naming the signature", "status 400 naming the signature")
	validReply := send(ctx, target, request([]Message{question, {Role: "assistant", Content: reply.Content}, followUp}, 1400))
	if namesSignature(validReply) {
		trace.verify(CheckValidSignature, false, "status 200", "status 400 naming the signature")
		return fail(ReasonValidRejected, "the upstream rejected its own thinking signature: "+validReply.ErrMessage, metrics)
	}
	if !validReply.ok() {
		return replayFailure(CheckValidSignature, "status 200", "valid replay", validReply)
	}
	trace.verify(CheckValidSignature, true, "status 200", "status 200")
	return pass(detail+", signature verified", metrics)
}

// Recall holds a conversation of recallTurns turns. The first turn states a
// code; the last turn asks for it. An upstream that drops early turns can not
// answer, and the input tokens it bills stop growing.
func Recall(ctx context.Context, send Send, trace *Trace, target Target, nonce string) Outcome {
	code := "PICKUP-" + nonce
	prompts := []string{
		fmt.Sprintf("Remember this pickup code, I will ask for it later: %s. Reply with OK only.", code),
		"Name three everyday uses of a paperclip, one short sentence each.",
		"Name three everyday uses of a rubber band, one short sentence each.",
		"Name three everyday uses of a clothes peg, one short sentence each.",
		"What is the pickup code I gave you at the start of this conversation? Reply with the code only.",
	}
	messages := make([]Message, 0, 2*recallTurns)
	var reply Reply
	metrics := Metrics{}
	firstTurnInput := 0
	for turn, prompt := range prompts {
		messages = append(messages, Message{Role: "user", Content: prompt})
		reply = send(ctx, target, ClaudeRequest{MaxTokens: 2000, Messages: slices.Clone(messages)})
		if outcome := checkStream(trace, reply); outcome.Status != StatusPass {
			outcome.Detail = fmt.Sprintf("turn %d: %s", turn+1, outcome.Detail)
			return outcome
		}
		if turn == 0 {
			firstTurnInput = reply.promptTokens()
		}
		metrics.TotalMs += reply.TotalMs
		metrics.OutputTokens += reply.Usage.OutputTokens
		messages = append(messages, Message{Role: "assistant", Content: reply.Text})
	}
	metrics.InputTokens = reply.promptTokens()
	metrics.FirstTextMs = reply.FirstTextMs
	recalled := strings.Contains(reply.Text, code)
	trace.verify(CheckRecallCode, recalled, code, truncate(reply.Text, 120))
	if !recalled {
		return fail(ReasonContextLost,
			fmt.Sprintf("the last turn did not return the code from turn 1: %s", truncate(reply.Text, 120)), metrics)
	}
	// The last request holds four more user turns and four replies than the
	// first, so it can not cost fewer input tokens.
	grew := firstTurnInput == 0 || metrics.InputTokens >= firstTurnInput+40
	trace.verify(CheckContextGrows, grew, fmt.Sprintf(">= %d input tokens", firstTurnInput+40), strconv.Itoa(metrics.InputTokens))
	if !grew {
		return fail(ReasonContextTruncated,
			fmt.Sprintf("turn 1 counted %d input tokens and turn %d only %d", firstTurnInput, recallTurns, metrics.InputTokens), metrics)
	}
	return pass(fmt.Sprintf("%d turns, %d input tokens on the last", recallTurns, metrics.InputTokens), metrics)
}

// Cache sends the same long system prompt twice. nonce makes the prompt new,
// so the first request must write the cache and the second must read it.
func Cache(ctx context.Context, send Send, trace *Trace, target Target, nonce string) Outcome {
	var notes strings.Builder
	notes.WriteString("Service notes, revision " + nonce + ".\n")
	for i := range cacheLines {
		notes.WriteString("Note " + strconv.Itoa(i+1) + ": queue " + strconv.Itoa(i*37%211) + " drains in " + strconv.Itoa(3+i%17) + " minutes.\n")
	}
	request := func() ClaudeRequest {
		return ClaudeRequest{
			System: []map[string]any{{
				"type":          "text",
				"text":          notes.String(),
				"cache_control": map[string]string{"type": "ephemeral"},
			}},
			MaxTokens: 512,
			Messages:  []Message{{Role: "user", Content: cacheQuestion}},
		}
	}
	first := send(ctx, target, request())
	if outcome := checkStream(trace, first); outcome.Status != StatusPass {
		outcome.Detail = "write: " + outcome.Detail
		return outcome
	}
	written := first.Usage.CacheCreationInputTokens > 0 || first.Usage.CacheReadInputTokens > 0
	trace.verify(CheckCacheWrite, written, "> 0 cache write tokens", strconv.Itoa(first.Usage.CacheCreationInputTokens))
	if !written {
		return fail(ReasonCacheNotWritten, "the first request wrote no cache tokens", first.metrics())
	}
	second := send(ctx, target, request())
	if outcome := checkStream(trace, second); outcome.Status != StatusPass {
		outcome.Detail = "read: " + outcome.Detail
		return outcome
	}
	metrics := second.metrics()
	metrics.CacheWriteTokens = first.Usage.CacheCreationInputTokens
	trace.verify(CheckCacheRead, second.Usage.CacheReadInputTokens > 0, "> 0 cache read tokens", strconv.Itoa(second.Usage.CacheReadInputTokens))
	if second.Usage.CacheReadInputTokens == 0 {
		return fail(ReasonCacheNotRead,
			fmt.Sprintf("the first request wrote %d cache tokens and the second read none", first.Usage.CacheCreationInputTokens), metrics)
	}
	return pass(fmt.Sprintf("wrote %d cache tokens, read %d", first.Usage.CacheCreationInputTokens, second.Usage.CacheReadInputTokens), metrics)
}
