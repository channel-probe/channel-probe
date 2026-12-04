// Package server serves the probe board page and its API.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/channel-probe/channel-probe/internal/board"
	"github.com/channel-probe/channel-probe/internal/config"
	"github.com/channel-probe/channel-probe/internal/scheduler"
	"github.com/channel-probe/channel-probe/internal/store"
)

// Server answers the board API from a store and starts manual probe rounds.
type Server struct {
	cfg       config.Config
	store     *store.Store
	scheduler *scheduler.Scheduler
	// background is the context manual probe rounds run in; it ends when the
	// service stops, not when the request that started the round returns.
	background context.Context
	web        fs.FS
	// newAlerter builds the sender a test alert goes through, the same way
	// the scheduler builds the sender of a round.
	newAlerter func(config.Alert) scheduler.Alerter
}

// New returns a server. web holds the static board page; background bounds
// the manual probe rounds the server starts; newAlerter builds the sender of
// a test alert. cfg gives the settings that stay in the file: the settings
// that can be changed are read from the scheduler.
func New(background context.Context, cfg config.Config, st *store.Store, sched *scheduler.Scheduler, web fs.FS, newAlerter func(config.Alert) scheduler.Alerter) *Server {
	return &Server{cfg: cfg, store: st, scheduler: sched, background: background, web: web, newAlerter: newAlerter}
}

// Handler returns the routes of the service.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	// Who may do what. A viewer reads the board and the runs behind it. An
	// admin also starts probes, which cost money, sees and changes channels
	// and settings, which say where requests go, and issues tokens.
	mux.Handle("GET /api/me", s.viewer(s.getMe))
	mux.Handle("GET /api/board", s.viewer(s.getBoard))
	mux.Handle("GET /api/runs", s.viewer(s.listRuns))
	mux.Handle("GET /api/runs/{id}", s.viewer(s.getRun))
	mux.Handle("POST /api/probe", s.admin(s.triggerProbe))
	mux.Handle("GET /api/channels", s.admin(s.listChannels))
	mux.Handle("POST /api/channels", s.admin(s.createChannel))
	mux.Handle("POST /api/channels/test", s.admin(s.testChannel))
	mux.Handle("PUT /api/channels/{id}", s.admin(s.updateChannel))
	mux.Handle("DELETE /api/channels/{id}", s.admin(s.deleteChannel))
	mux.Handle("GET /api/settings", s.admin(s.getSettings))
	mux.Handle("PUT /api/settings", s.admin(s.putSettings))
	mux.Handle("POST /api/settings/test-alert", s.admin(s.testAlert))
	mux.Handle("GET /api/tokens", s.admin(s.listTokens))
	mux.Handle("POST /api/tokens", s.admin(s.createToken))
	mux.Handle("DELETE /api/tokens/{id}", s.admin(s.revokeToken))
	mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		fail(w, http.StatusNotFound, "no such API")
	})
	static := http.FileServerFS(s.web)
	mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			fail(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		// The page is small and changes with every release; never serve a
		// stale copy after an upgrade.
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; frame-ancestors 'none'")
		static.ServeHTTP(w, r)
	}))
	return mux
}

type response struct {
	Success bool   `json:"success"`
	Message string `json:"message,omitempty"`
	Data    any    `json:"data,omitempty"`
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func ok(w http.ResponseWriter, data any) {
	writeJSON(w, http.StatusOK, response{Success: true, Data: data})
}

func fail(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, response{Message: message})
}

// internal logs an error the caller can not act on and hides it from them.
func internal(w http.ResponseWriter, err error) {
	slog.Error("the board API failed", "error", err)
	fail(w, http.StatusInternalServerError, "internal error")
}

func (s *Server) getBoard(w http.ResponseWriter, r *http.Request) {
	hours := 24
	if raw := r.URL.Query().Get("hours"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil {
			fail(w, http.StatusBadRequest, "hours must be a number")
			return
		}
		hours = min(max(parsed, 1), 168)
	}
	now := time.Now()
	since := now.Add(-time.Duration(hours) * time.Hour).Unix()
	cfg, err := s.scheduler.Config(r.Context())
	if err != nil {
		internal(w, err)
		return
	}
	states, err := s.store.States(r.Context())
	if err != nil {
		internal(w, err)
		return
	}
	counts, err := s.store.RunCounts(r.Context(), since)
	if err != nil {
		internal(w, err)
		return
	}
	samples, err := s.store.StreamSamples(r.Context(), config.KindStream, since)
	if err != nil {
		internal(w, err)
		return
	}
	origins, err := s.store.Origins(r.Context(), since)
	if err != nil {
		internal(w, err)
		return
	}
	ok(w, board.Build(cfg, states, counts, samples, origins, hours, now.Unix()))
}

func (s *Server) getRun(w http.ResponseWriter, r *http.Request) {
	run, err := s.store.GetRun(r.Context(), r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) {
		fail(w, http.StatusNotFound, "no such probe run")
		return
	}
	if err != nil {
		internal(w, err)
		return
	}
	ok(w, run)
}

func (s *Server) listRuns(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	limit := 50
	if raw := query.Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil {
			fail(w, http.StatusBadRequest, "limit must be a number")
			return
		}
		limit = parsed
	}
	runs, err := s.store.ListRuns(r.Context(), store.RunFilter{
		ChannelID: query.Get("channel_id"),
		Model:     query.Get("model"),
		Kind:      query.Get("kind"),
		Status:    query.Get("status"),
		Limit:     limit,
	})
	if err != nil {
		internal(w, err)
		return
	}
	ok(w, map[string]any{"items": runs})
}

func (s *Server) triggerProbe(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ChannelID string `json:"channel_id"`
		Model     string `json:"model"`
		Kind      string `json:"kind"`
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 4096))
	if err != nil {
		fail(w, http.StatusBadRequest, "the request body could not be read")
		return
	}
	if len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			fail(w, http.StatusBadRequest, "the request body is not valid JSON")
			return
		}
	}
	queued, err := s.scheduler.Trigger(s.background, scheduler.Filter{ChannelID: body.ChannelID, Model: body.Model, Kind: body.Kind})
	if errors.Is(err, scheduler.ErrBusy) {
		fail(w, http.StatusConflict, "a manual probe round is already running")
		return
	}
	if err != nil {
		internal(w, err)
		return
	}
	ok(w, map[string]int{"queued": queued})
}
