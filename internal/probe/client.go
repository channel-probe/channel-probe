package probe

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

// Endpoint is where a probe sends its requests: an Anthropic Messages API
// endpoint and the key to use on it.
type Endpoint struct {
	// BaseURL is the endpoint without the /v1/messages path.
	BaseURL string
	APIKey  string
	// Auth says how the key is sent: "bearer", or anything else for x-api-key.
	Auth             string
	AnthropicVersion string
	Headers          map[string]string
}

// Send sends one request and returns what came back.
type Send func(ctx context.Context, target Target, request ClaudeRequest) Reply

// maxResponseBytes bounds how much of a response a probe keeps. The longest
// probe reply is a few thousand tokens, far below it.
const maxResponseBytes = 4 << 20

// NewID returns a random id with the given prefix, such as "r_3f9c...".
func NewID(prefix string) string {
	raw := make([]byte, 12)
	_, _ = rand.Read(raw)
	return prefix + hex.EncodeToString(raw)
}

// NewSender returns the sender of one probe run against endpoint. Every
// request it sends gets its own request id and is added to trace with the
// body sent and the stream that came back. stepLimit bounds one request.
func NewSender(client *http.Client, endpoint Endpoint, stepLimit time.Duration, trace *Trace) Send {
	return func(ctx context.Context, target Target, request ClaudeRequest) (reply Reply) {
		stepCtx, cancel := context.WithTimeout(ctx, stepLimit)
		defer cancel()
		request.Model = target.Model
		request.Stream = true
		kept := Request{Step: len(trace.Requests) + 1, RequestID: NewID("q_")}
		defer func() {
			kept.StatusCode = reply.StatusCode
			kept.Metrics = reply.metrics()
			trace.Requests = append(trace.Requests, kept)
		}()
		// failed records a request that did not get an answer to judge.
		failed := func(status int, message string) Reply {
			masked := maskSecret(message, endpoint.APIKey)
			kept.ErrorMessage = truncate(masked, 1000)
			return Reply{StatusCode: status, ErrMessage: truncate(masked, 300)}
		}

		body, err := json.Marshal(request)
		if err != nil {
			return failed(0, err.Error())
		}
		kept.RequestBody = string(body)
		httpRequest, err := http.NewRequestWithContext(stepCtx, http.MethodPost, endpoint.BaseURL+"/v1/messages", bytes.NewReader(body))
		if err != nil {
			return failed(0, err.Error())
		}
		httpRequest.Header.Set("Content-Type", "application/json")
		httpRequest.Header.Set("Accept", "text/event-stream")
		httpRequest.Header.Set("anthropic-version", endpoint.AnthropicVersion)
		httpRequest.Header.Set("User-Agent", "channel-probe/1")
		if endpoint.Auth == "bearer" {
			httpRequest.Header.Set("Authorization", "Bearer "+endpoint.APIKey)
		} else {
			httpRequest.Header.Set("x-api-key", endpoint.APIKey)
		}
		for name, value := range endpoint.Headers {
			httpRequest.Header.Set(name, value)
		}

		started := time.Now()
		response, err := client.Do(httpRequest)
		if err != nil {
			reply = failed(0, err.Error())
			reply.TotalMs = time.Since(started).Milliseconds()
			return reply
		}
		defer response.Body.Close()
		kept.UpstreamRequestID = upstreamRequestID(response.Header)

		raw, writes, readErr := readTimed(response.Body)
		total := time.Since(started).Milliseconds()
		kept.ResponseBody = maskSecret(string(raw), endpoint.APIKey)
		if response.StatusCode != http.StatusOK {
			reply = failed(response.StatusCode, errorMessage(raw))
			reply.TotalMs = total
			return reply
		}
		reply = parseStream(raw, writes, started)
		if origin := Origin(reply.MessageID); origin != "" {
			trace.Origins = append(trace.Origins, origin)
		}
		reply.TotalMs = total
		reply.StatusCode = http.StatusOK
		switch {
		case reply.ErrMessage != "":
			// The upstream answered 200 and then reported an error in the
			// stream; the request failed for the customer all the same.
			message := reply.ErrMessage
			status := http.StatusBadGateway
			if strings.Contains(strings.ToLower(message), "overloaded") {
				status = 529
			}
			metrics := reply
			reply = failed(status, message)
			reply.TotalMs, reply.FirstTokenMs, reply.FirstTextMs = total, metrics.FirstTokenMs, metrics.FirstTextMs
		case readErr != nil && !reply.SawStop:
			// The body ended early. What arrived is still judged, so a cut
			// stream reads as a cut stream and not as a failed request.
			kept.ErrorMessage = truncate(maskSecret(readErr.Error(), endpoint.APIKey), 1000)
		}
		return reply
	}
}

// readTimed reads body to its end and notes when each part arrived.
func readTimed(body io.Reader) ([]byte, []write, error) {
	var raw []byte
	var writes []write
	buffer := make([]byte, 8192)
	for {
		n, err := body.Read(buffer)
		if n > 0 {
			raw = append(raw, buffer[:n]...)
			writes = append(writes, write{end: len(raw), at: time.Now()})
		}
		if errors.Is(err, io.EOF) {
			return raw, writes, nil
		}
		if err != nil {
			return raw, writes, err
		}
		if len(raw) > maxResponseBytes {
			return raw, writes, errors.New("the response is larger than the probe keeps")
		}
	}
}

// errorMessage reads the message of an API error body, or returns the body
// itself when it is not the JSON an Anthropic endpoint or a gateway sends.
func errorMessage(raw []byte) string {
	var parsed struct {
		Error   json.RawMessage `json:"error"`
		Message string          `json:"message"`
	}
	if json.Unmarshal(raw, &parsed) == nil {
		var detail struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		}
		if json.Unmarshal(parsed.Error, &detail) == nil && detail.Message != "" {
			return strings.TrimSpace(detail.Type + ": " + detail.Message)
		}
		var text string
		if json.Unmarshal(parsed.Error, &text) == nil && text != "" {
			return text
		}
		if parsed.Message != "" {
			return parsed.Message
		}
	}
	return string(raw)
}

// upstreamRequestID is the id the endpoint gave the request, under the header
// name Anthropic or a common gateway uses.
func upstreamRequestID(header http.Header) string {
	for _, name := range []string{"request-id", "x-request-id", "x-amzn-requestid", "x-oneapi-request-id", "x-new-api-request-id"} {
		if value := header.Get(name); value != "" {
			return truncate(value, 128)
		}
	}
	return ""
}

// maskSecret removes the endpoint key from text an administrator will read. A
// gateway can echo the key back in an error.
func maskSecret(text string, secret string) string {
	if len(secret) < 8 {
		return text
	}
	return strings.ReplaceAll(text, secret, "***")
}
