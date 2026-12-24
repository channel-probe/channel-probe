package probe

import (
	"context"
	_ "embed"
	"fmt"
	"strings"
	"time"
)

// EffortStepLimit is the least time one request of the effort probe gets. The
// long question takes up to three minutes on a working channel.
const EffortStepLimit = 6 * time.Minute

const (
	CheckEffortGrid = "effort_grid"
	CheckEffortLong = "effort_long"

	ReasonEffortIgnored      = "effort_not_applied"
	ReasonThinkingUnreported = "thinking_not_reported"

	// effortLowLimit is the thinking a request at effort low may use. It is set for
	// claude-opus-5-5: a working upstream stays below it on both questions,
	// one that drops the setting goes past it on the grid question. The same
	// holds for the other models SupportsEffort lists.
	effortLowLimit = 3000

	effortGridRuns = 3
	// effortLongNeeded is how many long replies on the same side of the limit
	// decide. A faulty upstream also returns short thinking at times, so one
	// reply is not enough.
	effortLongNeeded = 2

	effortGridQuestion = "Work out the following exactly, modulo 998,244,353. Take a 6 by 9 grid of vertices (i,j), i=0..5, j=0..8. " +
		"The edge between (i,j) and (i,j+1) has weight 2 + ((5*i + 9*j + 4*i*j) mod 17), and is absent when (3*i + 4*j) mod 9 equals 5. " +
		"The edge between (i,j) and (i+1,j) has weight 2 + ((13*i + 7*j + 3*i*j) mod 11), and is absent when (4*i + 3*j) mod 12 equals 7. " +
		"Compute the sum over all spanning trees of the product of the edge weights. You have no tools. " +
		"Use the matrix-tree theorem with exact modular arithmetic, and check the result independently with a different vertex ordering. " +
		"Give the final residue and a short description of the method. Do not print intermediate arithmetic and do not answer with a program."
	effortLongQuestion = "请开始输出分镜脚本。"
)

// effortLongPrompt asks for a storyboard of a chapter of Journey to
// the West, a text in the public domain. The reply runs to about 12,000
// tokens. Some upstreams apply effort low to short questions and overthink on
// requests like this one.
//
//go:embed effort_long_prompt.txt
var effortLongPrompt string

// SupportsEffort says whether the effort probe has a measured limit for the
// model. Other models think a different amount, so the limit says nothing
// about them.
func SupportsEffort(modelName string) bool {
	switch Family(modelName) {
	case "claude-opus-4-8", "claude-opus-5-5", "claude-opus-5-6", "claude-sonnet-5-6", "claude-haiku-5-5":
		return true
	}
	return false
}

// Effort checks that the channel applies output_config.effort. No reply states
// the effort it ran at, so the probe asks for effort low and reads the thinking
// tokens the upstream reports.
func Effort(ctx context.Context, send Send, trace *Trace, target Target) Outcome {
	limit := fmt.Sprintf("thinking <= %d tokens", effortLowLimit)
	low := map[string]any{"effort": "low"}

	used := make([]string, 0, effortGridRuns)
	for range effortGridRuns {
		reply := send(ctx, target, ClaudeRequest{
			MaxTokens:    8192,
			Messages:     []Message{{Role: "user", Content: effortGridQuestion}},
			Thinking:     &Thinking{Type: "adaptive", Display: "omitted"},
			OutputConfig: low,
		})
		tokens, problem := effortTokens(reply)
		if problem != nil {
			trace.check(CheckEffortGrid, problem.Status, limit, problem.Detail)
			return *problem
		}
		used = append(used, fmt.Sprint(tokens))
		if tokens > effortLowLimit {
			trace.check(CheckEffortGrid, StatusFail, limit, strings.Join(used, ", "))
			return fail(ReasonEffortIgnored,
				fmt.Sprintf("the grid question used %d thinking tokens at effort low, limit %d", tokens, effortLowLimit), reply.metrics())
		}
	}
	trace.check(CheckEffortGrid, StatusPass, limit, strings.Join(used, ", "))
	grid := strings.Join(used, ", ")

	used = used[:0]
	over := 0
	for {
		reply := send(ctx, target, ClaudeRequest{
			MaxTokens:    64000,
			System:       effortLongPrompt,
			Messages:     []Message{{Role: "user", Content: effortLongQuestion}},
			OutputConfig: low,
		})
		dropReplyText(trace)
		tokens, problem := effortTokens(reply)
		if problem != nil {
			trace.check(CheckEffortLong, problem.Status, limit, problem.Detail)
			return *problem
		}
		used = append(used, fmt.Sprint(tokens))
		if tokens > effortLowLimit {
			over++
		}
		seen := strings.Join(used, ", ")
		switch {
		case over >= effortLongNeeded:
			trace.check(CheckEffortLong, StatusFail, limit, seen)
			return fail(ReasonEffortIgnored,
				fmt.Sprintf("the long question used %s thinking tokens at effort low, limit %d", seen, effortLowLimit), reply.metrics())
		case len(used)-over >= effortLongNeeded:
			trace.check(CheckEffortLong, StatusPass, limit, seen)
			return pass(fmt.Sprintf("thinking tokens at effort low: grid question %s; long question %s", grid, seen), reply.metrics())
		}
	}
}

// effortTokens returns the thinking tokens of a reply, or the outcome of a reply
// that gives none to judge. A reply cut at max_tokens still counts: thinking
// up to the limit is what the probe looks for.
func effortTokens(reply Reply) (int, *Outcome) {
	var problem Outcome
	switch tokens := reply.Usage.ThinkingTokens(); {
	case !reply.ok():
		problem = reply.requestFailure()
	case reply.StopReason == "refusal":
		problem = inconclusive(ReasonRefused, "the model declined the probe prompt", reply.metrics())
	case !reply.SawStop:
		problem = fail(ReasonStreamCut, "the stream ended without its closing event", reply.metrics())
	case tokens < 0:
		problem = inconclusive(ReasonThinkingUnreported, "the upstream does not report thinking tokens", reply.metrics())
	default:
		return tokens, nil
	}
	return 0, &problem
}

// dropReplyText removes the text of the reply from the request sent last. A
// long reply is about a megabyte of stream events, and the verdict rests on
// the usage events alone.
func dropReplyText(trace *Trace) {
	if len(trace.Requests) == 0 {
		return
	}
	last := &trace.Requests[len(trace.Requests)-1]
	kept := make([]string, 0, 32)
	dropped := false
	for line := range strings.SplitSeq(string(last.ResponseBody), "\n") {
		isDelta := strings.Contains(line, "content_block_delta")
		// The blank line that ends a dropped event goes with it.
		if !isDelta && !(dropped && strings.TrimSpace(line) == "") {
			kept = append(kept, line)
		}
		dropped = isDelta
	}
	last.ResponseBody = strings.Join(kept, "\n")
}
