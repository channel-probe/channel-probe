package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/channel-probe/channel-probe/internal/board"
	"github.com/channel-probe/channel-probe/internal/store"
)

type listed struct {
	Items []channelView `json:"items"`
}

func TestChannelsAreManagedOnTheBoard(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	extra := httptest.NewServer(&upstream{})
	t.Cleanup(extra.Close)

	if code, _ := f.call(t, http.MethodGet, "/api/channels", "", "", nil); code != http.StatusUnauthorized {
		t.Fatalf("without a token: status %d", code)
	}

	// The channels of the configuration file were stored at start.
	var got listed
	f.call(t, http.MethodGet, "/api/channels", "board-token", "", &got)
	if len(got.Items) != 3 || got.Items[0].ID != "aws-main" || got.Items[2].ID != "retired" || !got.Items[2].Disabled {
		t.Fatalf("seeded channels: %+v", got.Items)
	}
	first := got.Items[0]
	if !first.KeySet || first.KeyHint != "…3456" || first.KeyUnreadable || len(first.Models) != 2 || first.Models[1].Upstream != "us.anthropic.claude-haiku-4-5-v1:0" {
		t.Errorf("first channel: %+v", first)
	}

	// The key never leaves the service, neither in the list nor in the file.
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/channels", nil)
	request.Header.Set("Authorization", "Bearer board-token")
	f.handler.ServeHTTP(recorder, request)
	if strings.Contains(recorder.Body.String(), "sk-good-key") || strings.Contains(recorder.Body.String(), "sk-secret-key") {
		t.Fatal("the channel list holds a key")
	}
	raw, err := os.ReadFile(f.cfg.Database.Path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "sk-good-key") || strings.Contains(string(raw), "sk-secret-key") {
		t.Fatal("the database file holds a key in clear text")
	}

	// A new channel is checked like a channel of the file.
	for name, body := range map[string]string{
		"no key":    `{"id":"new","base_url":"http://x","models":[{"name":"m"}]}`,
		"bad id":    `{"id":"a b","base_url":"http://x","api_key":"k","models":[{"name":"m"}]}`,
		"bad url":   `{"id":"new","base_url":"x","api_key":"k","models":[{"name":"m"}]}`,
		"no models": `{"id":"new","base_url":"http://x","api_key":"k"}`,
		"twice":     `{"id":"new","base_url":"http://x","api_key":"k","models":[{"name":"m"},{"name":"m"}]}`,
		"not json":  `{`,
		// A name sent in another encoding (GBK here) is refused instead of
		// being stored as replacement characters.
		"not utf-8": "{\"id\":\"new\",\"name\":\"\xd6\xd0\xd7\xaa\",\"base_url\":\"http://x\",\"api_key\":\"sk-key-0123456789\",\"models\":[{\"name\":\"m\"}]}",
	} {
		if code, message := f.call(t, http.MethodPost, "/api/channels", "board-token", body, nil); code != http.StatusBadRequest || message == "" {
			t.Errorf("%s: status %d %q", name, code, message)
		}
	}
	if code, _ := f.call(t, http.MethodPost, "/api/channels", "board-token", `{"id":"aws-main","base_url":"http://x","api_key":"sk-key-0123456789","models":[{"name":"m"}]}`, nil); code != http.StatusConflict {
		t.Errorf("an id that exists: status %d", code)
	}

	// Testing a channel sends one request and stores nothing.
	var tested struct {
		OK         bool   `json:"ok"`
		Status     string `json:"status"`
		Reason     string `json:"reason"`
		Model      string `json:"model"`
		StatusCode int    `json:"status_code"`
	}
	body := fmt.Sprintf(`{"id":"relay-new","name":"Relay New","base_url":"%s/v1/messages","api_key":"sk-new-key-0123456789","auth":"bearer","headers":{"X-Tenant":"acme"},"models":[{"name":"claude-sonnet-4-6"},{"name":"claude-haiku-4-5","upstream":"claude-haiku-4-5-20251001"}]}`, extra.URL)
	if code, _ := f.call(t, http.MethodPost, "/api/channels/test", "board-token", body, &tested); code != http.StatusOK {
		t.Fatalf("test: status %d", code)
	}
	if !tested.OK || tested.Status != "pass" || tested.StatusCode != 200 || tested.Model != "claude-haiku-4-5-20251001" {
		t.Fatalf("test of a working channel: %+v", tested)
	}
	f.bad.failing = 500
	badURL := f.cfg.Channels[1].BaseURL
	f.call(t, http.MethodPost, "/api/channels/test", "board-token", fmt.Sprintf(`{"base_url":%q,"api_key":"sk-any-key-0123456789","id":"probe-me","models":[{"name":"claude-sonnet-4-6"}]}`, badURL), &tested)
	if tested.OK || tested.Status != "fail" || tested.Reason != "request_failed" || tested.StatusCode != 500 {
		t.Fatalf("test of a failing channel: %+v", tested)
	}
	// A stored channel is tested with its stored key when none is given.
	f.bad.failing = 0
	f.call(t, http.MethodPost, "/api/channels/test", "board-token", fmt.Sprintf(`{"id":"relay-b","base_url":%q,"models":[{"name":"claude-sonnet-4-6"}]}`, badURL), &tested)
	if !tested.OK {
		t.Fatalf("test with the stored key: %+v", tested)
	}
	f.call(t, http.MethodGet, "/api/channels", "board-token", "", &got)
	if len(got.Items) != 3 {
		t.Fatalf("a test must not store a channel: %d channels", len(got.Items))
	}
	if runs, _ := f.store.ListRuns(ctx, store.RunFilter{Limit: 200}); len(runs) != 0 {
		t.Fatalf("a test must not record a run: %d runs", len(runs))
	}

	// Create it; the next round probes it and the board shows it under the
	// model it shares with the other channels.
	var created channelView
	if code, message := f.call(t, http.MethodPost, "/api/channels", "board-token", body, &created); code != http.StatusOK {
		t.Fatalf("create: status %d %s", code, message)
	}
	if created.ID != "relay-new" || created.Name != "Relay New" || created.Auth != "bearer" || !created.Cache || created.KeyHint != "…6789" ||
		fmt.Sprint(created.HeaderNames) != "[X-Tenant]" || created.BaseURL != extra.URL || created.CreatedAt == 0 {
		t.Fatalf("created: %+v", created)
	}
	f.sched.Tick(ctx)
	var shown board.Board
	f.call(t, http.MethodGet, "/api/board", "board-token", "", &shown)
	sonnet := shown.Models[0]
	for _, model := range shown.Models {
		if model.Model == "claude-sonnet-4-6" {
			sonnet = model
		}
	}
	if sonnet.Channels != 3 || sonnet.Passed != 3 {
		t.Fatalf("the new channel joins its model on the board: %+v", sonnet)
	}

	// An update without a key keeps the stored key and headers; the id of
	// the path wins over one in the body.
	update := fmt.Sprintf(`{"id":"other","name":"Renamed","base_url":%q,"auth":"bearer","models":[{"name":"claude-sonnet-4-6"}],"cache":false,"disabled":true}`, extra.URL)
	var updated channelView
	if code, message := f.call(t, http.MethodPut, "/api/channels/relay-new", "board-token", update, &updated); code != http.StatusOK {
		t.Fatalf("update: status %d %s", code, message)
	}
	if updated.ID != "relay-new" || updated.Name != "Renamed" || !updated.Disabled || updated.Cache || len(updated.Models) != 1 ||
		updated.KeyHint != "…6789" || fmt.Sprint(updated.HeaderNames) != "[X-Tenant]" {
		t.Fatalf("updated: %+v", updated)
	}
	stored, err := f.store.GetChannel(ctx, "relay-new")
	if err != nil || stored.APIKey != "sk-new-key-0123456789" || stored.Headers["X-Tenant"] != "acme" {
		t.Fatalf("the stored key and headers must survive the update: %+v %v", stored.Channel, err)
	}
	// A new key and an empty header set replace the stored ones.
	f.call(t, http.MethodPut, "/api/channels/relay-new", "board-token", fmt.Sprintf(`{"base_url":%q,"api_key":"sk-rotated-key-99990000","headers":{},"models":[{"name":"claude-sonnet-4-6"}]}`, extra.URL), &updated)
	if updated.KeyHint != "…0000" || len(updated.HeaderNames) != 0 || updated.Disabled {
		t.Fatalf("rotated: %+v", updated)
	}
	if code, _ := f.call(t, http.MethodPut, "/api/channels/missing", "board-token", update, nil); code != http.StatusNotFound {
		t.Errorf("update of a missing channel: status %d", code)
	}

	// A disabled channel leaves the board; its results stay until it is
	// deleted, and deleting removes them.
	f.call(t, http.MethodPut, "/api/channels/relay-new", "board-token", update, &updated)
	f.call(t, http.MethodGet, "/api/board", "board-token", "", &shown)
	for _, model := range shown.Models {
		for _, row := range model.Rows {
			if row.ChannelID == "relay-new" {
				t.Fatal("a disabled channel must not show on the board")
			}
		}
	}
	if runs, _ := f.store.ListRuns(ctx, store.RunFilter{ChannelID: "relay-new", Limit: 200}); len(runs) == 0 {
		t.Fatal("disabling a channel must keep its results")
	}
	if code, _ := f.call(t, http.MethodDelete, "/api/channels/relay-new", "board-token", "", nil); code != http.StatusOK {
		t.Fatalf("delete: status %d", code)
	}
	if runs, _ := f.store.ListRuns(ctx, store.RunFilter{ChannelID: "relay-new", Limit: 200}); len(runs) != 0 {
		t.Fatalf("deleting a channel removes its runs: %d left", len(runs))
	}
	states, _ := f.store.States(ctx)
	for _, state := range states {
		if state.ChannelID == "relay-new" {
			t.Fatal("deleting a channel removes its states")
		}
	}
	if other, _ := f.store.ListRuns(ctx, store.RunFilter{ChannelID: "aws-main", Limit: 200}); len(other) == 0 {
		t.Fatal("deleting a channel must keep the results of the others")
	}
	if code, _ := f.call(t, http.MethodDelete, "/api/channels/relay-new", "board-token", "", nil); code != http.StatusNotFound {
		t.Errorf("deleting twice: status %d", code)
	}
}

func TestChannelKeysNeedTheSameEncryptionKey(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	path := f.cfg.Database.Path
	f.store.Close()

	// The key file beside the database opens the keys again.
	same, err := store.Open(path, "")
	if err != nil {
		t.Fatal(err)
	}
	channel, err := same.GetChannel(ctx, "aws-main")
	if err != nil || channel.KeyUnreadable || channel.APIKey != "sk-good-key-123456" {
		t.Fatalf("reopened with the key file: %+v %v", channel.Channel, err)
	}
	// The channels of the file are stored only once.
	if seeded, err := same.SeedChannels(ctx, f.cfg.Channels); err != nil || seeded != 0 {
		t.Fatalf("seeding again: %d %v", seeded, err)
	}
	same.Close()

	// With another key the channel is kept, without its key, and is not
	// probed until the key is entered again.
	other, err := store.Open(path, "another secret")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	channel, err = other.GetChannel(ctx, "aws-main")
	if err != nil || !channel.KeyUnreadable || channel.APIKey != "" || channel.BaseURL == "" {
		t.Fatalf("opened with another key: %+v %v", channel.Channel, err)
	}
	probed, err := other.ProbeChannels(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, ch := range probed {
		if !ch.Disabled {
			t.Fatalf("a channel without a readable key must not be probed: %s", ch.ID)
		}
	}
	channel.APIKey = "sk-entered-again-123456"
	if err := other.UpdateChannel(ctx, channel.Channel); err != nil {
		t.Fatal(err)
	}
	if again, _ := other.GetChannel(ctx, "aws-main"); again.KeyUnreadable || again.APIKey != "sk-entered-again-123456" {
		t.Fatalf("after the key was entered again: %+v", again.Channel)
	}
}
