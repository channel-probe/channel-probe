package config

import (
	"errors"
	"fmt"
	"strings"
)

// Settings are the parts of the configuration that can be changed on the
// board page while the service runs: how often each probe kind runs, when a
// failure raises an alert and where it is sent, and how long results are
// kept. The listen address, the access token, the database path and the
// encryption secret stay in the file: the service needs them to start.
type Settings struct {
	Probe         Probe
	Alert         Alert
	RetentionDays int
}

// Settings returns the changeable part of a configuration.
func (c Config) Settings() Settings {
	return Settings{Probe: c.Probe, Alert: c.Alert, RetentionDays: c.Database.RetentionDays}
}

// Apply puts settings into a configuration.
func (c *Config) Apply(s Settings) {
	c.Probe, c.Alert, c.Database.RetentionDays = s.Probe, s.Alert, s.RetentionDays
}

// Limit is the range a setting may take. ZeroOff says 0 is allowed as well
// and turns the setting off.
type Limit struct {
	Min     int  `json:"min"`
	Max     int  `json:"max"`
	ZeroOff bool `json:"zero_off"`
}

// Limits are the ranges of the numeric settings, by the name the API gives
// them. The file and the board page are both held to them.
var Limits = map[string]Limit{
	"liveness_interval_seconds":     {Min: 60, Max: 31536000, ZeroOff: true},
	"stream_interval_seconds":       {Min: 120, Max: 31536000, ZeroOff: true},
	"authenticity_interval_seconds": {Min: 600, Max: 31536000, ZeroOff: true},
	"recall_interval_seconds":       {Min: 600, Max: 31536000, ZeroOff: true},
	"cache_interval_seconds":        {Min: 600, Max: 31536000, ZeroOff: true},
	"effort_interval_seconds":       {Min: 600, Max: 31536000, ZeroOff: true},
	"retry_interval_seconds":        {Min: 60, Max: 86400},
	"concurrency":                   {Min: 1, Max: 32},
	"slow_first_token_ms":           {Min: 1000, Max: 600000},
	"stall_gap_ms":                  {Min: 500, Max: 600000},
	"request_timeout_seconds":       {Min: 30, Max: 600},
	"alert_threshold":               {Min: 1, Max: 1000},
	"alert_cooldown_minutes":        {Min: 0, Max: 43200},
	"retention_days":                {Min: 1, Max: 3650},
}

type numericSetting struct {
	name  string
	value *int
}

// numbers lists every numeric setting with the name of its limit.
func (s *Settings) numbers() []numericSetting {
	p, a := &s.Probe, &s.Alert
	return []numericSetting{
		{"liveness_interval_seconds", &p.LivenessIntervalSeconds},
		{"stream_interval_seconds", &p.StreamIntervalSeconds},
		{"authenticity_interval_seconds", &p.AuthenticityIntervalSeconds},
		{"recall_interval_seconds", &p.RecallIntervalSeconds},
		{"cache_interval_seconds", &p.CacheIntervalSeconds},
		{"effort_interval_seconds", &p.EffortIntervalSeconds},
		{"retry_interval_seconds", &p.RetryIntervalSeconds},
		{"concurrency", &p.Concurrency},
		{"slow_first_token_ms", &p.SlowFirstTokenMs},
		{"stall_gap_ms", &p.StallGapMs},
		{"request_timeout_seconds", &p.RequestTimeoutSeconds},
		{"alert_threshold", &a.Threshold},
		{"alert_cooldown_minutes", &a.CooldownMinutes},
		{"retention_days", &s.RetentionDays},
	}
}

func (s *Settings) trim() {
	a := &s.Alert
	a.Language = strings.ToLower(strings.TrimSpace(a.Language))
	a.DingtalkWebhookURL = strings.TrimSpace(a.DingtalkWebhookURL)
	a.DingtalkSecret = strings.TrimSpace(a.DingtalkSecret)
}

// Clamp brings every setting into its range without complaint, so a value in
// the file can not stall the scheduler or flood an upstream. A setting that
// may be 0 keeps 0 or anything below it as off.
func (s *Settings) Clamp() {
	s.trim()
	if s.Alert.Language != "en" {
		s.Alert.Language = "zh"
	}
	for _, setting := range s.numbers() {
		limit := Limits[setting.name]
		if limit.ZeroOff && *setting.value <= 0 {
			*setting.value = 0
			continue
		}
		*setting.value = min(max(*setting.value, limit.Min), limit.Max)
	}
}

// Validate reports the first setting that is out of range. The board page
// saves through it: a person who typed a value is told it does not fit
// instead of finding another value stored.
func (s *Settings) Validate() error {
	s.trim()
	if s.Alert.Language != "zh" && s.Alert.Language != "en" {
		return errors.New("alert language must be zh or en")
	}
	if url := s.Alert.DingtalkWebhookURL; url != "" && !strings.HasPrefix(url, "https://") && !strings.HasPrefix(url, "http://") {
		return errors.New("dingtalk_webhook_url must start with https://")
	}
	for _, setting := range s.numbers() {
		limit := Limits[setting.name]
		value := *setting.value
		if limit.ZeroOff && value == 0 {
			continue
		}
		if value < limit.Min || value > limit.Max {
			off := ""
			if limit.ZeroOff {
				off = ", or 0 to turn it off"
			}
			return fmt.Errorf("%s must be between %d and %d%s", setting.name, limit.Min, limit.Max, off)
		}
	}
	return nil
}
