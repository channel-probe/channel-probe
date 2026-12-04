package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"

	"github.com/channel-probe/channel-probe/internal/config"
)

const settingsSchema = `
CREATE TABLE IF NOT EXISTS settings (
	id INTEGER PRIMARY KEY CHECK (id = 1),
	body TEXT NOT NULL,
	secrets TEXT NOT NULL DEFAULT '',
	updated_at INTEGER NOT NULL DEFAULT 0
);
`

// storedSettings is the settings row. The DingTalk webhook URL carries the
// token of the robot and the secret signs its messages, so both are kept
// encrypted, apart from the rest.
type storedSettings struct {
	Probe         config.Probe `json:"probe"`
	Threshold     int          `json:"alert_threshold"`
	Cooldown      int          `json:"alert_cooldown_minutes"`
	Language      string       `json:"alert_language"`
	RetentionDays int          `json:"retention_days"`
}

type settingsSecrets struct {
	DingtalkWebhookURL string `json:"dingtalk_webhook_url"`
	DingtalkSecret     string `json:"dingtalk_secret"`
}

// StoredSettings are the settings as stored. SecretsUnreadable says the
// DingTalk address and secret could not be decrypted, which happens when the
// encryption key changed; alerts are then off until they are entered again.
type StoredSettings struct {
	config.Settings
	SecretsUnreadable bool
	UpdatedAt         int64
}

func (s *Store) sealBytes(plain []byte) (string, error) {
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(s.aead.Seal(nonce, nonce, plain, nil)), nil
}

func (s *Store) unsealBytes(sealed string) ([]byte, bool) {
	raw, err := base64.StdEncoding.DecodeString(sealed)
	if err != nil || len(raw) < s.aead.NonceSize() {
		return nil, false
	}
	plain, err := s.aead.Open(nil, raw[:s.aead.NonceSize()], raw[s.aead.NonceSize():], nil)
	return plain, err == nil
}

// GetSettings returns the stored settings. found is false when none were
// stored yet.
func (s *Store) GetSettings(ctx context.Context) (settings StoredSettings, found bool, err error) {
	var body, sealed string
	err = s.db.QueryRowContext(ctx, `SELECT body, secrets, updated_at FROM settings WHERE id = 1`).Scan(&body, &sealed, &settings.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return settings, false, nil
	}
	if err != nil {
		return settings, false, err
	}
	var stored storedSettings
	if err := json.Unmarshal([]byte(body), &stored); err != nil {
		return settings, false, err
	}
	settings.Probe = stored.Probe
	settings.Alert.Threshold, settings.Alert.CooldownMinutes, settings.Alert.Language = stored.Threshold, stored.Cooldown, stored.Language
	settings.RetentionDays = stored.RetentionDays
	if sealed != "" {
		var secrets settingsSecrets
		plain, ok := s.unsealBytes(sealed)
		if !ok || json.Unmarshal(plain, &secrets) != nil {
			settings.SecretsUnreadable = true
		} else {
			settings.Alert.DingtalkWebhookURL, settings.Alert.DingtalkSecret = secrets.DingtalkWebhookURL, secrets.DingtalkSecret
		}
	}
	// A row written by an older release may lack a setting added since.
	settings.Settings.Clamp()
	return settings, true, nil
}

// SaveSettings stores settings changed by a person, replacing what was
// stored, and notes when.
func (s *Store) SaveSettings(ctx context.Context, settings config.Settings) error {
	return s.saveSettings(ctx, settings, time.Now().Unix())
}

// saveSettings stores the settings with the time they were changed; 0 means
// nobody changed them yet.
func (s *Store) saveSettings(ctx context.Context, settings config.Settings, updatedAt int64) error {
	body, err := json.Marshal(storedSettings{
		Probe: settings.Probe, Threshold: settings.Alert.Threshold, Cooldown: settings.Alert.CooldownMinutes,
		Language: settings.Alert.Language, RetentionDays: settings.RetentionDays,
	})
	if err != nil {
		return err
	}
	sealed := ""
	if settings.Alert.DingtalkWebhookURL != "" || settings.Alert.DingtalkSecret != "" {
		plain, err := json.Marshal(settingsSecrets{DingtalkWebhookURL: settings.Alert.DingtalkWebhookURL, DingtalkSecret: settings.Alert.DingtalkSecret})
		if err != nil {
			return err
		}
		if sealed, err = s.sealBytes(plain); err != nil {
			return err
		}
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO settings (id, body, secrets, updated_at) VALUES (1, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET body = excluded.body, secrets = excluded.secrets, updated_at = excluded.updated_at`,
		string(body), sealed, updatedAt)
	return err
}

// SeedSettings stores the settings of the configuration file when none are
// stored yet, and reports whether it did. After that settings are changed on
// the board page and the file is not read for them again. Seeded settings
// carry no change time: nobody changed them yet.
func (s *Store) SeedSettings(ctx context.Context, settings config.Settings) (bool, error) {
	if _, found, err := s.GetSettings(ctx); err != nil || found {
		return false, err
	}
	return true, s.saveSettings(ctx, settings, 0)
}
