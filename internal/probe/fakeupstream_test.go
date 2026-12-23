package probe

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeUpstream is a Claude endpoint that answers the probe prompts the way a
// healthy upstream does, with one switch per fault a probe must find.
type fakeUpstream struct {
	mu sync.Mutex
	// requests are the bodies received, in order.
	requests []map[string]any
	headers  []http.Header

	servedModel      string
	extraInputTokens int
	acceptForged     bool
	dropEarlyTurns   bool
	noCacheWrite     bool
	noCacheRead      bool
	cutStream        bool
	status           int
	statusOnReplay   int
	stopReason       string
	wrongAnswer      bool
	emptyReply       bool
	errorInStream    string
	firstTextDelay   time.Duration
	midGap           time.Duration
	cacheSeen        map[string]bool
	// thinkingTokens are what the replies report, in order; a request past
	// the end, or a negative number, reports none.
	thinkingTokens []int
}

const fakeSignature = "c2lnbmF0dXJlLW9mLXRoZS1mYWtlLXVwc3RyZWFtWFlaVw=="

func newFakeUpstream(t *testing.T) (*fakeUpstream, *httptest.Server) {
	t.Helper()
	upstream := &fakeUpstream{cacheSeen: map[string]bool{}}
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	return upstream, server
}

func (u *fakeUpstream) count() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.requests)
}

func apiError(w http.ResponseWriter, status int, kind string, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"type": "error", "error": map[string]string{"type": kind, "message": message}})
}

func (u *fakeUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	u.mu.Lock()
	u.requests = append(u.requests, body)
	u.headers = append(u.headers, r.Header.Clone())
	u.mu.Unlock()

	if r.URL.Path != "/v1/messages" {
		apiError(w, http.StatusNotFound, "not_found_error", "no such path")
		return
	}
	w.Header().Set("request-id", fmt.Sprintf("req_fake_%d", u.count()))
	messages, _ := body["messages"].([]any)
	// A replay carries the assistant turn of the first answer back.
	isReplay, forged := false, false
	for _, message := range messages {
		entry, _ := message.(map[string]any)
		blocks, _ := entry["content"].([]any)
		if entry["role"] != "assistant" || blocks == nil {
			continue
		}
		isReplay = true
		for _, block := range blocks {
			content, _ := block.(map[string]any)
			if content["type"] == "thinking" && content["signature"] != fakeSignature {
				forged = true
			}
		}
	}
	if isReplay && u.statusOnReplay != 0 {
		apiError(w, u.statusOnReplay, "rate_limit_error", "Too many requests")
		return
	}
	if forged && !u.acceptForged {
		apiError(w, http.StatusBadRequest, "invalid_request_error", "messages.1.content.0: Invalid `signature` in `thinking` block")
		return
	}
	if u.status != 0 {
		kind := "api_error"
		if u.status == http.StatusTooManyRequests {
			kind = "rate_limit_error"
		}
		apiError(w, u.status, kind, "the upstream failed")
		return
	}

	model, _ := body["model"].(string)
	if u.servedModel != "" {
		model = u.servedModel
	}
	last, _ := messages[len(messages)-1].(map[string]any)
	prompt, _ := last["content"].(string)

	// Input tokens follow the size of the request, like a real count.
	inputTokens := len(raw)/8 + u.extraInputTokens
	if u.dropEarlyTurns && len(messages) > 2 {
		inputTokens = 30
	}
	cacheWrite, cacheRead := 0, 0
	if system, ok := body["system"].([]any); ok && len(system) > 0 {
		block, _ := system[0].(map[string]any)
		text, _ := block["text"].(string)
		if block["cache_control"] != nil {
			u.mu.Lock()
			seen := u.cacheSeen[text]
			u.cacheSeen[text] = true
			u.mu.Unlock()
			switch {
			case seen && !u.noCacheRead:
				cacheRead = len(text) / 4
			case !seen && !u.noCacheWrite:
				cacheWrite = len(text) / 4
			}
			inputTokens = 20
		}
	}

	answer := "pong"
	switch {
	case strings.HasPrefix(prompt, "Count from 1 to 60"):
		parts := make([]string, 0, 60)
		for i := 1; i <= 60; i++ {
			parts = append(parts, fmt.Sprint(i))
		}
		answer = strings.Join(parts, "\n")
	case strings.HasPrefix(prompt, "Let a_1=1"):
		answer = "The primes are 2, 5, 7, 11, 13, 17, 19, 23, 29, 31.\nThe sum is 157"
		if u.wrongAnswer {
			answer = "The sum is 160"
		}
	case strings.HasPrefix(prompt, "Extend to a_31"):
		answer = "3"
	case strings.HasPrefix(prompt, "Remember this pickup code"):
		answer = "OK"
	case strings.HasPrefix(prompt, "What is the pickup code"):
		answer = "I do not have a pickup code."
		if !u.dropEarlyTurns {
			first, _ := messages[0].(map[string]any)
			text, _ := first["content"].(string)
			if idx := strings.Index(text, "PICKUP-"); idx >= 0 {
				answer = strings.TrimSuffix(strings.Fields(text[idx:])[0], ".")
			}
		}
	case strings.HasPrefix(prompt, "Name three everyday uses"):
		answer = "Holding paper. Marking a page. Resetting a device."
	case strings.HasPrefix(prompt, "How many service notes"):
		answer = "400"
	}
	if u.emptyReply {
		answer = ""
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	event := func(name string, data any) {
		encoded, _ := json.Marshal(data)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, encoded)
		if flusher != nil {
			flusher.Flush()
		}
	}
	event("message_start", map[string]any{"type": "message_start", "message": map[string]any{
		"id": "msg_fake", "model": model, "role": "assistant",
		"usage": map[string]int{"input_tokens": inputTokens, "output_tokens": 1, "cache_creation_input_tokens": cacheWrite, "cache_read_input_tokens": cacheRead},
	}})
	index := 0
	if body["thinking"] != nil {
		event("content_block_start", map[string]any{"type": "content_block_start", "index": index, "content_block": map[string]string{"type": "thinking", "thinking": ""}})
		event("content_block_delta", map[string]any{"type": "content_block_delta", "index": index, "delta": map[string]string{"type": "thinking_delta", "thinking": "Working through the sequence."}})
		event("content_block_delta", map[string]any{"type": "content_block_delta", "index": index, "delta": map[string]string{"type": "signature_delta", "signature": fakeSignature}})
		event("content_block_stop", map[string]any{"type": "content_block_stop", "index": index})
		index++
	}
	if u.errorInStream != "" {
		event("error", map[string]any{"type": "error", "error": map[string]string{"type": u.errorInStream, "message": "the upstream gave up"}})
		return
	}
	time.Sleep(u.firstTextDelay)
	event("content_block_start", map[string]any{"type": "content_block_start", "index": index, "content_block": map[string]string{"type": "text", "text": ""}})
	if answer != "" {
		half := len(answer) / 2
		event("content_block_delta", map[string]any{"type": "content_block_delta", "index": index, "delta": map[string]string{"type": "text_delta", "text": answer[:half]}})
		if u.cutStream {
			return
		}
		time.Sleep(u.midGap)
		event("content_block_delta", map[string]any{"type": "content_block_delta", "index": index, "delta": map[string]string{"type": "text_delta", "text": answer[half:]}})
	}
	event("content_block_stop", map[string]any{"type": "content_block_stop", "index": index})
	stopReason := "end_turn"
	if u.stopReason != "" {
		stopReason = u.stopReason
	}
	usage := map[string]any{"output_tokens": max(len(answer)/4, 1)}
	if n := u.count() - 1; n < len(u.thinkingTokens) && u.thinkingTokens[n] >= 0 {
		usage["output_tokens_details"] = map[string]int{"thinking_tokens": u.thinkingTokens[n]}
	}
	event("message_delta", map[string]any{"type": "message_delta", "delta": map[string]string{"stop_reason": stopReason}, "usage": usage})
	event("message_stop", map[string]string{"type": "message_stop"})
}
