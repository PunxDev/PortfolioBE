package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"portfolio/internal/api"
	"portfolio/internal/config"
	"portfolio/internal/hardcover"
	"portfolio/internal/photos"
	"portfolio/internal/spotify"
	"portfolio/internal/store"
)

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stdout, nil))
	if err := run(logger); err != nil {
		logger.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer st.Close()

	ph := photos.New(cfg.Photos)
	if err := ph.Check(ctx); err != nil {
		return err
	}

	deps := api.Deps{
		Store:       st,
		AdminKey:    cfg.AdminAPIKey,
		Photos:      ph,
		MaxUploadMB: cfg.MaxUploadMB,
		CORSOrigins: cfg.CORSOrigins,
		Logger:      logger,
	}
	if cfg.SpotifyEnabled() {
		deps.Spotify = spotify.New(spotify.Config{
			ClientID:     cfg.SpotifyClientID,
			ClientSecret: cfg.SpotifyClientSecret,
			RedirectURI:  cfg.SpotifyRedirectURI,
		}, st, logger)
	} else {
		logger.Info("spotify integration disabled")
	}
	if cfg.HardcoverToken != "" {
		deps.Hardcover = hardcover.New(cfg.HardcoverToken, "", logger)
	} else {
		logger.Info("hardcover integration disabled")
	}

	srv := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           api.New(deps),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	errs := make(chan error, 1)
	go func() {
		logger.Info("listening", "addr", srv.Addr)
		errs <- srv.ListenAndServe()
	}()

	select {
	case err := <-errs:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return srv.Shutdown(shutdown)
}
