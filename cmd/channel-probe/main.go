// Command channel-probe probes Claude endpoints on a schedule, keeps the
// results and serves a board of them.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"syscall"
	"time"

	"github.com/channel-probe/channel-probe/internal/alert"
	"github.com/channel-probe/channel-probe/internal/config"
	"github.com/channel-probe/channel-probe/internal/scheduler"
	"github.com/channel-probe/channel-probe/internal/server"
	"github.com/channel-probe/channel-probe/internal/store"
	"github.com/channel-probe/channel-probe/web"
)

func main() {
	configPath := flag.String("config", "config.yaml", "path of the configuration file")
	check := flag.Bool("check", false, "read the configuration, print what would be probed and exit")
	flag.Parse()
	if err := run(*configPath, *check); err != nil {
		slog.Error("channel-probe stopped", "error", err)
		os.Exit(1)
	}
}

func run(configPath string, check bool) error {
	cfg, err := config.Load(configPath)
	if err != nil {
		return fmt.Errorf("configuration %s: %w", configPath, err)
	}
	if check {
		// The channels of the file only; channels added on the board page
		// live in the database and are not read here.
		targets := scheduler.Targets(cfg)
		fmt.Printf("configuration ok: %d channel and model pairs in the file\n", len(targets))
		off := cfg.Probe.OffKinds()
		for _, target := range targets {
			// Only the kinds that will run: a kind that applies to the pair
			// but is turned off sends nothing.
			kinds := slices.DeleteFunc(scheduler.KindsFor(target), func(kind string) bool { return slices.Contains(off, kind) })
			fmt.Printf("  %s / %s -> %s %v\n", target.Channel.ID, target.Model.Name, target.Model.UpstreamName(), kinds)
		}
		fmt.Printf("kinds turned off: %v\n", off)
		return nil
	}

	st, err := store.Open(cfg.Database.Path, cfg.Database.EncryptionSecret)
	if err != nil {
		return fmt.Errorf("database %s: %w", cfg.Database.Path, err)
	}
	defer st.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// The channels of the file are a starting point: they are stored once,
	// when no channel exists yet. After that channels are managed on the
	// board page and the file is not read for them again.
	seeded, err := st.SeedChannels(ctx, cfg.Channels)
	if err != nil {
		return fmt.Errorf("storing the channels of the configuration: %w", err)
	}
	if seeded > 0 {
		slog.Info("stored the channels of the configuration file; manage them on the board page from now on", "channels", seeded)
	} else if len(cfg.Channels) > 0 {
		slog.Info("channels already exist; the channels of the configuration file are not read")
	}
	stored, err := st.ListChannels(ctx)
	if err != nil {
		return err
	}
	for _, channel := range stored {
		if channel.KeyUnreadable {
			slog.Warn("the key of a channel can not be read with the current encryption key; enter it again on the board page", "channel", channel.ID)
		}
	}

	// The settings of the file are a starting point too: they are stored
	// once, when none are stored yet. After that they are changed on the
	// board page, and what is stored is what runs.
	seededSettings, err := st.SeedSettings(ctx, cfg.Settings())
	if err != nil {
		return fmt.Errorf("storing the settings of the configuration: %w", err)
	}
	storedSettings, _, err := st.GetSettings(ctx)
	if err != nil {
		return fmt.Errorf("reading the settings: %w", err)
	}
	cfg.Apply(storedSettings.Settings)
	if seededSettings {
		slog.Info("stored the settings of the configuration file; change them on the board page from now on")
	}
	if storedSettings.SecretsUnreadable {
		slog.Warn("the DingTalk address can not be read with the current encryption key; alerts are off until it is entered again on the board page")
	}

	// No overall timeout and no header timeout here: a probe reply streams
	// for as long as the model writes, and each probe request carries its
	// own deadline, taken from the settings in force.
	client := &http.Client{Transport: &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout:     90 * time.Second,
		TLSHandshakeTimeout: 15 * time.Second,
	}}
	// The alert sender is built from the alert settings in force, so a robot
	// address saved on the board page is used from the next round on.
	newAlerter := func(settings config.Alert) scheduler.Alerter {
		if settings.DingtalkWebhookURL == "" {
			return nil
		}
		return &alert.Dingtalk{WebhookURL: settings.DingtalkWebhookURL, Secret: settings.DingtalkSecret, Language: settings.Language}
	}
	sched := scheduler.New(cfg, st, client, newAlerter)
	go sched.Run(ctx)

	httpServer := &http.Server{
		Addr:              cfg.Server.Listen,
		Handler:           server.New(ctx, cfg, st, sched, web.Files, newAlerter).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdownCtx)
	}()
	slog.Info("channel-probe started", "listen", cfg.Server.Listen, "channels", len(stored), "database", cfg.Database.Path, "alerts", cfg.Alert.DingtalkWebhookURL != "")
	if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
