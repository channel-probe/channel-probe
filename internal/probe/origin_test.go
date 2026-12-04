package probe

import (
	"context"
	"net/http"
	"testing"
	"time"
)

func TestOriginReadsTheShapeOfAMessageID(t *testing.T) {
	for id, want := range map[string]string{
		"":                             "",
		"msg_01XFDUDYJgAACzvnptvVoYEL": OriginAnthropic,
		"msg_013Zva2CMHLNnXjNJJKqJ2EF": OriginAnthropic,
		"msg_bdrk_01ABCdefGHIjkl":      OriginBedrock,
		"msg_bdrk_abcdefghijklmnop234": OriginBedrock,
		"msg_vrtx_01ABCdefGHIjkl":      OriginVertex,
		// Not base58 after "msg_01", or no "msg_01" at all: rewritten.
		"msg_01abc0OIl":        OriginOther,
		"msg_fake":             OriginOther,
		"chatcmpl-9f2c1e7a4b3": OriginOther,
	} {
		if got := Origin(id); got != want {
			t.Errorf("Origin(%q) = %q, want %q", id, got, want)
		}
	}
}

func TestARunTakesTheOriginItsRequestsShare(t *testing.T) {
	run := func(ids []string, status int) *Trace {
		upstream, server := newFakeUpstream(t)
		upstream.messageIDs = ids
		upstream.status = status
		trace := &Trace{}
		send := NewSender(server.Client(), Endpoint{BaseURL: server.URL, APIKey: "sk-test-0123456789", AnthropicVersion: "2023-06-01"}, 10*time.Second, trace)
		Recall(context.Background(), send, trace, Target{Model: "claude-sonnet-4-6"}, "ABCD1234")
		return trace
	}

	same := run([]string{"msg_bdrk_01ABCdefGHIjkl"}, 0)
	if len(same.Requests) < 2 || len(same.Origins) != len(same.Requests) || same.Origin() != OriginBedrock {
		t.Errorf("one origin: %d requests, origins %v, run origin %q", len(same.Requests), same.Origins, same.Origin())
	}
	// The second turn comes from another platform than the first.
	if mixed := run([]string{"msg_bdrk_01ABCdefGHIjkl", "msg_01XFDUDYJgAACzvnptvVoYEL"}, 0); mixed.Origin() != OriginMixed {
		t.Errorf("two origins in one run: origins %v, run origin %q", mixed.Origins, mixed.Origin())
	}
	// A request that was not answered shows no origin.
	if failed := run([]string{"msg_bdrk_01ABCdefGHIjkl"}, http.StatusInternalServerError); len(failed.Requests) != 1 || failed.Origin() != "" {
		t.Errorf("a failed request: %d requests, run origin %q", len(failed.Requests), failed.Origin())
	}
}
