// Package config loads settings from environment variables.
package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"portfolio/internal/photos"
)

const minAdminKeyLength = 32

type Config struct {
	Port        string
	DatabaseURL string
	Photos      photos.Config
	MaxUploadMB int64
	AdminAPIKey string
	CORSOrigins []string

	SpotifyClientID     string
	SpotifyClientSecret string
	SpotifyRedirectURI  string

	HardcoverToken string
}

func Load() (Config, error) {
	c := Config{
		Port:        env("PORT", "8080"),
		DatabaseURL: os.Getenv("DATABASE_URL"),
		// These names match what Neon's console and CLI give for Object Storage.
		Photos: photos.Config{
			Endpoint:        os.Getenv("AWS_ENDPOINT_URL_S3"),
			Region:          os.Getenv("AWS_REGION"),
			AccessKeyID:     os.Getenv("AWS_ACCESS_KEY_ID"),
			SecretAccessKey: os.Getenv("AWS_SECRET_ACCESS_KEY"),
			Bucket:          os.Getenv("PHOTO_BUCKET"),
		},
		AdminAPIKey:         os.Getenv("ADMIN_API_KEY"),
		SpotifyClientID:     os.Getenv("SPOTIFY_CLIENT_ID"),
		SpotifyClientSecret: os.Getenv("SPOTIFY_CLIENT_SECRET"),
		SpotifyRedirectURI:  os.Getenv("SPOTIFY_REDIRECT_URI"),
		HardcoverToken:      os.Getenv("HARDCOVER_API_TOKEN"),
	}
	if c.DatabaseURL == "" {
		return c, errors.New("DATABASE_URL must be set to a PostgreSQL connection string, such as Neon's")
	}
	for _, v := range []struct{ name, value string }{
		{"AWS_ENDPOINT_URL_S3", c.Photos.Endpoint},
		{"AWS_REGION", c.Photos.Region},
		{"AWS_ACCESS_KEY_ID", c.Photos.AccessKeyID},
		{"AWS_SECRET_ACCESS_KEY", c.Photos.SecretAccessKey},
		{"PHOTO_BUCKET", c.Photos.Bucket},
	} {
		if v.value == "" {
			return c, fmt.Errorf("%s must be set, for photo storage in Neon Object Storage", v.name)
		}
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
