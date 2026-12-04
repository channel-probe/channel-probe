// Package board builds the probe board: one section per model, with every
// channel that serves the model under it.
package board

import (
	"slices"
	"sort"
	"strings"

	"github.com/channel-probe/channel-probe/internal/config"
	"github.com/channel-probe/channel-probe/internal/probe"
	"github.com/channel-probe/channel-probe/internal/scheduler"
	"github.com/channel-probe/channel-probe/internal/store"
)

// StatusPending marks a row or model that has no probe result yet.
const StatusPending = "pending"

// Board is what the board page shows for one time window.
type Board struct {
	GeneratedAt int64    `json:"generated_at"`
	WindowHours int      `json:"window_hours"`
	Kinds       []string `json:"kinds"`
	OffKinds    []string `json:"off_kinds"`
	Models      []*Model `json:"models"`
	// Suppliers are the same rows grouped the other way: one entry per
	// channel, with every model it serves under it.
	Suppliers []*Supplier `json:"suppliers"`
}

// Timing is the availability and stream timing of a window. Runs counts the
// liveness and stream runs that reached a verdict.
type Timing struct {
	Runs           int     `json:"runs"`
	RunsPassed     int     `json:"runs_passed"`
	FirstTextP50Ms int64   `json:"first_text_p50_ms"`
	FirstTextP95Ms int64   `json:"first_text_p95_ms"`
	OutputSpeed    float64 `json:"output_speed"`
}

// Model sums up every channel that serves one model.
type Model struct {
	Model  string `json:"model"`
	Status string `json:"status"`
	// Channels is the number of rows; the four counts below add up to it.
	Channels     int `json:"channels"`
	Passed       int `json:"passed"`
	Failed       int `json:"failed"`
	Inconclusive int `json:"inconclusive"`
	Pending      int `json:"pending"`
	Timing
	Rows []*Row `json:"rows"`
}

// Supplier sums up every model one channel serves. A supplier is a channel:
// one upstream endpoint with its own key.
type Supplier struct {
	ChannelID   string `json:"channel_id"`
	ChannelName string `json:"channel_name"`
	Status      string `json:"status"`
	// Models is the number of rows; the four counts below add up to it.
	Models       int `json:"models"`
	Passed       int `json:"passed"`
	Failed       int `json:"failed"`
	Inconclusive int `json:"inconclusive"`
	Pending      int `json:"pending"`
	Timing
	Rows []*Row `json:"rows"`
}

// summary is what a group of rows adds up to, whichever way they are
// grouped: how many rows have each status, the status of the group and its
// timing over every sample of its rows.
type summary struct {
	rows, passed, failed, inconclusive, pending int
	status                                      string
	timing                                      Timing
}

// summarize adds up rows whose own status and timing are already set.
func summarize(rows []*Row) summary {
	var s summary
	var firstText []int64
	var outputTokens, outputMs int64
	runs, runsPassed := 0, 0
	for _, row := range rows {
		s.rows++
		switch row.Status {
		case probe.StatusPass:
			s.passed++
		case probe.StatusFail:
			s.failed++
		case probe.StatusInconclusive:
			s.inconclusive++
		default:
			s.pending++
		}
		runs += row.Runs
		runsPassed += row.RunsPassed
		firstText = append(firstText, row.firstText...)
		outputTokens += row.outputTokens
		outputMs += row.outputMs
	}
	s.timing = timing(runs, runsPassed, firstText, outputTokens, outputMs)
	switch {
	case s.failed > 0:
		s.status = probe.StatusFail
	case s.inconclusive > 0:
		s.status = probe.StatusInconclusive
	case s.passed > 0:
		s.status = probe.StatusPass
	default:
		s.status = StatusPending
	}
	return s
}

// Row is one channel serving one model.
type Row struct {
	ChannelID     string `json:"channel_id"`
	ChannelName   string `json:"channel_name"`
	Model         string `json:"model"`
	UpstreamModel string `json:"upstream_model"`
	Status        string `json:"status"`
	Timing
	// FailedKinds are the probe kinds whose latest result is a failure.
	FailedKinds []string               `json:"failed_kinds"`
	Kinds       map[string]store.State `json:"kinds"`
	// Origin is what answered the row in the window: one origin,
	// probe.OriginMixed when more than one did, "" when no run was answered.
	// Origins counts the runs each of them answered, most runs first.
	Origin  string        `json:"origin"`
	Origins []OriginShare `json:"origins"`

	firstText    []int64
	outputTokens int64
	outputMs     int64
}

// OriginShare is how many runs of a row one origin answered in the window.
type OriginShare struct {
	Origin    string `json:"origin"`
	Runs      int    `json:"runs"`
	LastRunAt int64  `json:"last_run_at"`
}

type rowKey struct{ channelID, model string }

// Build puts the latest states, the run counts and the stream samples of a
// window on the board of a configuration. Only channels and models still in
// the configuration appear; results of removed ones stay in the store.
func Build(cfg config.Config, states []store.State, counts []store.RunCount, samples []store.StreamSample, origins []store.OriginCount, windowHours int, now int64) Board {
	board := Board{GeneratedAt: now, WindowHours: windowHours, Kinds: config.Kinds, OffKinds: cfg.Probe.OffKinds(), Models: make([]*Model, 0), Suppliers: make([]*Supplier, 0)}
	rows := make(map[rowKey]*Row)
	models := make(map[string]*Model)
	suppliers := make(map[string]*Supplier)
	for _, target := range scheduler.Targets(cfg) {
		row := &Row{
			ChannelID:     target.Channel.ID,
			ChannelName:   target.Channel.Name,
			Model:         target.Model.Name,
			UpstreamModel: target.Model.UpstreamName(),
			Status:        StatusPending,
			FailedKinds:   make([]string, 0),
			Kinds:         make(map[string]store.State),
			Origins:       make([]OriginShare, 0),
		}
		rows[rowKey{row.ChannelID, row.Model}] = row
		model := models[row.Model]
		if model == nil {
			model = &Model{Model: row.Model, Rows: make([]*Row, 0)}
			models[row.Model] = model
			board.Models = append(board.Models, model)
		}
		model.Rows = append(model.Rows, row)
		supplier := suppliers[row.ChannelID]
		if supplier == nil {
			supplier = &Supplier{ChannelID: row.ChannelID, ChannelName: row.ChannelName, Rows: make([]*Row, 0)}
			suppliers[row.ChannelID] = supplier
			board.Suppliers = append(board.Suppliers, supplier)
		}
		supplier.Rows = append(supplier.Rows, row)
	}

	for _, state := range states {
		row := rows[rowKey{state.ChannelID, state.Model}]
		// A kind that is turned off keeps its last state in the store, but the
		// board shows it as off instead of as a stale result.
		if row == nil || slices.Contains(board.OffKinds, state.Kind) || state.Status == "" {
			continue
		}
		row.Kinds[state.Kind] = state
	}
	for _, count := range counts {
		row := rows[rowKey{count.ChannelID, count.Model}]
		if row == nil || count.Status == probe.StatusInconclusive {
			continue
		}
		if count.Kind != config.KindLiveness && count.Kind != config.KindStream {
			continue
		}
		row.Runs += count.Runs
		if count.Status == probe.StatusPass {
			row.RunsPassed += count.Runs
		}
	}
	for _, sample := range samples {
		row := rows[rowKey{sample.ChannelID, sample.Model}]
		if row == nil {
			continue
		}
		row.firstText = append(row.firstText, sample.FirstTextMs)
		if sample.TotalMs > sample.FirstTextMs {
			row.outputTokens += int64(sample.OutputTokens)
			row.outputMs += sample.TotalMs - sample.FirstTextMs
		}
	}

	for _, origin := range origins {
		if row := rows[rowKey{origin.ChannelID, origin.Model}]; row != nil {
			row.Origins = append(row.Origins, OriginShare{Origin: origin.Origin, Runs: origin.Runs, LastRunAt: origin.LastRunAt})
		}
	}

	for _, row := range rows {
		sort.SliceStable(row.Origins, func(i, j int) bool {
			a, b := row.Origins[i], row.Origins[j]
			if a.Runs != b.Runs {
				return a.Runs > b.Runs
			}
			return a.Origin < b.Origin
		})
		switch len(row.Origins) {
		case 0:
		case 1:
			row.Origin = row.Origins[0].Origin
		default:
			row.Origin = probe.OriginMixed
		}
		row.Status = rowStatus(row.Kinds)
		for _, kind := range config.Kinds {
			if row.Kinds[kind].Status == probe.StatusFail {
				row.FailedKinds = append(row.FailedKinds, kind)
			}
		}
		row.Timing = timing(row.Runs, row.RunsPassed, row.firstText, row.outputTokens, row.outputMs)
	}

	// Both groupings add up the same rows with the same function, so their
	// counts and timings can not disagree.
	for _, supplier := range board.Suppliers {
		s := summarize(supplier.Rows)
		supplier.Models, supplier.Passed, supplier.Failed, supplier.Inconclusive, supplier.Pending = s.rows, s.passed, s.failed, s.inconclusive, s.pending
		supplier.Status, supplier.Timing = s.status, s.timing
		// Under a supplier the rows are its models: what needs attention
		// first, then by model name.
		sort.SliceStable(supplier.Rows, func(i, j int) bool {
			a, b := supplier.Rows[i], supplier.Rows[j]
			if rank(a.Status) != rank(b.Status) {
				return rank(a.Status) < rank(b.Status)
			}
			return a.Model < b.Model
		})
	}
	sort.SliceStable(board.Suppliers, func(i, j int) bool {
		a, b := board.Suppliers[i], board.Suppliers[j]
		if rank(a.Status) != rank(b.Status) {
			return rank(a.Status) < rank(b.Status)
		}
		return a.ChannelID < b.ChannelID
	})

	for _, model := range board.Models {
		s := summarize(model.Rows)
		model.Channels, model.Passed, model.Failed, model.Inconclusive, model.Pending = s.rows, s.passed, s.failed, s.inconclusive, s.pending
		model.Status, model.Timing = s.status, s.timing
		sort.SliceStable(model.Rows, func(i, j int) bool {
			a, b := model.Rows[i], model.Rows[j]
			if rank(a.Status) != rank(b.Status) {
				return rank(a.Status) < rank(b.Status)
			}
			return a.ChannelID < b.ChannelID
		})
	}
	sort.SliceStable(board.Models, func(i, j int) bool {
		a, b := board.Models[i], board.Models[j]
		if rank(a.Status) != rank(b.Status) {
			return rank(a.Status) < rank(b.Status)
		}
		return strings.Compare(a.Model, b.Model) < 0
	})
	return board
}

// rowStatus is the worst latest result of a row: a failure of any kind fails
// the row, and a row without results is pending.
func rowStatus(kinds map[string]store.State) string {
	status := StatusPending
	for _, state := range kinds {
		switch {
		case state.Status == probe.StatusFail:
			return probe.StatusFail
		case state.Status == probe.StatusInconclusive:
			status = probe.StatusInconclusive
		case state.Status == probe.StatusPass && status == StatusPending:
			status = probe.StatusPass
		}
	}
	return status
}

// rank orders statuses for the board: what needs attention comes first.
func rank(status string) int {
	switch status {
	case probe.StatusFail:
		return 0
	case probe.StatusInconclusive:
		return 1
	case probe.StatusPass:
		return 2
	}
	return 3
}

func timing(runs int, passed int, firstText []int64, outputTokens int64, outputMs int64) Timing {
	t := Timing{Runs: runs, RunsPassed: passed}
	if len(firstText) > 0 {
		sorted := slices.Clone(firstText)
		slices.Sort(sorted)
		t.FirstTextP50Ms = sorted[(len(sorted)-1)/2]
		t.FirstTextP95Ms = sorted[(len(sorted)-1)*95/100]
	}
	if outputMs > 0 {
		t.OutputSpeed = float64(outputTokens) * 1000 / float64(outputMs)
	}
	return t
}
