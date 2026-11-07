// Package config loads settings from environment variables.
package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
)

const minAdminKeyLength = 32

type Config struct {
	Port         string
	DatabasePath string
	UploadDir    string
	MaxUploadMB  int64
	AdminAPIKey  string
	CORSOrigins  []string

	SpotifyClientID     string
	SpotifyClientSecret string
	SpotifyRedirectURI  string

	HardcoverToken string
}

func Load() (Config, error) {
	c := Config{
		Port:                env("PORT", "8080"),
		DatabasePath:        env("DATABASE_PATH", "data/portfolio.db"),
		UploadDir:           env("UPLOAD_DIR", "data/uploads"),
		AdminAPIKey:         os.Getenv("ADMIN_API_KEY"),
		SpotifyClientID:     os.Getenv("SPOTIFY_CLIENT_ID"),
		SpotifyClientSecret: os.Getenv("SPOTIFY_CLIENT_SECRET"),
		SpotifyRedirectURI:  os.Getenv("SPOTIFY_REDIRECT_URI"),
		HardcoverToken:      os.Getenv("HARDCOVER_API_TOKEN"),
	}
	if len(c.AdminAPIKey) < minAdminKeyLength {
		return c, fmt.Errorf("ADMIN_API_KEY must be at least %d characters (try: openssl rand -hex 32)", minAdminKeyLength)
	}
	mb, err := strconv.ParseInt(env("MAX_UPLOAD_MB", "10"), 10, 64)
	if err != nil || mb <= 0 {
		return c, errors.New("MAX_UPLOAD_MB must be a positive integer")
	}
	c.MaxUploadMB = mb
	for _, origin := range strings.Split(os.Getenv("CORS_ALLOWED_ORIGINS"), ",") {
		if origin = strings.TrimSpace(origin); origin != "" {
			c.CORSOrigins = append(c.CORSOrigins, origin)
		}
	}
	return c, nil
}

// SpotifyEnabled reports whether the Spotify integration is fully configured.
func (c Config) SpotifyEnabled() bool {
	return c.SpotifyClientID != "" && c.SpotifyClientSecret != "" && c.SpotifyRedirectURI != ""
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
