package alert

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/channel-probe/channel-probe/internal/probe"
	"github.com/channel-probe/channel-probe/internal/scheduler"
	"github.com/channel-probe/channel-probe/internal/store"
)

func finding(channel string, kind string, reason string, failures int) scheduler.Finding {
	return scheduler.Finding{
		ChannelID:   channel,
		ChannelName: "Channel " + channel,
		Model:       "claude-sonnet-4-6",
		State:       store.State{Kind: kind, Reason: reason, ConsecutiveFailures: failures, Detail: "status 500: down"},
	}
}

func TestRenderSaysWhichOriginChanged(t *testing.T) {
	changed := finding("a", "stream", "", 0)
	changed.NewOrigin = probe.OriginAnthropic
	changed.KnownOrigins = []string{probe.OriginBedrock, probe.OriginVertex}
	findings := []scheduler.Finding{changed, finding("b", "stream", probe.ReasonSlowFirstToken, 3)}

	zh := Render("zh", findings)
	for _, want := range []string{"渠道探针发现 2 项异常", "Channel a（a）/ claude-sonnet-4-6：模型来源变了，之前是 AWS Bedrock、Google Vertex，这次是 Anthropic 官方。", "Channel b（b）", "首字过慢"} {
		if !strings.Contains(zh, want) {
			t.Errorf("the Chinese alert lacks %q:\n%s", want, zh)
		}
	}
	// The line of an origin change says nothing about failures.
	if line := strings.Split(zh, "\n")[1]; strings.Contains(line, "连续失败") || strings.Contains(line, "status 500") {
		t.Errorf("the origin line reads like a failure: %s", line)
	}
	en := Render("en", findings)
	if want := "- Channel a (a) / claude-sonnet-4-6: the origin changed, it was AWS Bedrock, Google Vertex and is now Anthropic API."; !strings.Contains(en, want) {
		t.Errorf("the English alert lacks %q:\n%s", want, en)
	}
	// An origin without a name prints as its code.
	changed.NewOrigin = "new_origin"
	if got := Render("en", []scheduler.Finding{changed}); !strings.Contains(got, "is now new_origin.") {
		t.Errorf("an unknown origin:\n%s", got)
	}
}

func TestRenderNamesKindsAndReasons(t *testing.T) {
	findings := []scheduler.Finding{
		finding("a", "stream", probe.ReasonSlowFirstToken, 3),
		finding("b", "authenticity", probe.ReasonModelMismatch, 1),
	}
	zh := Render("zh", findings)
	for _, want := range []string{"渠道探针发现 2 项异常", "Channel a（a）", "claude-sonnet-4-6", "流式", "首字过慢", "连续失败 3 次", "模型真伪", "上游自报的模型与请求不符", "status 500: down"} {
		if !strings.Contains(zh, want) {
			t.Errorf("the Chinese alert lacks %q:\n%s", want, zh)
		}
	}
	en := Render("en", findings)
	for _, want := range []string{"2 new findings", "Channel a (a)", "stream", "the first text was slow", "3 failures in a row", "the upstream reports another model"} {
		if !strings.Contains(en, want) {
			t.Errorf("the English alert lacks %q:\n%s", want, en)
		}
	}
	// An unknown language falls back to Chinese; an unknown code prints as is.
	if got := Render("fr", []scheduler.Finding{finding("a", "new_kind", "new_reason", 1)}); !strings.Contains(got, "渠道探针发现") || !strings.Contains(got, "new_kind") || !strings.Contains(got, "new_reason") {
		t.Errorf("fallbacks:\n%s", got)
	}

	many := make([]scheduler.Finding, 0, 25)
	for i := range 25 {
		many = append(many, finding(fmt.Sprintf("c%02d", i), "liveness", probe.ReasonRequestFailed, 2))
	}
	long := Render("zh", many)
	if listed := strings.Count(long, "· "); listed != maxLines {
		t.Errorf("a long alert lists %d findings, want %d", listed, maxLines)
	}
	if !strings.Contains(long, "另有 5 项") || strings.Contains(long, "c20") {
		t.Errorf("a long alert sums up the rest:\n%s", long)
	}
}

func TestDingtalkSignsAndReportsRejections(t *testing.T) {
	var query string
	var body map[string]any
	answer := `{"errcode":0,"errmsg":"ok"}`
	robot := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.RawQuery
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		fmt.Fprint(w, answer)
	}))
	defer robot.Close()

	at := time.UnixMilli(1_800_000_000_123)
	robotURL := robot.URL + "/robot/send?access_token=tok"
	sender := &Dingtalk{WebhookURL: robotURL, Secret: "SECabc", Language: "zh", now: func() time.Time { return at }}
	findings := []scheduler.Finding{finding("a", "liveness", probe.ReasonRequestFailed, 2)}
	if err := sender.Send(context.Background(), findings); err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, []byte("SECabc"))
	mac.Write([]byte("1800000000123\nSECabc"))
	wantSign := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	request, _ := http.NewRequest(http.MethodGet, "http://x/?"+query, nil)
	values := request.URL.Query()
	if values.Get("access_token") != "tok" || values.Get("timestamp") != "1800000000123" || values.Get("sign") != wantSign {
		t.Errorf("signed query: %s", query)
	}
	text, _ := body["text"].(map[string]any)
	if body["msgtype"] != "text" || !strings.Contains(fmt.Sprint(text["content"]), "渠道探针发现 1 项异常") {
		t.Errorf("message: %+v", body)
	}

	// Without a secret the URL is used as written.
	query = ""
	if err := (&Dingtalk{WebhookURL: robotURL}).Send(context.Background(), findings); err != nil || query != "access_token=tok" {
		t.Errorf("unsigned: query %q, %v", query, err)
	}
	// DingTalk answers 200 with an error code when it rejects a message.
	answer = `{"errcode":310000,"errmsg":"keywords not in content"}`
	if err := sender.Send(context.Background(), findings); err == nil || !strings.Contains(err.Error(), "310000") {
		t.Errorf("a rejection must be reported, got %v", err)
	}
	// Nothing to send, or nowhere to send it, is not an error.
	if err := sender.Send(context.Background(), nil); err != nil {
		t.Errorf("no findings: %v", err)
	}
	if err := (&Dingtalk{}).Send(context.Background(), findings); err != nil {
		t.Errorf("no webhook: %v", err)
	}
	// A failed request must not print the robot token.
	robot.Close()
	err := sender.Send(context.Background(), findings)
	if err == nil || strings.Contains(err.Error(), "access_token=tok") {
		t.Errorf("a failed request must be reported without the token, got %v", err)
	}
}
