// Package alert sends probe findings to a DingTalk group robot.
package alert

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/channel-probe/channel-probe/internal/config"
	"github.com/channel-probe/channel-probe/internal/probe"
	"github.com/channel-probe/channel-probe/internal/scheduler"
)

// maxLines is how many findings one alert lists before it sums up the rest.
const maxLines = 20

var kindNames = map[string]map[string]string{
	"zh": {
		config.KindLiveness:     "连通",
		config.KindStream:       "流式",
		config.KindAuthenticity: "模型真伪",
		config.KindRecall:       "多轮记忆",
		config.KindCache:        "提示词缓存",
	},
	"en": {
		config.KindLiveness:     "liveness",
		config.KindStream:       "stream",
		config.KindAuthenticity: "authenticity",
		config.KindRecall:       "recall",
		config.KindCache:        "prompt cache",
	},
}

var reasonNames = map[string]map[string]string{
	"zh": {
		probe.ReasonRequestFailed:    "请求失败",
		probe.ReasonRateLimited:      "上游限流",
		probe.ReasonEmptyReply:       "返回 200 但没有正文",
		probe.ReasonStreamCut:        "流中途断开",
		probe.ReasonSlowFirstToken:   "首字过慢",
		probe.ReasonStreamStalled:    "输出中途停顿过长",
		probe.ReasonModelMismatch:    "上游自报的模型与请求不符",
		probe.ReasonInputInflated:    "输入 token 数变多，请求可能被加了内容",
		probe.ReasonWrongAnswer:      "推理题答错",
		probe.ReasonForgedAccepted:   "上游接受了伪造的思考签名",
		probe.ReasonValidRejected:    "上游拒绝了自己签发的思考签名",
		probe.ReasonContextLost:      "多轮对话丢了前文",
		probe.ReasonContextTruncated: "多轮对话的上下文被截断",
		probe.ReasonCacheNotWritten:  "提示词缓存没有写入",
		probe.ReasonCacheNotRead:     "提示词缓存没有命中",
	},
	"en": {
		probe.ReasonRequestFailed:    "the request failed",
		probe.ReasonRateLimited:      "the upstream is out of capacity",
		probe.ReasonEmptyReply:       "status 200 without text",
		probe.ReasonStreamCut:        "the stream was cut",
		probe.ReasonSlowFirstToken:   "the first text was slow",
		probe.ReasonStreamStalled:    "the stream stalled",
		probe.ReasonModelMismatch:    "the upstream reports another model",
		probe.ReasonInputInflated:    "the input token count grew; content may be added to the request",
		probe.ReasonWrongAnswer:      "the reasoning question was answered wrongly",
		probe.ReasonForgedAccepted:   "a forged thinking signature was accepted",
		probe.ReasonValidRejected:    "the upstream rejected its own thinking signature",
		probe.ReasonContextLost:      "earlier turns of the conversation were lost",
		probe.ReasonContextTruncated: "the conversation context was truncated",
		probe.ReasonCacheNotWritten:  "the prompt cache was not written",
		probe.ReasonCacheNotRead:     "the prompt cache was not read",
	},
}

var originNames = map[string]map[string]string{
	"zh": {
		probe.OriginAnthropic: "Anthropic 官方",
		probe.OriginBedrock:   "AWS Bedrock",
		probe.OriginVertex:    "Google Vertex",
		probe.OriginOther:     "无法识别（消息 ID 被改写）",
		probe.OriginMixed:     "同一次探测内多种来源",
	},
	"en": {
		probe.OriginAnthropic: "Anthropic API",
		probe.OriginBedrock:   "AWS Bedrock",
		probe.OriginVertex:    "Google Vertex",
		probe.OriginOther:     "unknown (the message id is rewritten)",
		probe.OriginMixed:     "several origins within one run",
	},
}

// originList names origins in a language, joined for one line of an alert.
func originList(lang string, origins []string) string {
	names := make([]string, 0, len(origins))
	for _, origin := range origins {
		names = append(names, name(originNames, lang, origin))
	}
	separator := ", "
	if lang == "zh" {
		separator = "、"
	}
	return strings.Join(names, separator)
}

// name returns the text of a code in a language, or the code itself.
func name(table map[string]map[string]string, lang string, code string) string {
	if text := table[lang][code]; text != "" {
		return text
	}
	return code
}

// Render writes the text of one alert for findings, in "zh" or "en".
func Render(lang string, findings []scheduler.Finding) string {
	if lang != "en" {
		lang = "zh"
	}
	var text strings.Builder
	if lang == "zh" {
		fmt.Fprintf(&text, "渠道探针发现 %d 项异常\n", len(findings))
	} else {
		fmt.Fprintf(&text, "Channel probe: %d new findings\n", len(findings))
	}
	for i, finding := range findings {
		if i == maxLines {
			if lang == "zh" {
				fmt.Fprintf(&text, "……另有 %d 项，见探针看板\n", len(findings)-i)
			} else {
				fmt.Fprintf(&text, "...and %d more, see the probe board\n", len(findings)-i)
			}
			break
		}
		state := finding.State
		if finding.NewOrigin != "" {
			if lang == "zh" {
				fmt.Fprintf(&text, "· %s（%s）/ %s：模型来源变了，之前是 %s，这次是 %s。\n",
					finding.ChannelName, finding.ChannelID, finding.Model,
					originList(lang, finding.KnownOrigins), name(originNames, lang, finding.NewOrigin))
			} else {
				fmt.Fprintf(&text, "- %s (%s) / %s: the origin changed, it was %s and is now %s.\n",
					finding.ChannelName, finding.ChannelID, finding.Model,
					originList(lang, finding.KnownOrigins), name(originNames, lang, finding.NewOrigin))
			}
			continue
		}
		if lang == "zh" {
			fmt.Fprintf(&text, "· %s（%s）/ %s / %s：%s，连续失败 %d 次。%s\n",
				finding.ChannelName, finding.ChannelID, finding.Model, name(kindNames, lang, state.Kind),
				name(reasonNames, lang, state.Reason), state.ConsecutiveFailures, state.Detail)
		} else {
			fmt.Fprintf(&text, "- %s (%s) / %s / %s: %s, %d failures in a row. %s\n",
				finding.ChannelName, finding.ChannelID, finding.Model, name(kindNames, lang, state.Kind),
				name(reasonNames, lang, state.Reason), state.ConsecutiveFailures, state.Detail)
		}
	}
	return text.String()
}

// Dingtalk sends alerts to a DingTalk group robot. Secret is the signing
// secret of the robot; it is empty for a robot secured by keyword or IP.
type Dingtalk struct {
	WebhookURL string
	Secret     string
	Language   string
	Client     *http.Client
	now        func() time.Time
}

// Send posts one text message with all findings.
func (d *Dingtalk) Send(ctx context.Context, findings []scheduler.Finding) error {
	if d.WebhookURL == "" || len(findings) == 0 {
		return nil
	}
	target := d.WebhookURL
	if d.Secret != "" {
		now := time.Now
		if d.now != nil {
			now = d.now
		}
		timestamp := strconv.FormatInt(now().UnixMilli(), 10)
		mac := hmac.New(sha256.New, []byte(d.Secret))
		mac.Write([]byte(timestamp + "\n" + d.Secret))
		separator := "?"
		if strings.Contains(target, "?") {
			separator = "&"
		}
		target += separator + "timestamp=" + timestamp + "&sign=" + url.QueryEscape(base64.StdEncoding.EncodeToString(mac.Sum(nil)))
	}
	body, err := json.Marshal(map[string]any{
		"msgtype": "text",
		"text":    map[string]string{"content": Render(d.Language, findings)},
	})
	if err != nil {
		return err
	}
	sendCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(sendCtx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	client := d.Client
	if client == nil {
		client = http.DefaultClient
	}
	response, err := client.Do(request)
	if err != nil {
		// The URL carries the robot token; keep it out of the log.
		return fmt.Errorf("the DingTalk request failed: %s", strings.ReplaceAll(err.Error(), target, "<webhook>"))
	}
	defer response.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
	var result struct {
		ErrCode int    `json:"errcode"`
		ErrMsg  string `json:"errmsg"`
	}
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("DingTalk answered status %d", response.StatusCode)
	}
	if json.Unmarshal(raw, &result) == nil && result.ErrCode != 0 {
		return fmt.Errorf("DingTalk rejected the message: %d %s", result.ErrCode, result.ErrMsg)
	}
	return nil
}
