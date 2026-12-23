package server

import (
	"encoding/json"
	"io"
	"net/http"
	"unicode/utf8"

	"github.com/channel-probe/channel-probe/internal/config"
	"github.com/channel-probe/channel-probe/internal/probe"
	"github.com/channel-probe/channel-probe/internal/scheduler"
	"github.com/channel-probe/channel-probe/internal/store"
)

// probeSettings are the probe settings in the API.
type probeSettings struct {
	LivenessIntervalSeconds     int `json:"liveness_interval_seconds"`
	StreamIntervalSeconds       int `json:"stream_interval_seconds"`
	AuthenticityIntervalSeconds int `json:"authenticity_interval_seconds"`
	RecallIntervalSeconds       int `json:"recall_interval_seconds"`
	CacheIntervalSeconds        int `json:"cache_interval_seconds"`
	EffortIntervalSeconds       int `json:"effort_interval_seconds"`
	RetryIntervalSeconds        int `json:"retry_interval_seconds"`
	Concurrency                 int `json:"concurrency"`
	SlowFirstTokenMs            int `json:"slow_first_token_ms"`
	StallGapMs                  int `json:"stall_gap_ms"`
	RequestTimeoutSeconds       int `json:"request_timeout_seconds"`
}

// alertSettings are the alert settings in the API. The webhook URL carries
// the token of the DingTalk robot and the secret signs its messages, so
// neither is returned: the Set fields say whether one is stored. On a save,
// an empty value keeps what is stored and the Clear fields remove it.
type alertSettings struct {
	Threshold          int    `json:"alert_threshold"`
	CooldownMinutes    int    `json:"alert_cooldown_minutes"`
	Language           string `json:"language"`
	DingtalkWebhookURL string `json:"dingtalk_webhook_url,omitempty"`
	DingtalkSecret     string `json:"dingtalk_secret,omitempty"`
	WebhookSet         bool   `json:"dingtalk_webhook_set"`
	WebhookHint        string `json:"dingtalk_webhook_hint"`
	SecretSet          bool   `json:"dingtalk_secret_set"`
	ClearWebhook       bool   `json:"clear_dingtalk_webhook,omitempty"`
	ClearSecret        bool   `json:"clear_dingtalk_secret,omitempty"`
}

// fixedSettings are the settings that stay in the configuration file, shown
// so a person knows they exist and where to change them. The access token
// and the encryption secret are not shown.
type fixedSettings struct {
	Listen              string `json:"listen"`
	DatabasePath        string `json:"database_path"`
	EncryptionSecretSet bool   `json:"encryption_secret_set"`
}

type settingsView struct {
	Probe             probeSettings           `json:"probe"`
	Alert             alertSettings           `json:"alert"`
	RetentionDays     int                     `json:"retention_days"`
	Limits            map[string]config.Limit `json:"limits"`
	Defaults          *settingsView           `json:"defaults,omitempty"`
	Fixed             *fixedSettings          `json:"fixed,omitempty"`
	SecretsUnreadable bool                    `json:"secrets_unreadable"`
	UpdatedAt         int64                   `json:"updated_at"`
}

// webhookHint shows the end of a webhook URL, enough to tell two robots
// apart without giving the token away.
func webhookHint(url string) string {
	if len(url) < 16 {
		return ""
	}
	return "…" + url[len(url)-4:]
}

func viewOfSettings(s config.Settings) settingsView {
	p, a := s.Probe, s.Alert
	return settingsView{
		Probe: probeSettings{
			LivenessIntervalSeconds: p.LivenessIntervalSeconds, StreamIntervalSeconds: p.StreamIntervalSeconds,
			AuthenticityIntervalSeconds: p.AuthenticityIntervalSeconds, RecallIntervalSeconds: p.RecallIntervalSeconds,
			CacheIntervalSeconds: p.CacheIntervalSeconds, EffortIntervalSeconds: p.EffortIntervalSeconds, RetryIntervalSeconds: p.RetryIntervalSeconds,
			Concurrency: p.Concurrency, SlowFirstTokenMs: p.SlowFirstTokenMs, StallGapMs: p.StallGapMs,
			RequestTimeoutSeconds: p.RequestTimeoutSeconds,
		},
		Alert: alertSettings{
			Threshold: a.Threshold, CooldownMinutes: a.CooldownMinutes, Language: a.Language,
			WebhookSet: a.DingtalkWebhookURL != "", WebhookHint: webhookHint(a.DingtalkWebhookURL), SecretSet: a.DingtalkSecret != "",
		},
		RetentionDays: s.RetentionDays,
	}
}

// settingsOf builds the settings a save describes, on top of the settings in
// force for the two values the API never returns.
func settingsOf(input settingsView, current config.Settings) config.Settings {
	p, a := input.Probe, input.Alert
	settings := config.Settings{
		Probe: config.Probe{
			LivenessIntervalSeconds: p.LivenessIntervalSeconds, StreamIntervalSeconds: p.StreamIntervalSeconds,
			AuthenticityIntervalSeconds: p.AuthenticityIntervalSeconds, RecallIntervalSeconds: p.RecallIntervalSeconds,
			CacheIntervalSeconds: p.CacheIntervalSeconds, EffortIntervalSeconds: p.EffortIntervalSeconds, RetryIntervalSeconds: p.RetryIntervalSeconds,
			Concurrency: p.Concurrency, SlowFirstTokenMs: p.SlowFirstTokenMs, StallGapMs: p.StallGapMs,
			RequestTimeoutSeconds: p.RequestTimeoutSeconds,
		},
		Alert: config.Alert{
			Threshold: a.Threshold, CooldownMinutes: a.CooldownMinutes, Language: a.Language,
			DingtalkWebhookURL: a.DingtalkWebhookURL, DingtalkSecret: a.DingtalkSecret,
		},
		RetentionDays: input.RetentionDays,
	}
	if settings.Alert.DingtalkWebhookURL == "" && !a.ClearWebhook {
		settings.Alert.DingtalkWebhookURL = current.Alert.DingtalkWebhookURL
	}
	if settings.Alert.DingtalkSecret == "" && !a.ClearSecret {
		settings.Alert.DingtalkSecret = current.Alert.DingtalkSecret
	}
	return settings
}

func (s *Server) readSettings(w http.ResponseWriter, r *http.Request) (config.Settings, bool) {
	var input settingsView
	raw, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if err != nil || !utf8.Valid(raw) || json.Unmarshal(raw, &input) != nil {
		fail(w, http.StatusBadRequest, "the request body is not valid JSON in UTF-8")
		return config.Settings{}, false
	}
	settings := settingsOf(input, s.scheduler.Settings())
	if err := settings.Validate(); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return settings, false
	}
	return settings, true
}

func (s *Server) respondSettings(w http.ResponseWriter, r *http.Request) {
	view := viewOfSettings(s.scheduler.Settings())
	view.Limits = config.Limits
	defaults := viewOfSettings(config.Default().Settings())
	view.Defaults = &defaults
	view.Fixed = &fixedSettings{Listen: s.cfg.Server.Listen, DatabasePath: s.cfg.Database.Path, EncryptionSecretSet: s.cfg.Database.EncryptionSecret != ""}
	stored, found, err := s.store.GetSettings(r.Context())
	if err != nil {
		internal(w, err)
		return
	}
	if found {
		view.SecretsUnreadable, view.UpdatedAt = stored.SecretsUnreadable, stored.UpdatedAt
	}
	ok(w, view)
}

func (s *Server) getSettings(w http.ResponseWriter, r *http.Request) { s.respondSettings(w, r) }

// putSettings stores new settings and puts them in force. A round that is
// running finishes with the settings it started with.
func (s *Server) putSettings(w http.ResponseWriter, r *http.Request) {
	settings, valid := s.readSettings(w, r)
	if !valid {
		return
	}
	if err := s.store.SaveSettings(r.Context(), settings); err != nil {
		internal(w, err)
		return
	}
	s.scheduler.SetSettings(settings)
	s.respondSettings(w, r)
}

// testAlert sends one sample alert with the alert settings in the body, so
// the robot address and its secret can be tried before they are saved.
func (s *Server) testAlert(w http.ResponseWriter, r *http.Request) {
	settings, valid := s.readSettings(w, r)
	if !valid {
		return
	}
	if settings.Alert.DingtalkWebhookURL == "" {
		fail(w, http.StatusBadRequest, "no DingTalk webhook address is set")
		return
	}
	sender := s.newAlerter(settings.Alert)
	sample := []scheduler.Finding{{
		ChannelID: "test", ChannelName: "channel-probe", Model: "test-alert",
		State: store.State{Kind: config.KindLiveness, Reason: probe.ReasonRequestFailed, ConsecutiveFailures: 1, Detail: "this is a test alert / 这是一条测试告警"},
	}}
	if err := sender.Send(r.Context(), sample); err != nil {
		ok(w, map[string]any{"ok": false, "message": err.Error()})
		return
	}
	ok(w, map[string]any{"ok": true})
}
