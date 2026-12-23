package probe

import (
	"bytes"
	"encoding/json"
	"strings"
	"time"
)

// write marks where one read of the response body ended and when it arrived.
type write struct {
	end int
	at  time.Time
}

// streamEvent is one data line of a Claude stream.
type streamEvent struct {
	Type    string `json:"type"`
	Index   *int   `json:"index"`
	Message *struct {
		Model string `json:"model"`
		Usage *Usage `json:"usage"`
	} `json:"message"`
	ContentBlock *struct {
		Type string `json:"type"`
		Data string `json:"data"`
	} `json:"content_block"`
	Delta *struct {
		Type       string  `json:"type"`
		Text       string  `json:"text"`
		Thinking   string  `json:"thinking"`
		Signature  string  `json:"signature"`
		StopReason *string `json:"stop_reason"`
	} `json:"delta"`
	Usage *Usage `json:"usage"`
	Error *struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

// parseStream reads a recorded Claude stream. writes gives the time each part
// of body arrived, which dates every event: the first content, the first
// visible text and the longest pause between two pieces of visible text.
func parseStream(body []byte, writes []write, started time.Time) Reply {
	reply := Reply{}
	blocks := map[int]map[string]any{}
	maxIndex := -1
	var text strings.Builder
	var lastTextAt time.Time
	writeIdx := 0
	offset := 0
	for line := range bytes.SplitSeq(body, []byte{'\n'}) {
		lineEnd := offset + len(line)
		offset = lineEnd + 1
		payload, isData := bytes.CutPrefix(bytes.TrimSpace(line), []byte("data:"))
		payload = bytes.TrimSpace(payload)
		if !isData || len(payload) == 0 || payload[0] != '{' {
			continue
		}
		for writeIdx < len(writes)-1 && writes[writeIdx].end < lineEnd {
			writeIdx++
		}
		at := started
		if len(writes) > 0 {
			at = writes[writeIdx].at
		}

		var event streamEvent
		if err := json.Unmarshal(payload, &event); err != nil {
			continue
		}

		isContent, isText := false, false
		switch event.Type {
		case "message_start":
			if event.Message != nil {
				reply.Model = event.Message.Model
				if event.Message.Usage != nil {
					reply.Usage = *event.Message.Usage
				}
			}
		case "content_block_start":
			if event.Index != nil && event.ContentBlock != nil {
				blocks[*event.Index] = map[string]any{"type": event.ContentBlock.Type}
				maxIndex = max(maxIndex, *event.Index)
				if event.ContentBlock.Type == "redacted_thinking" {
					blocks[*event.Index]["data"] = event.ContentBlock.Data
				}
			}
		case "content_block_delta":
			if event.Index == nil || event.Delta == nil {
				continue
			}
			block := blocks[*event.Index]
			if block == nil {
				continue
			}
			switch event.Delta.Type {
			case "text_delta":
				previous, _ := block["text"].(string)
				block["text"] = previous + event.Delta.Text
				text.WriteString(event.Delta.Text)
				isContent, isText = event.Delta.Text != "", event.Delta.Text != ""
			case "thinking_delta":
				previous, _ := block["thinking"].(string)
				block["thinking"] = previous + event.Delta.Thinking
				isContent = event.Delta.Thinking != ""
			case "signature_delta":
				block["signature"] = event.Delta.Signature
			}
		case "message_delta":
			if event.Delta != nil && event.Delta.StopReason != nil {
				reply.StopReason = *event.Delta.StopReason
			}
			if event.Usage != nil {
				reply.Usage.OutputTokens = event.Usage.OutputTokens
				reply.Usage.OutputTokensDetails = event.Usage.OutputTokensDetails
				reply.Usage.InputTokens = max(reply.Usage.InputTokens, event.Usage.InputTokens)
				reply.Usage.CacheReadInputTokens = max(reply.Usage.CacheReadInputTokens, event.Usage.CacheReadInputTokens)
				reply.Usage.CacheCreationInputTokens = max(reply.Usage.CacheCreationInputTokens, event.Usage.CacheCreationInputTokens)
			}
		case "message_stop":
			reply.SawStop = true
		case "error":
			// An error event inside a 200 stream: the upstream gave up after
			// it had started to answer.
			if event.Error != nil && reply.ErrMessage == "" {
				reply.ErrMessage = strings.TrimSpace(event.Error.Type + ": " + event.Error.Message)
			}
		}

		if !isContent {
			continue
		}
		sinceStart := at.Sub(started).Milliseconds()
		if reply.FirstTokenMs == 0 {
			reply.FirstTokenMs = max(sinceStart, 1)
		}
		if !isText {
			continue
		}
		if reply.FirstTextMs == 0 {
			reply.FirstTextMs = max(sinceStart, 1)
		} else {
			reply.MaxGapMs = max(reply.MaxGapMs, at.Sub(lastTextAt).Milliseconds())
		}
		lastTextAt = at
	}
	for i := range maxIndex + 1 {
		if block := blocks[i]; block != nil {
			reply.Content = append(reply.Content, block)
		}
	}
	reply.Text = text.String()
	return reply
}

// truncate collapses whitespace and cuts text to limit runes.
func truncate(text string, limit int) string {
	text = strings.Join(strings.Fields(text), " ")
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit]) + "..."
}

// Family returns the Claude model family of a model name, such as
// "claude-sonnet-4-6" for "us.anthropic.claude-sonnet-4-6-v1:0", so a request
// for one model can be compared with the model the upstream says it ran. It is
// empty for a name that is not a Claude model.
func Family(modelName string) string {
	name := strings.ToLower(strings.TrimSpace(modelName))
	idx := strings.Index(name, "claude-")
	if idx < 0 {
		return ""
	}
	name = strings.TrimSuffix(name[idx:], "-thinking")
	parts := strings.Split(name, "-")
	family := []string{parts[0]}
	for _, part := range parts[1:] {
		// A date or a Bedrock revision ("v1", "v1:0") ends the name.
		if len(part) >= 6 && strings.Trim(part, "0123456789") == "" {
			break
		}
		if len(part) >= 2 && part[0] == 'v' && part[1] >= '0' && part[1] <= '9' {
			break
		}
		family = append(family, strings.Split(part, "@")[0])
	}
	return strings.Join(family, "-")
}

// thinkingFor returns the thinking parameters that make a Claude model return
// a signed thinking block, and false for models without thinking.
func thinkingFor(modelName string) (*Thinking, map[string]any, bool) {
	family := Family(modelName)
	adaptive := []string{
		"claude-opus-5", "claude-sonnet-5", "claude-haiku-5", "claude-fable-5", "claude-mythos-5",
		"claude-opus-4-6", "claude-opus-4-7", "claude-opus-4-8", "claude-sonnet-4-6",
	}
	for _, prefix := range adaptive {
		if strings.HasPrefix(family, prefix) {
			return &Thinking{Type: "adaptive", Display: "summarized"}, map[string]any{"effort": "high"}, true
		}
	}
	for _, prefix := range []string{"claude-3-7-sonnet", "claude-sonnet-4", "claude-opus-4", "claude-haiku-4"} {
		if strings.HasPrefix(family, prefix) {
			return &Thinking{Type: "enabled", BudgetTokens: 1024}, nil, true
		}
	}
	return nil, nil, false
}

// LivenessModel picks the model a channel's liveness probe uses: a Haiku when
// the channel has one, else a Sonnet, else its first model. names are the
// upstream model names in configuration order; the result is an index, or -1
// when names is empty.
func LivenessModel(names []string) int {
	for _, tier := range []string{"claude-haiku", "claude-sonnet"} {
		for i, name := range names {
			if strings.HasPrefix(Family(name), tier) {
				return i
			}
		}
	}
	if len(names) == 0 {
		return -1
	}
	return 0
}
