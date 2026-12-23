// Package config reads the probe service configuration.
package config

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Probe kinds. Each kind is one scheduled check of a channel and model pair.
const (
	// KindLiveness sends the shortest request that proves the channel answers.
	KindLiveness = "liveness"
	// KindStream measures the first text token and the pauses between tokens.
	KindStream = "stream"
	// KindAuthenticity checks the model the upstream reports, the input token
	// count of a fixed prompt, a reasoning question with a known answer and,
	// where enabled, thinking signature verification.
	KindAuthenticity = "authenticity"
	// KindRecall runs a five turn conversation and checks that the upstream
	// still holds the first turn.
	KindRecall = "recall"
	// KindCache writes a prompt cache entry and reads it back.
	KindCache = "cache"
	// KindEffort checks that a request at effort low thinks little.
	KindEffort = "effort"
)

// Kinds lists every probe kind in board order.
var Kinds = []string{KindLiveness, KindStream, KindAuthenticity, KindRecall, KindCache, KindEffort}

// Config is the whole configuration file.
type Config struct {
	Server   Server    `yaml:"server"`
	Database Database  `yaml:"database"`
	Probe    Probe     `yaml:"probe"`
	Alert    Alert     `yaml:"alert"`
	Channels []Channel `yaml:"channels"`
}

// Server configures the HTTP listener and who may read the board.
type Server struct {
	Listen string `yaml:"listen"`
	// AccessToken is the bearer token every /api request must carry.
	AccessToken string `yaml:"access_token"`
}

// Database configures where results are stored.
type Database struct {
	// Path is the SQLite file.
	Path string `yaml:"path"`
	// RetentionDays is how long runs and their requests are kept.
	RetentionDays int `yaml:"retention_days"`
	// EncryptionSecret is what the keys of stored channels are encrypted
	// with. When it is empty a random key is kept in a file beside the
	// database, and that file must move with the database.
	EncryptionSecret string `yaml:"encryption_secret"`
}

// Probe configures what runs and how often. An interval of 0 turns a kind off.
type Probe struct {
	LivenessIntervalSeconds     int `yaml:"liveness_interval_seconds"`
	StreamIntervalSeconds       int `yaml:"stream_interval_seconds"`
	AuthenticityIntervalSeconds int `yaml:"authenticity_interval_seconds"`
	RecallIntervalSeconds       int `yaml:"recall_interval_seconds"`
	CacheIntervalSeconds        int `yaml:"cache_interval_seconds"`
	EffortIntervalSeconds       int `yaml:"effort_interval_seconds"`
	// RetryIntervalSeconds is how soon a probe runs again when it had no
	// verdict or the upstream was out of capacity (429), instead of waiting
	// for the interval of its kind. It never lengthens that interval.
	RetryIntervalSeconds int `yaml:"retry_interval_seconds"`
	Concurrency          int `yaml:"concurrency"`
	SlowFirstTokenMs     int `yaml:"slow_first_token_ms"`
	StallGapMs           int `yaml:"stall_gap_ms"`
	// RequestTimeoutSeconds bounds one probe request.
	RequestTimeoutSeconds int `yaml:"request_timeout_seconds"`
}

// Alert configures when a failed probe is reported and where to.
type Alert struct {
	// Threshold is how many consecutive failures of a liveness or stream
	// probe raise an alert. The other kinds alert on the first failure.
	Threshold       int `yaml:"threshold"`
	CooldownMinutes int `yaml:"cooldown_minutes"`
	// Language of the alert text: "zh" or "en".
	Language           string `yaml:"language"`
	DingtalkWebhookURL string `yaml:"dingtalk_webhook_url"`
	DingtalkSecret     string `yaml:"dingtalk_secret"`
}

// Channel is one upstream endpoint that speaks the Anthropic Messages API.
type Channel struct {
	// ID names the channel in the store and the API; it must not change once
	// results exist for it.
	ID   string `yaml:"id"`
	Name string `yaml:"name"`
	// BaseURL is the endpoint without the /v1/messages path.
	BaseURL string `yaml:"base_url"`
	APIKey  string `yaml:"api_key"`
	// Auth says how the key is sent: "x-api-key" (default) or "bearer".
	Auth string `yaml:"auth"`
	// Headers are sent with every request, after the built-in ones.
	Headers map[string]string `yaml:"headers"`
	// AnthropicVersion is the anthropic-version header; empty means 2023-06-01.
	AnthropicVersion string `yaml:"anthropic_version"`
	// Cache says the endpoint forwards cache_control unchanged, so the cache
	// probe applies. A gateway that converts the request does not.
	Cache *bool `yaml:"cache"`
	// SignatureCheck turns on the forged thinking signature replay. It sends a
	// request the upstream must answer with a 400; behind a gateway that
	// disables channels on a 400, leave it off.
	SignatureCheck bool    `yaml:"signature_check"`
	Disabled       bool    `yaml:"disabled"`
	Models         []Model `yaml:"models"`
}

// Model is one model a channel serves.
type Model struct {
	// Name is the name the board groups by across channels.
	Name string `yaml:"name"`
	// Upstream is the name sent to this channel; empty means Name.
	Upstream string `yaml:"upstream"`
}

// UnmarshalYAML accepts a model written as a plain name or as a mapping.
func (m *Model) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.ScalarNode {
		m.Name = node.Value
		return nil
	}
	type plain Model
	return node.Decode((*plain)(m))
}

// UpstreamName is the model name the channel receives.
func (m Model) UpstreamName() string {
	if m.Upstream != "" {
		return m.Upstream
	}
	return m.Name
}

// CacheEnabled says whether the cache probe applies to the channel.
func (c Channel) CacheEnabled() bool {
	return c.Cache == nil || *c.Cache
}

// Interval is how often a kind runs for one channel and model; 0 means off.
func (p Probe) Interval(kind string) time.Duration {
	seconds := 0
	switch kind {
	case KindLiveness:
		seconds = p.LivenessIntervalSeconds
	case KindStream:
		seconds = p.StreamIntervalSeconds
	case KindAuthenticity:
		seconds = p.AuthenticityIntervalSeconds
	case KindRecall:
		seconds = p.RecallIntervalSeconds
	case KindCache:
		seconds = p.CacheIntervalSeconds
	case KindEffort:
		seconds = p.EffortIntervalSeconds
	}
	return time.Duration(seconds) * time.Second
}

// Tick is how often the scheduler looks for due probes: the shortest interval
// of the kinds that are on, and at most a minute.
func (p Probe) Tick() time.Duration {
	tick := time.Minute
	for _, kind := range Kinds {
		if interval := p.Interval(kind); interval > 0 && interval < tick {
			tick = interval
		}
	}
	return tick
}

// OffKinds lists the kinds whose interval is 0.
func (p Probe) OffKinds() []string {
	off := make([]string, 0)
	for _, kind := range Kinds {
		if p.Interval(kind) <= 0 {
			off = append(off, kind)
		}
	}
	return off
}

// Default returns the configuration used for every field a file leaves out.
func Default() Config {
	return Config{
		Server:   Server{Listen: ":8787"},
		Database: Database{Path: "data/channel-probe.db", RetentionDays: 14},
		Probe: Probe{
			LivenessIntervalSeconds:     180,
			StreamIntervalSeconds:       1800,
			AuthenticityIntervalSeconds: 86400,
			RecallIntervalSeconds:       86400,
			CacheIntervalSeconds:        86400,
			EffortIntervalSeconds:       86400,
			RetryIntervalSeconds:        1800,
			Concurrency:                 4,
			SlowFirstTokenMs:            10000,
			StallGapMs:                  3000,
			RequestTimeoutSeconds:       180,
		},
		Alert: Alert{Threshold: 2, CooldownMinutes: 60, Language: "zh"},
	}
}

var envReference = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// Load reads a configuration file. ${NAME} in the file is replaced with the
// environment variable NAME, so keys can stay out of the file.
func Load(path string) (Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	return Parse(raw, os.Getenv)
}

// Parse reads a configuration from YAML, taking ${NAME} from getenv.
func Parse(raw []byte, getenv func(string) string) (Config, error) {
	var missing []string
	lines := strings.Split(string(raw), "\n")
	for i, line := range lines {
		// A commented-out line may name a variable that is not set.
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		lines[i] = envReference.ReplaceAllStringFunc(line, func(reference string) string {
			name := envReference.FindStringSubmatch(reference)[1]
			value := getenv(name)
			if value == "" {
				missing = append(missing, name)
			}
			return value
		})
	}
	expanded := strings.Join(lines, "\n")
	if len(missing) > 0 {
		return Config{}, fmt.Errorf("environment variables are not set: %s", strings.Join(missing, ", "))
	}
	cfg := Default()
	if err := yaml.Unmarshal([]byte(expanded), &cfg); err != nil {
		return Config{}, err
	}
	if err := cfg.normalize(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

var channelID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// normalize brings every number into its valid range, so a value in the file
// can not stall the scheduler or flood an upstream, and rejects a file that
// names no usable channel.
func (c *Config) normalize() error {
	c.Server.AccessToken = strings.TrimSpace(c.Server.AccessToken)
	if c.Server.AccessToken == "" {
		return errors.New("server.access_token is required")
	}
	if strings.TrimSpace(c.Server.Listen) == "" {
		c.Server.Listen = ":8787"
	}
	if strings.TrimSpace(c.Database.Path) == "" {
		c.Database.Path = "data/channel-probe.db"
	}
	// The settings of the file are a starting point, like its channels: they
	// are stored when the service holds none, and changed on the board page
	// after that. A value out of range is brought into it.
	settings := c.Settings()
	settings.Clamp()
	c.Apply(settings)

	// Channels in the file are optional: they are stored once, when the
	// service holds no channel yet, and managed on the board page after that.
	seen := make(map[string]bool, len(c.Channels))
	for i := range c.Channels {
		if err := c.Channels[i].Normalize(); err != nil {
			return fmt.Errorf("channels[%d]: %w", i, err)
		}
		if seen[c.Channels[i].ID] {
			return fmt.Errorf("channels[%d]: id %q is used twice", i, c.Channels[i].ID)
		}
		seen[c.Channels[i].ID] = true
	}
	return nil
}

// Normalize trims a channel, fills what may be left out and reports what is
// wrong with it in words a person adding a channel can act on. The
// configuration file and the board page both check a channel with it.
func (ch *Channel) Normalize() error {
	ch.ID = strings.TrimSpace(ch.ID)
	if !channelID.MatchString(ch.ID) {
		return fmt.Errorf("id %q: use 1 to 64 letters, digits, dots, dashes or underscores, starting with a letter or digit", ch.ID)
	}
	ch.Name = strings.TrimSpace(ch.Name)
	if ch.Name == "" {
		ch.Name = ch.ID
	}
	ch.BaseURL = strings.TrimRight(strings.TrimSpace(ch.BaseURL), "/")
	ch.BaseURL = strings.TrimSuffix(ch.BaseURL, "/v1/messages")
	if !strings.HasPrefix(ch.BaseURL, "http://") && !strings.HasPrefix(ch.BaseURL, "https://") {
		return errors.New("base_url must start with http:// or https://")
	}
	ch.APIKey = strings.TrimSpace(ch.APIKey)
	if ch.APIKey == "" {
		return errors.New("api_key is required")
	}
	ch.Auth = strings.ToLower(strings.TrimSpace(ch.Auth))
	switch ch.Auth {
	case "":
		ch.Auth = "x-api-key"
	case "x-api-key", "bearer":
	default:
		return errors.New("auth must be x-api-key or bearer")
	}
	ch.AnthropicVersion = strings.TrimSpace(ch.AnthropicVersion)
	if ch.AnthropicVersion == "" {
		ch.AnthropicVersion = "2023-06-01"
	}
	for name, value := range ch.Headers {
		if strings.TrimSpace(name) == "" || strings.ContainsAny(name+value, "\r\n") {
			return errors.New("headers: a header name is empty or holds a line break")
		}
	}
	if len(ch.Models) == 0 {
		return errors.New("at least one model is required")
	}
	if len(ch.Models) > 100 {
		return errors.New("at most 100 models per channel")
	}
	names := make(map[string]bool, len(ch.Models))
	for j := range ch.Models {
		m := &ch.Models[j]
		m.Name = strings.TrimSpace(m.Name)
		m.Upstream = strings.TrimSpace(m.Upstream)
		if m.Name == "" {
			return fmt.Errorf("models[%d] has no name", j)
		}
		if len(m.Name) > 128 || len(m.Upstream) > 128 {
			return fmt.Errorf("model %q: a model name is at most 128 characters", m.Name)
		}
		if names[m.Name] {
			return fmt.Errorf("model %q is listed twice", m.Name)
		}
		names[m.Name] = true
		if m.Upstream == m.Name {
			m.Upstream = ""
		}
	}
	return nil
}
