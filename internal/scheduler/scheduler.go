// Package scheduler decides which probes are due, runs them and decides which
// results are worth an alert. It records results only: a probe never changes
// anything on a channel.
package scheduler

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/channel-probe/channel-probe/internal/config"
	"github.com/channel-probe/channel-probe/internal/probe"
	"github.com/channel-probe/channel-probe/internal/store"
)

// baselineMaxAge is how old another channel's input token count may be and
// still serve as the baseline of the authenticity probe.
const baselineMaxAge = 7 * 24 * time.Hour

// ErrBusy says a manual probe round is already running.
var ErrBusy = errors.New("a manual probe round is already running")

// Target is one channel and model a probe runs against.
type Target struct {
	Channel config.Channel
	Model   config.Model
}

// Job is one probe to run now.
type Job struct {
	Target Target
	Kind   string
	State  store.State
}

// Filter narrows a manual probe round; an empty field does not filter.
type Filter struct {
	ChannelID string
	Model     string
	Kind      string
}

// Alerter sends the findings of one round.
type Alerter interface {
	Send(ctx context.Context, findings []Finding) error
}

// Finding is one result worth an alert: a failed probe, or a channel and model
// answered by an origin they have not shown before. For the latter NewOrigin
// is set and KnownOrigins lists what they showed until now.
type Finding struct {
	ChannelID    string
	ChannelName  string
	Model        string
	State        store.State
	NewOrigin    string
	KnownOrigins []string
}

// Scheduler runs the probes of a configuration.
type Scheduler struct {
	// mu guards cfg: its settings change when they are saved on the board
	// page.
	mu     sync.RWMutex
	cfg    config.Config
	store  *store.Store
	client *http.Client
	// alerts builds the sender of a round from the alert settings in force;
	// it returns nil when alerts go nowhere.
	alerts func(config.Alert) Alerter
	// wake tells Run that the settings changed, so it picks up a new tick.
	wake chan struct{}
	now  func() time.Time
	// round serializes rounds, so a manual round and a scheduled one never
	// probe the same pair at once.
	round  sync.Mutex
	manual sync.Mutex
}

// New returns a scheduler. alerts builds the alert sender from the alert
// settings and may be nil. The channels of cfg are not used: every round
// reads the stored channels.
func New(cfg config.Config, st *store.Store, client *http.Client, alerts func(config.Alert) Alerter) *Scheduler {
	if alerts == nil {
		alerts = func(config.Alert) Alerter { return nil }
	}
	return &Scheduler{cfg: cfg, store: st, client: client, alerts: alerts, wake: make(chan struct{}, 1), now: time.Now}
}

// Settings returns the settings in force.
func (s *Scheduler) Settings() config.Settings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg.Settings()
}

// SetSettings puts new settings in force. A round that is running finishes
// with the settings it started with; the next one uses the new ones.
func (s *Scheduler) SetSettings(settings config.Settings) {
	s.mu.Lock()
	s.cfg.Apply(settings)
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// current returns the configuration with the settings in force.
func (s *Scheduler) current() config.Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg
}

// Config returns the settings of the service with the channels as they are
// stored now, so a channel added or changed on the board page is probed from
// the next round on.
func (s *Scheduler) Config(ctx context.Context) (config.Config, error) {
	channels, err := s.store.ProbeChannels(ctx)
	if err != nil {
		return config.Config{}, err
	}
	cfg := s.current()
	cfg.Channels = channels
	return cfg, nil
}

// ProbeOnce sends the liveness request to a channel that may not be stored
// yet, on the first model the liveness probe would use, and returns the
// verdict with what was sent. Nothing is recorded.
func (s *Scheduler) ProbeOnce(ctx context.Context, channel config.Channel) (probe.Outcome, *probe.Trace, string) {
	names := make([]string, 0, len(channel.Models))
	for _, model := range channel.Models {
		names = append(names, model.UpstreamName())
	}
	model := names[max(probe.LivenessModel(names), 0)]
	trace := &probe.Trace{}
	send := probe.NewSender(s.client, probe.Endpoint{
		BaseURL:          channel.BaseURL,
		APIKey:           channel.APIKey,
		Auth:             channel.Auth,
		AnthropicVersion: channel.AnthropicVersion,
		Headers:          channel.Headers,
	}, time.Duration(s.current().Probe.RequestTimeoutSeconds)*time.Second, trace)
	return probe.Liveness(ctx, send, trace, probe.Target{Model: model}), trace, model
}

// Targets lists every enabled channel and model pair of the configuration.
func Targets(cfg config.Config) []Target {
	targets := make([]Target, 0)
	for _, channel := range cfg.Channels {
		if channel.Disabled {
			continue
		}
		for _, model := range channel.Models {
			targets = append(targets, Target{Channel: channel, Model: model})
		}
	}
	return targets
}

// KindsFor lists the probe kinds that apply to a target. The liveness probe
// runs on one model per channel, the cheapest one; the cache probe needs the
// channel to forward cache_control.
func KindsFor(target Target) []string {
	names := make([]string, 0, len(target.Channel.Models))
	for _, model := range target.Channel.Models {
		names = append(names, model.UpstreamName())
	}
	liveness := probe.LivenessModel(names)
	kinds := make([]string, 0, len(config.Kinds))
	for _, kind := range config.Kinds {
		switch kind {
		case config.KindLiveness:
			if liveness < 0 || target.Channel.Models[liveness].Name != target.Model.Name {
				continue
			}
		case config.KindCache:
			if !target.Channel.CacheEnabled() {
				continue
			}
		}
		kinds = append(kinds, kind)
	}
	return kinds
}

type stateKey struct{ channelID, model, kind string }

// Due returns the probes to run now, oldest first. force runs every probe that
// matches filter whether or not its interval has passed.
func Due(cfg config.Config, states []store.State, filter Filter, force bool, now time.Time) []Job {
	known := make(map[stateKey]store.State, len(states))
	for _, state := range states {
		known[stateKey{state.ChannelID, state.Model, state.Kind}] = state
	}
	jobs := make([]Job, 0)
	for _, target := range Targets(cfg) {
		if filter.ChannelID != "" && target.Channel.ID != filter.ChannelID {
			continue
		}
		if filter.Model != "" && target.Model.Name != filter.Model {
			continue
		}
		for _, kind := range KindsFor(target) {
			if filter.Kind != "" && kind != filter.Kind {
				continue
			}
			interval := cfg.Probe.Interval(kind)
			if interval <= 0 {
				continue
			}
			state, ok := known[stateKey{target.Channel.ID, target.Model.Name, kind}]
			if !ok {
				state = store.State{ChannelID: target.Channel.ID, Model: target.Model.Name, Kind: kind}
			}
			// A run without a verdict, or one the upstream answered with 429,
			// is tried again sooner than a daily interval.
			if state.Status == probe.StatusInconclusive || state.Reason == probe.ReasonRateLimited {
				interval = min(interval, time.Duration(cfg.Probe.RetryIntervalSeconds)*time.Second)
			}
			// Half a tick of slack keeps a probe on its interval although
			// ticks do not land on exact multiples of it.
			if !force && now.Unix()-state.LastRunAt < int64((interval-cfg.Probe.Tick()/2).Seconds()) {
				continue
			}
			jobs = append(jobs, Job{Target: target, Kind: kind, State: state})
		}
	}
	sort.SliceStable(jobs, func(i, j int) bool { return jobs[i].State.LastRunAt < jobs[j].State.LastRunAt })
	return jobs
}

// RunJob runs one probe with the settings of cfg and returns the state it
// leaves and the run to store. alert is true when the result should be sent
// as an alert.
func (s *Scheduler) RunJob(ctx context.Context, cfg config.Config, job Job) (state store.State, run store.Run, alert bool) {
	now := s.now()
	state = job.State
	trace := &probe.Trace{}
	channel := job.Target.Channel
	send := probe.NewSender(s.client, probe.Endpoint{
		BaseURL:          channel.BaseURL,
		APIKey:           channel.APIKey,
		Auth:             channel.Auth,
		AnthropicVersion: channel.AnthropicVersion,
		Headers:          channel.Headers,
	}, time.Duration(cfg.Probe.RequestTimeoutSeconds)*time.Second, trace)
	target := probe.Target{Model: job.Target.Model.UpstreamName()}
	family := probe.Family(target.Model)

	var outcome probe.Outcome
	switch job.Kind {
	case config.KindLiveness:
		outcome = probe.Liveness(ctx, send, trace, target)
	case config.KindStream:
		outcome = probe.Stream(ctx, send, trace, target, probe.Limits{SlowFirstTokenMs: cfg.Probe.SlowFirstTokenMs, StallGapMs: cfg.Probe.StallGapMs})
	case config.KindAuthenticity:
		// The expected input token count is the smallest another channel
		// measured for the same model, so a channel that adds content from its
		// first probe on is still found; with no other channel it is the count
		// of this channel's own first passing run.
		baseline := state.BaselineInputTokens
		peer, err := s.store.MinPeerInputTokens(ctx, job.Kind, family, channel.ID, now.Add(-baselineMaxAge).Unix())
		if err == nil && peer > 0 && (baseline == 0 || peer < baseline) {
			baseline = peer
		}
		outcome = probe.Authenticity(ctx, send, trace, target, baseline, channel.SignatureCheck)
		if outcome.Status == probe.StatusPass && state.BaselineInputTokens == 0 {
			state.BaselineInputTokens = outcome.Metrics.InputTokens
		}
	case config.KindRecall:
		outcome = probe.Recall(ctx, send, trace, target, strings.ToUpper(probe.NewID("")[:8]))
	case config.KindCache:
		outcome = probe.Cache(ctx, send, trace, target, probe.NewID("")[:12])
	}

	state.Family = family
	state.Status = outcome.Status
	state.Reason = outcome.Reason
	state.Detail = clip(outcome.Detail, 500)
	state.Metrics = outcome.Metrics
	state.LastRunAt = now.Unix()
	state.LastRunID = probe.NewID("r_")
	switch outcome.Status {
	case probe.StatusPass:
		state.ConsecutiveFailures = 0
		state.LastPassAt = now.Unix()
	case probe.StatusFail:
		state.ConsecutiveFailures++
	}
	run = store.Run{
		RunID:         state.LastRunID,
		RunAt:         now.Unix(),
		ChannelID:     channel.ID,
		ChannelName:   channel.Name,
		Model:         job.Target.Model.Name,
		UpstreamModel: target.Model,
		Kind:          job.Kind,
		Status:        state.Status,
		Reason:        state.Reason,
		Detail:        state.Detail,
		Metrics:       state.Metrics,
		Origin:        trace.Origin(),
		Checks:        trace.Checks,
		Requests:      trace.Requests,
	}

	// One slow or failed short probe is noise; a failed check of what the
	// channel serves is a finding on its own.
	threshold := 1
	if job.Kind == config.KindLiveness || job.Kind == config.KindStream {
		threshold = cfg.Alert.Threshold
	}
	cooledDown := now.Unix()-state.LastAlertAt >= int64(cfg.Alert.CooldownMinutes)*60
	// An upstream out of capacity fails the probe and lowers availability, but
	// it sends no alert: it is load on the upstream, not a fault to act on.
	alert = outcome.Status == probe.StatusFail && outcome.Reason != probe.ReasonRateLimited && state.ConsecutiveFailures >= threshold && cooledDown
	if alert {
		state.LastAlertAt = now.Unix()
	}
	return state, run, alert
}

func clip(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit]) + "..."
}

// Summary counts what one round did.
type Summary struct {
	Probed, Passed, Failed, Inconclusive, Alerted int
}

// runRound reads the latest states, runs every probe that is due (or, with
// force, every probe matching filter) with the configured concurrency, stores
// every result and sends one alert for all new findings. Rounds run one at a
// time, and each reads the states only once it holds the lock, so it never
// starts from the counters of a round that was still running.
func (s *Scheduler) runRound(ctx context.Context, filter Filter, force bool) Summary {
	s.round.Lock()
	defer s.round.Unlock()
	summary := Summary{}
	cfg, err := s.Config(ctx)
	if err != nil {
		slog.Error("failed to read the channels", "error", err)
		return summary
	}
	states, err := s.store.States(ctx)
	if err != nil {
		slog.Error("failed to read probe states", "error", err)
		return summary
	}
	jobs := Due(cfg, states, filter, force, s.now())
	if len(jobs) == 0 {
		return summary
	}
	queue := make(chan Job)
	var mu sync.Mutex
	findings := make([]Finding, 0)
	var workers sync.WaitGroup
	for range min(cfg.Probe.Concurrency, len(jobs)) {
		workers.Go(func() {
			for job := range queue {
				if ctx.Err() != nil {
					continue
				}
				state, run, alert := s.RunJob(ctx, cfg, job)
				if ctx.Err() != nil {
					// The run was cut short; its verdict is not a finding.
					continue
				}
				// An origin the pair has not shown before is a finding: the
				// upstream changed what it serves. The first origin of a pair
				// has nothing to differ from. Reading the known origins and
				// saving the run happen under one lock, so of two probes that
				// see the same change in a round the second finds it stored
				// and only the first reports it.
				mu.Lock()
				var known []string
				if run.Origin != "" {
					origins, err := s.store.KnownOrigins(ctx, run.ChannelID, run.Model)
					if err != nil {
						slog.Error("failed to read the known origins", "channel", run.ChannelID, "model", run.Model, "error", err)
					}
					known = origins
				}
				// The store outlives the round: a result is saved even when
				// the round is cancelled right after the probe returned.
				if err := s.store.SaveResult(context.WithoutCancel(ctx), state, run); err != nil {
					slog.Error("failed to save a probe result", "channel", state.ChannelID, "model", state.Model, "kind", state.Kind, "error", err)
				}
				summary.Probed++
				switch state.Status {
				case probe.StatusPass:
					summary.Passed++
				case probe.StatusFail:
					summary.Failed++
				default:
					summary.Inconclusive++
				}
				if alert {
					findings = append(findings, Finding{ChannelID: run.ChannelID, ChannelName: run.ChannelName, Model: run.Model, State: state})
				}
				if len(known) > 0 && !slices.Contains(known, run.Origin) {
					findings = append(findings, Finding{ChannelID: run.ChannelID, ChannelName: run.ChannelName, Model: run.Model, State: state, NewOrigin: run.Origin, KnownOrigins: known})
				}
				mu.Unlock()
			}
		})
	}
	for _, job := range jobs {
		queue <- job
	}
	close(queue)
	workers.Wait()

	summary.Alerted = len(findings)
	alerter := s.alerts(cfg.Alert)
	if len(findings) > 0 && alerter != nil {
		slices.SortStableFunc(findings, func(a, b Finding) int {
			return strings.Compare(a.ChannelID+"\x00"+a.Model+"\x00"+a.State.Kind, b.ChannelID+"\x00"+b.Model+"\x00"+b.State.Kind)
		})
		if err := alerter.Send(context.WithoutCancel(ctx), findings); err != nil {
			slog.Error("failed to send the probe alert", "error", err)
		}
	}
	return summary
}

// Tick runs every probe that is due now and removes results past retention.
func (s *Scheduler) Tick(ctx context.Context) Summary {
	now := s.now()
	retention := time.Duration(s.current().Database.RetentionDays) * 24 * time.Hour
	if err := s.store.DeleteBefore(ctx, now.Add(-retention).Unix()); err != nil {
		slog.Error("failed to remove old probe results", "error", err)
	}
	return s.runRound(ctx, Filter{}, false)
}

// Run probes on every tick until ctx ends. The first round starts at once.
// The tick follows the settings in force: when they change, the next round
// starts at once and the wait after it uses the new tick.
func (s *Scheduler) Run(ctx context.Context) {
	for {
		summary := s.Tick(ctx)
		if summary.Probed > 0 {
			slog.Info("probe round finished", "probed", summary.Probed, "passed", summary.Passed, "failed", summary.Failed, "inconclusive", summary.Inconclusive, "alerted", summary.Alerted)
		}
		timer := time.NewTimer(s.current().Probe.Tick())
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-s.wake:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// Trigger starts a manual round of every probe matching filter, due or not,
// and returns how many probes it queued. The round runs in the background and
// ends with ctx. It returns ErrBusy while an earlier manual round is running.
func (s *Scheduler) Trigger(ctx context.Context, filter Filter) (int, error) {
	if !s.manual.TryLock() {
		return 0, ErrBusy
	}
	cfg, err := s.Config(ctx)
	if err != nil {
		s.manual.Unlock()
		return 0, err
	}
	states, err := s.store.States(ctx)
	if err != nil {
		s.manual.Unlock()
		return 0, err
	}
	queued := len(Due(cfg, states, filter, true, s.now()))
	go func() {
		defer s.manual.Unlock()
		summary := s.runRound(ctx, filter, true)
		slog.Info("manual probe round finished", "probed", summary.Probed, "passed", summary.Passed, "failed", summary.Failed, "inconclusive", summary.Inconclusive)
	}()
	return queued, nil
}
