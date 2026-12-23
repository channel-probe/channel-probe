package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/channel-probe/channel-probe/internal/board"
	"github.com/channel-probe/channel-probe/internal/config"
	"github.com/channel-probe/channel-probe/internal/store"
)

const sampleSettings = `{
  "probe": {"liveness_interval_seconds": 300, "stream_interval_seconds": 3600, "authenticity_interval_seconds": 0,
            "recall_interval_seconds": 86400, "cache_interval_seconds": 86400, "effort_interval_seconds": 86400, "retry_interval_seconds": 900,
            "concurrency": 2, "slow_first_token_ms": 8000, "stall_gap_ms": 2000, "request_timeout_seconds": 120},
  "alert": {"alert_threshold": 3, "alert_cooldown_minutes": 30, "language": "en"%s},
  "retention_days": 7
}`

func settingsBody(alertExtra string) string {
	return strings.Replace(sampleSettings, "%s", alertExtra, 1)
}

func TestSettingsAreChangedOnTheBoard(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	if code, _ := f.call(t, http.MethodGet, "/api/settings", "", "", nil); code != http.StatusUnauthorized {
		t.Fatalf("without a token: status %d", code)
	}

	// The settings in force at start are those of the configuration file.
	var got settingsView
	f.call(t, http.MethodGet, "/api/settings", "board-token", "", &got)
	if got.Probe.LivenessIntervalSeconds != 180 || got.Probe.AuthenticityIntervalSeconds != 0 || got.Probe.Concurrency != 2 ||
		got.Alert.Threshold != 2 || got.Alert.Language != "zh" || got.RetentionDays != 14 {
		t.Fatalf("settings at start: %+v", got)
	}
	if got.Limits["liveness_interval_seconds"].Min != 60 || !got.Limits["liveness_interval_seconds"].ZeroOff || got.Limits["concurrency"].Max != 32 {
		t.Errorf("limits: %+v", got.Limits)
	}
	if got.Defaults == nil || got.Defaults.Probe.StreamIntervalSeconds != 1800 || got.Defaults.Probe.AuthenticityIntervalSeconds != 86400 {
		t.Errorf("defaults: %+v", got.Defaults)
	}
	if got.Fixed == nil || got.Fixed.DatabasePath != f.cfg.Database.Path || got.Fixed.EncryptionSecretSet {
		t.Errorf("fixed settings: %+v", got.Fixed)
	}
	if got.Alert.WebhookSet || got.Alert.SecretSet {
		t.Errorf("no robot is set at start: %+v", got.Alert)
	}

	// A value out of range is refused with words that say what fits, and
	// nothing changes.
	for name, body := range map[string]string{
		"interval too short": strings.Replace(settingsBody(""), `"liveness_interval_seconds": 300`, `"liveness_interval_seconds": 5`, 1),
		"too many at once":   strings.Replace(settingsBody(""), `"concurrency": 2`, `"concurrency": 500`, 1),
		"no concurrency":     strings.Replace(settingsBody(""), `"concurrency": 2`, `"concurrency": 0`, 1),
		"negative":           strings.Replace(settingsBody(""), `"retention_days": 7`, `"retention_days": -1`, 1),
		"language":           strings.Replace(settingsBody(""), `"language": "en"`, `"language": "fr"`, 1),
		"webhook":            settingsBody(`, "dingtalk_webhook_url": "ftp://robot"`),
		"not json":           `{`,
	} {
		code, message := f.call(t, http.MethodPut, "/api/settings", "board-token", body, nil)
		if code != http.StatusBadRequest || message == "" {
			t.Errorf("%s: status %d %q", name, code, message)
		}
	}
	if _, message := f.call(t, http.MethodPut, "/api/settings", "board-token", strings.Replace(settingsBody(""), `"liveness_interval_seconds": 300`, `"liveness_interval_seconds": 5`, 1), nil); !strings.Contains(message, "between 60 and") || !strings.Contains(message, "0 to turn it off") {
		t.Errorf("the message must say what fits: %q", message)
	}
	if now := f.sched.Settings(); now.Probe.LivenessIntervalSeconds != 180 || now.RetentionDays != 14 {
		t.Fatalf("a refused save must change nothing: %+v", now)
	}

	// A save is in force at once, without a restart, and is returned without
	// the robot address or its secret.
	robot := `, "dingtalk_webhook_url": "https://oapi.dingtalk.com/robot/send?access_token=tok-9f2c7a41", "dingtalk_secret": "SECabc123"`
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPut, "/api/settings", strings.NewReader(settingsBody(robot)))
	request.Header.Set("Authorization", "Bearer board-token")
	f.handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("save: status %d %s", recorder.Code, recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), "tok-9f2c7a41") || strings.Contains(recorder.Body.String(), "SECabc123") {
		t.Fatal("the answer to a save holds the robot address or its secret")
	}
	f.call(t, http.MethodGet, "/api/settings", "board-token", "", &got)
	if got.Probe.LivenessIntervalSeconds != 300 || got.Probe.StreamIntervalSeconds != 3600 || got.Probe.Concurrency != 2 ||
		got.Alert.Threshold != 3 || got.Alert.CooldownMinutes != 30 || got.Alert.Language != "en" || got.RetentionDays != 7 || got.UpdatedAt == 0 {
		t.Fatalf("saved settings: %+v", got)
	}
	if !got.Alert.WebhookSet || got.Alert.WebhookHint != "…7a41" || !got.Alert.SecretSet || got.Alert.DingtalkWebhookURL != "" || got.Alert.DingtalkSecret != "" {
		t.Fatalf("the robot shows as set, by a hint only: %+v", got.Alert)
	}
	inForce := f.sched.Settings()
	if inForce.Alert.DingtalkWebhookURL != "https://oapi.dingtalk.com/robot/send?access_token=tok-9f2c7a41" || inForce.Alert.DingtalkSecret != "SECabc123" {
		t.Fatalf("the scheduler must hold the robot: %+v", inForce.Alert)
	}
	raw, err := os.ReadFile(f.cfg.Database.Path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "tok-9f2c7a41") || strings.Contains(string(raw), "SECabc123") {
		t.Fatal("the database file holds the robot address or its secret in clear text")
	}

	// The file had authenticity, recall and cache off. The save turned
	// recall and cache on, and the board says so without a restart.
	var shown board.Board
	f.call(t, http.MethodGet, "/api/board", "board-token", "", &shown)
	if len(shown.OffKinds) != 1 || shown.OffKinds[0] != "authenticity" {
		t.Fatalf("the board follows the saved intervals: off kinds %v", shown.OffKinds)
	}

	// The next round runs with the saved settings: it probes the kinds that
	// are now on, and builds its alert sender from the saved robot.
	f.bad.failing = 500
	f.alerts.mu.Lock()
	f.alerts.built = nil
	f.alerts.mu.Unlock()
	summary := f.sched.Tick(ctx)
	if summary.Probed == 0 {
		t.Fatal("the round after a save must probe")
	}
	runs, _ := f.store.ListRuns(ctx, store.RunFilter{Kind: config.KindRecall, Limit: 50})
	if len(runs) == 0 {
		t.Fatal("recall was turned on by the save and must have run")
	}
	if authenticity, _ := f.store.ListRuns(ctx, store.RunFilter{Kind: config.KindAuthenticity, Limit: 50}); len(authenticity) != 0 {
		t.Fatalf("authenticity is off and must not run: %d runs", len(authenticity))
	}
	f.alerts.mu.Lock()
	built := append([]config.Alert(nil), f.alerts.built...)
	f.alerts.mu.Unlock()
	if len(built) == 0 || built[len(built)-1].DingtalkSecret != "SECabc123" || built[len(built)-1].Language != "en" {
		t.Fatalf("the round must build its sender from the saved robot: %+v", built)
	}

	// A save without the robot keeps it; clearing removes it.
	f.call(t, http.MethodPut, "/api/settings", "board-token", settingsBody(""), &got)
	if !got.Alert.WebhookSet || !got.Alert.SecretSet || f.sched.Settings().Alert.DingtalkSecret != "SECabc123" {
		t.Fatalf("a save without the robot keeps it: %+v", got.Alert)
	}
	f.call(t, http.MethodPut, "/api/settings", "board-token", settingsBody(`, "clear_dingtalk_secret": true`), &got)
	if !got.Alert.WebhookSet || got.Alert.SecretSet {
		t.Fatalf("clearing the secret keeps the address: %+v", got.Alert)
	}
	f.call(t, http.MethodPut, "/api/settings", "board-token", settingsBody(`, "clear_dingtalk_webhook": true`), &got)
	if got.Alert.WebhookSet || f.sched.Settings().Alert.DingtalkWebhookURL != "" {
		t.Fatalf("clearing the address turns alerts off: %+v", got.Alert)
	}
}

func TestATestAlertGoesThroughTheSettingsInTheRequest(t *testing.T) {
	f := newFixture(t)
	var result struct {
		OK      bool   `json:"ok"`
		Message string `json:"message"`
	}
	// Without a robot there is nowhere to send it.
	if code, message := f.call(t, http.MethodPost, "/api/settings/test-alert", "board-token", settingsBody(""), nil); code != http.StatusBadRequest || !strings.Contains(message, "webhook") {
		t.Fatalf("no robot: status %d %q", code, message)
	}
	// With one in the request it is sent, and nothing is saved.
	robot := `, "dingtalk_webhook_url": "https://oapi.dingtalk.com/robot/send?access_token=tok-try", "dingtalk_secret": "SECtry"`
	if code, _ := f.call(t, http.MethodPost, "/api/settings/test-alert", "board-token", settingsBody(robot), &result); code != http.StatusOK || !result.OK {
		t.Fatalf("test alert: status %d %+v", code, result)
	}
	f.alerts.mu.Lock()
	sent, built := len(f.alerts.findings), f.alerts.built
	f.alerts.mu.Unlock()
	if sent != 1 || len(built) == 0 || built[len(built)-1].DingtalkSecret != "SECtry" || built[len(built)-1].Language != "en" {
		t.Fatalf("the test alert goes through the robot of the request: sent %d, %+v", sent, built)
	}
	if now := f.sched.Settings(); now.Alert.DingtalkWebhookURL != "" || now.Probe.LivenessIntervalSeconds != 180 {
		t.Fatalf("a test alert must save nothing: %+v", now)
	}
	// What the robot answers is passed on.
	f.alerts.failWith = errors.New("DingTalk rejected the message: 310000 keywords not in content")
	f.call(t, http.MethodPost, "/api/settings/test-alert", "board-token", settingsBody(robot), &result)
	if result.OK || !strings.Contains(result.Message, "310000") {
		t.Fatalf("a rejected test alert: %+v", result)
	}
}

func TestSettingsSurviveARestart(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	// At the first start the settings of the file are stored. Nobody changed
	// them yet, so they carry no change time, and the page says so.
	seededFirst, err := f.store.SeedSettings(ctx, f.cfg.Settings())
	if err != nil || !seededFirst {
		t.Fatalf("the first start stores the settings of the file: %v %v", seededFirst, err)
	}
	var atStart settingsView
	f.call(t, http.MethodGet, "/api/settings", "board-token", "", &atStart)
	if atStart.UpdatedAt != 0 || atStart.Probe.LivenessIntervalSeconds != 180 {
		t.Fatalf("settings stored from the file are not a change: updated_at %d", atStart.UpdatedAt)
	}

	robot := `, "dingtalk_webhook_url": "https://oapi.dingtalk.com/robot/send?access_token=tok-keep", "dingtalk_secret": "SECkeep"`
	var saved settingsView
	if code, message := f.call(t, http.MethodPut, "/api/settings", "board-token", settingsBody(robot), &saved); code != http.StatusOK {
		t.Fatalf("save: status %d %s", code, message)
	}
	if saved.UpdatedAt == 0 {
		t.Fatal("a save on the page is a change and carries its time")
	}
	path := f.cfg.Database.Path
	f.store.Close()

	// Opened again, the stored settings are what runs; the file is not
	// stored over them.
	again, err := store.Open(path, "")
	if err != nil {
		t.Fatal(err)
	}
	seeded, err := again.SeedSettings(ctx, f.cfg.Settings())
	if err != nil || seeded {
		t.Fatalf("settings exist and must not be stored again: %v %v", seeded, err)
	}
	stored, found, err := again.GetSettings(ctx)
	if err != nil || !found || stored.SecretsUnreadable {
		t.Fatalf("stored settings: %v %v %+v", found, err, stored)
	}
	if stored.Probe.LivenessIntervalSeconds != 300 || stored.Alert.Threshold != 3 || stored.Alert.Language != "en" || stored.RetentionDays != 7 ||
		stored.Alert.DingtalkSecret != "SECkeep" || !strings.HasSuffix(stored.Alert.DingtalkWebhookURL, "tok-keep") {
		t.Fatalf("settings after a restart: %+v", stored.Settings)
	}
	again.Close()

	// With another encryption key the settings stay, without the robot.
	other, err := store.Open(path, "another secret")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	stored, _, err = other.GetSettings(ctx)
	if err != nil || !stored.SecretsUnreadable || stored.Alert.DingtalkWebhookURL != "" || stored.Probe.LivenessIntervalSeconds != 300 {
		t.Fatalf("with another key: %v %+v", err, stored)
	}
}
