package server

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/channel-probe/channel-probe/internal/config"
	"github.com/channel-probe/channel-probe/internal/probe"
	"github.com/channel-probe/channel-probe/internal/store"
)

// channelModel is one model of a channel in the API.
type channelModel struct {
	Name     string `json:"name"`
	Upstream string `json:"upstream"`
}

// channelView is a stored channel as the API returns it. The key is never
// returned: KeyHint shows its last characters so two keys can be told apart.
type channelView struct {
	ID               string         `json:"id"`
	Name             string         `json:"name"`
	BaseURL          string         `json:"base_url"`
	Auth             string         `json:"auth"`
	AnthropicVersion string         `json:"anthropic_version"`
	KeySet           bool           `json:"key_set"`
	KeyHint          string         `json:"key_hint"`
	KeyUnreadable    bool           `json:"key_unreadable"`
	HeaderNames      []string       `json:"header_names"`
	Models           []channelModel `json:"models"`
	Cache            bool           `json:"cache"`
	SignatureCheck   bool           `json:"signature_check"`
	Disabled         bool           `json:"disabled"`
	CreatedAt        int64          `json:"created_at"`
	UpdatedAt        int64          `json:"updated_at"`
}

// channelInput is a channel as the board page sends it. On an update an
// empty api_key keeps the stored key, and headers left out keep the stored
// headers; headers given, even empty, replace them.
type channelInput struct {
	ID               string             `json:"id"`
	Name             string             `json:"name"`
	BaseURL          string             `json:"base_url"`
	APIKey           string             `json:"api_key"`
	Auth             string             `json:"auth"`
	AnthropicVersion string             `json:"anthropic_version"`
	Headers          *map[string]string `json:"headers"`
	Models           []channelModel     `json:"models"`
	Cache            *bool              `json:"cache"`
	SignatureCheck   bool               `json:"signature_check"`
	Disabled         bool               `json:"disabled"`
}

func keyHint(key string) string {
	if len(key) < 12 {
		return ""
	}
	return "…" + key[len(key)-4:]
}

func viewOf(ch store.Channel) channelView {
	view := channelView{
		ID: ch.ID, Name: ch.Name, BaseURL: ch.BaseURL, Auth: ch.Auth, AnthropicVersion: ch.AnthropicVersion,
		KeySet: ch.APIKey != "", KeyHint: keyHint(ch.APIKey), KeyUnreadable: ch.KeyUnreadable,
		HeaderNames: make([]string, 0, len(ch.Headers)), Models: make([]channelModel, 0, len(ch.Models)),
		Cache: ch.CacheEnabled(), SignatureCheck: ch.SignatureCheck, Disabled: ch.Disabled,
		CreatedAt: ch.CreatedAt, UpdatedAt: ch.UpdatedAt,
	}
	for name := range ch.Headers {
		view.HeaderNames = append(view.HeaderNames, name)
	}
	sort.Strings(view.HeaderNames)
	for _, model := range ch.Models {
		view.Models = append(view.Models, channelModel{Name: model.Name, Upstream: model.Upstream})
	}
	return view
}

// channelOf builds the channel an input describes. existing is the stored
// channel on an update, and nil for a new one.
func channelOf(input channelInput, existing *store.Channel) (config.Channel, error) {
	ch := config.Channel{
		ID: input.ID, Name: input.Name, BaseURL: input.BaseURL, APIKey: strings.TrimSpace(input.APIKey),
		Auth: input.Auth, AnthropicVersion: input.AnthropicVersion, Cache: input.Cache,
		SignatureCheck: input.SignatureCheck, Disabled: input.Disabled,
	}
	if input.Headers != nil {
		ch.Headers = *input.Headers
	}
	if existing != nil {
		ch.ID = existing.ID
		if ch.APIKey == "" {
			ch.APIKey = existing.APIKey
		}
		if input.Headers == nil {
			ch.Headers = existing.Headers
		}
	}
	for _, model := range input.Models {
		ch.Models = append(ch.Models, config.Model{Name: model.Name, Upstream: model.Upstream})
	}
	if err := ch.Normalize(); err != nil {
		return ch, err
	}
	return ch, nil
}

// readInput decodes a channel from the request body.
func readInput(w http.ResponseWriter, r *http.Request) (channelInput, bool) {
	var input channelInput
	raw, err := io.ReadAll(io.LimitReader(r.Body, 256<<10))
	if err != nil {
		fail(w, http.StatusBadRequest, "the request body could not be read")
		return input, false
	}
	// A body in another encoding would decode into replacement characters
	// and be stored as a name nobody can read.
	if !utf8.Valid(raw) {
		fail(w, http.StatusBadRequest, "the request body is not valid UTF-8; send it as UTF-8")
		return input, false
	}
	if json.Unmarshal(raw, &input) != nil {
		fail(w, http.StatusBadRequest, "the request body is not valid JSON")
		return input, false
	}
	return input, true
}

func (s *Server) listChannels(w http.ResponseWriter, r *http.Request) {
	channels, err := s.store.ListChannels(r.Context())
	if err != nil {
		internal(w, err)
		return
	}
	views := make([]channelView, 0, len(channels))
	for _, ch := range channels {
		views = append(views, viewOf(ch))
	}
	ok(w, map[string]any{"items": views})
}

func (s *Server) createChannel(w http.ResponseWriter, r *http.Request) {
	input, valid := readInput(w, r)
	if !valid {
		return
	}
	ch, err := channelOf(input, nil)
	if err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.store.CreateChannel(r.Context(), ch); errors.Is(err, store.ErrExists) {
		fail(w, http.StatusConflict, "a channel with this id already exists")
		return
	} else if err != nil {
		internal(w, err)
		return
	}
	s.respondChannel(w, r, ch.ID)
}

func (s *Server) updateChannel(w http.ResponseWriter, r *http.Request) {
	input, valid := readInput(w, r)
	if !valid {
		return
	}
	existing, err := s.store.GetChannel(r.Context(), r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) {
		fail(w, http.StatusNotFound, "no such channel")
		return
	}
	if err != nil {
		internal(w, err)
		return
	}
	ch, err := channelOf(input, &existing)
	if err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.store.UpdateChannel(r.Context(), ch); err != nil {
		internal(w, err)
		return
	}
	s.respondChannel(w, r, ch.ID)
}

func (s *Server) respondChannel(w http.ResponseWriter, r *http.Request, id string) {
	stored, err := s.store.GetChannel(r.Context(), id)
	if err != nil {
		internal(w, err)
		return
	}
	ok(w, viewOf(stored))
}

func (s *Server) deleteChannel(w http.ResponseWriter, r *http.Request) {
	err := s.store.DeleteChannel(r.Context(), r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) {
		fail(w, http.StatusNotFound, "no such channel")
		return
	}
	if err != nil {
		internal(w, err)
		return
	}
	ok(w, map[string]bool{"deleted": true})
}

// testChannel sends one short request to the channel in the body without
// storing anything. With an id in the body, an empty api_key and headers
// left out are taken from that stored channel, so a channel can be tested
// again without entering its key.
func (s *Server) testChannel(w http.ResponseWriter, r *http.Request) {
	input, valid := readInput(w, r)
	if !valid {
		return
	}
	var existing *store.Channel
	if input.ID != "" {
		if stored, err := s.store.GetChannel(r.Context(), input.ID); err == nil {
			existing = &stored
		} else if !errors.Is(err, store.ErrNotFound) {
			internal(w, err)
			return
		}
	}
	ch, err := channelOf(input, existing)
	if err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	outcome, trace, model := s.scheduler.ProbeOnce(r.Context(), ch)
	result := map[string]any{
		"ok":     outcome.Status == probe.StatusPass,
		"status": outcome.Status,
		"reason": outcome.Reason,
		"detail": outcome.Detail,
		"model":  model,
	}
	if len(trace.Requests) > 0 {
		request := trace.Requests[0]
		result["status_code"] = request.StatusCode
		result["error_message"] = request.ErrorMessage
		result["first_text_ms"] = request.FirstTextMs
		result["total_ms"] = request.TotalMs
	}
	ok(w, result)
}
