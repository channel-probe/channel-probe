package store

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"strings"
	"time"

	"github.com/channel-probe/channel-probe/internal/config"
)

// ErrExists says a channel with the same id is already stored.
var ErrExists = errors.New("already exists")

const channelSchema = `
CREATE TABLE IF NOT EXISTS channels (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL DEFAULT '',
	base_url TEXT NOT NULL,
	auth TEXT NOT NULL DEFAULT 'x-api-key',
	anthropic_version TEXT NOT NULL DEFAULT '',
	secrets TEXT NOT NULL DEFAULT '',
	models TEXT NOT NULL DEFAULT '[]',
	cache INTEGER NOT NULL DEFAULT 1,
	signature_check INTEGER NOT NULL DEFAULT 0,
	disabled INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL DEFAULT 0,
	updated_at INTEGER NOT NULL DEFAULT 0
);
`

// Channel is a stored channel. KeyUnreadable says its key and headers could
// not be decrypted, which happens when the encryption key changed; the
// channel then has no key until it is entered again.
type Channel struct {
	config.Channel
	KeyUnreadable bool
	CreatedAt     int64
	UpdatedAt     int64
}

// channelSecrets is what a channel row keeps encrypted.
type channelSecrets struct {
	APIKey  string            `json:"api_key"`
	Headers map[string]string `json:"headers,omitempty"`
}

type storedModel struct {
	Name     string `json:"name"`
	Upstream string `json:"upstream,omitempty"`
}

// loadKey returns the key channel secrets are encrypted with: derived from
// secret when one is configured, else read from a key file beside the
// database, which is created on first use.
func loadKey(databasePath string, secret string) ([]byte, error) {
	if secret != "" {
		sum := sha256.Sum256([]byte(secret))
		return sum[:], nil
	}
	keyPath := databasePath + ".key"
	raw, err := os.ReadFile(keyPath)
	if err == nil {
		key, decodeErr := hex.DecodeString(strings.TrimSpace(string(raw)))
		if decodeErr != nil || len(key) != 32 {
			return nil, errors.New("the key file " + keyPath + " is damaged")
		}
		return key, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	if err := os.WriteFile(keyPath, []byte(hex.EncodeToString(key)+"\n"), 0o600); err != nil {
		return nil, err
	}
	return key, nil
}

func newAEAD(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func (s *Store) seal(secrets channelSecrets) (string, error) {
	plain, err := json.Marshal(secrets)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(s.aead.Seal(nonce, nonce, plain, nil)), nil
}

func (s *Store) unseal(sealed string) (channelSecrets, bool) {
	var secrets channelSecrets
	raw, err := base64.StdEncoding.DecodeString(sealed)
	if err != nil || len(raw) < s.aead.NonceSize() {
		return secrets, false
	}
	nonce, ciphertext := raw[:s.aead.NonceSize()], raw[s.aead.NonceSize():]
	plain, err := s.aead.Open(nil, nonce, ciphertext, nil)
	if err != nil || json.Unmarshal(plain, &secrets) != nil {
		return channelSecrets{}, false
	}
	return secrets, true
}

const channelColumns = "id, name, base_url, auth, anthropic_version, secrets, models, cache, signature_check, disabled, created_at, updated_at"

func (s *Store) scanChannel(row interface{ Scan(...any) error }) (Channel, error) {
	var ch Channel
	var sealed, models string
	var cache bool
	if err := row.Scan(&ch.ID, &ch.Name, &ch.BaseURL, &ch.Auth, &ch.AnthropicVersion, &sealed, &models,
		&cache, &ch.SignatureCheck, &ch.Disabled, &ch.CreatedAt, &ch.UpdatedAt); err != nil {
		return ch, err
	}
	ch.Cache = &cache
	var stored []storedModel
	_ = json.Unmarshal([]byte(models), &stored)
	for _, model := range stored {
		ch.Models = append(ch.Models, config.Model{Name: model.Name, Upstream: model.Upstream})
	}
	secrets, ok := s.unseal(sealed)
	ch.KeyUnreadable = !ok
	ch.APIKey, ch.Headers = secrets.APIKey, secrets.Headers
	return ch, nil
}

// ListChannels returns every stored channel in the order they were added.
func (s *Store) ListChannels(ctx context.Context) ([]Channel, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+channelColumns+` FROM channels ORDER BY rowid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	channels := make([]Channel, 0)
	for rows.Next() {
		ch, err := s.scanChannel(rows)
		if err != nil {
			return nil, err
		}
		channels = append(channels, ch)
	}
	return channels, rows.Err()
}

// GetChannel returns one stored channel.
func (s *Store) GetChannel(ctx context.Context, id string) (Channel, error) {
	ch, err := s.scanChannel(s.db.QueryRowContext(ctx, `SELECT `+channelColumns+` FROM channels WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return ch, ErrNotFound
	}
	return ch, err
}

// ProbeChannels returns the channels as the scheduler and the board use
// them. A channel whose key can not be read is returned disabled: probing it
// without a key would only record failures.
func (s *Store) ProbeChannels(ctx context.Context) ([]config.Channel, error) {
	stored, err := s.ListChannels(ctx)
	if err != nil {
		return nil, err
	}
	channels := make([]config.Channel, 0, len(stored))
	for _, ch := range stored {
		ch.Disabled = ch.Disabled || ch.KeyUnreadable
		channels = append(channels, ch.Channel)
	}
	return channels, nil
}

func (s *Store) channelArgs(ch config.Channel) ([]any, error) {
	sealed, err := s.seal(channelSecrets{APIKey: ch.APIKey, Headers: ch.Headers})
	if err != nil {
		return nil, err
	}
	stored := make([]storedModel, 0, len(ch.Models))
	for _, model := range ch.Models {
		stored = append(stored, storedModel{Name: model.Name, Upstream: model.Upstream})
	}
	models, err := json.Marshal(stored)
	if err != nil {
		return nil, err
	}
	return []any{ch.Name, ch.BaseURL, ch.Auth, ch.AnthropicVersion, sealed, string(models), ch.CacheEnabled(), ch.SignatureCheck, ch.Disabled}, nil
}

// CreateChannel stores a new channel. It returns ErrExists when the id is
// taken.
func (s *Store) CreateChannel(ctx context.Context, ch config.Channel) error {
	args, err := s.channelArgs(ch)
	if err != nil {
		return err
	}
	now := time.Now().Unix()
	result, err := s.db.ExecContext(ctx, `INSERT INTO channels (id, name, base_url, auth, anthropic_version, secrets, models, cache, signature_check, disabled, created_at, updated_at)
		VALUES (`+placeholders(len(args)+3)+`) ON CONFLICT (id) DO NOTHING`, append(append([]any{ch.ID}, args...), now, now)...)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return ErrExists
	}
	return nil
}

// UpdateChannel replaces a stored channel. It returns ErrNotFound when the
// channel does not exist.
func (s *Store) UpdateChannel(ctx context.Context, ch config.Channel) error {
	args, err := s.channelArgs(ch)
	if err != nil {
		return err
	}
	result, err := s.db.ExecContext(ctx, `UPDATE channels SET name = ?, base_url = ?, auth = ?, anthropic_version = ?, secrets = ?, models = ?,
		cache = ?, signature_check = ?, disabled = ?, updated_at = ? WHERE id = ?`, append(args, time.Now().Unix(), ch.ID)...)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteChannel removes a channel together with every probe result of it.
func (s *Store) DeleteChannel(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `DELETE FROM channels WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	for _, statement := range []string{
		`DELETE FROM probe_requests WHERE run_id IN (SELECT run_id FROM probe_runs WHERE channel_id = ?)`,
		`DELETE FROM probe_runs WHERE channel_id = ?`,
		`DELETE FROM probe_states WHERE channel_id = ?`,
	} {
		if _, err := tx.ExecContext(ctx, statement, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// SeedChannels stores the channels of a configuration file when no channel
// is stored yet, and returns how many it added. Once channels exist they are
// managed on the board page, and the file is not read for them again.
func (s *Store) SeedChannels(ctx context.Context, channels []config.Channel) (int, error) {
	var existing int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM channels`).Scan(&existing); err != nil || existing > 0 {
		return 0, err
	}
	for _, ch := range channels {
		if err := s.CreateChannel(ctx, ch); err != nil {
			return 0, err
		}
	}
	return len(channels), nil
}
