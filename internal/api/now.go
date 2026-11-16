package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/labstack/echo/v4"

	"portfolio/internal/hardcover"
	"portfolio/internal/spotify"
)

// The "now" endpoints answer 200 even when the upstream service is down, with
// available=false, so a widget failure never looks like a site failure.

func (s *server) nowListening(c echo.Context) error {
	if s.Spotify == nil {
		return c.JSON(http.StatusOK, spotify.NowPlaying{})
	}
	return c.JSON(http.StatusOK, s.Spotify.NowPlaying())
}

func (s *server) recentlyPlayed(c echo.Context) error {
	if s.Spotify == nil {
		return c.JSON(http.StatusOK, spotify.RecentlyPlayed{Tracks: []spotify.PlayedTrack{}})
	}
	return c.JSON(http.StatusOK, s.Spotify.RecentlyPlayed())
}

func (s *server) nowReading(c echo.Context) error {
	if s.Hardcover == nil {
		return c.JSON(http.StatusOK, hardcover.Reading{Books: []hardcover.Book{}})
	}
	return c.JSON(http.StatusOK, s.Hardcover.CurrentlyReading())
}

func (s *server) recentlyRead(c echo.Context) error {
	if s.Hardcover == nil {
		return c.JSON(http.StatusOK, hardcover.Reading{Books: []hardcover.Book{}})
	}
	return c.JSON(http.StatusOK, s.Hardcover.RecentlyRead())
}

func (s *server) spotifyAuthorize(c echo.Context) error {
	if s.Spotify == nil {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "spotify is not configured")
	}
	url, err := s.Spotify.AuthorizeURL()
	if err != nil {
		return err
	}
	// The URL is usually copied out of a terminal, so keep "&" literal rather
	// than the default "&", which Spotify would not decode.
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(map[string]string{"authorize_url": url}); err != nil {
		return err
	}
	return c.JSONBlob(http.StatusOK, buf.Bytes())
}

func (s *server) spotifyStatus(c echo.Context) error {
	if s.Spotify == nil {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "spotify is not configured")
	}
	return c.JSON(http.StatusOK, s.Spotify.Status(c.Request().Context()))
}

// spotifyCallback is public because Spotify redirects a browser here. The
// single-use state from AuthorizeURL is what authenticates it.
func (s *server) spotifyCallback(c echo.Context) error {
	if s.Spotify == nil {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "spotify is not configured")
	}
	if c.QueryParam("error") != "" {
		return badRequest("spotify authorization was declined")
	}
	err := s.Spotify.CompleteAuthorization(c.Request().Context(), c.QueryParam("code"), c.QueryParam("state"))
	if errors.Is(err, spotify.ErrInvalidState) {
		return badRequest("authorization link is invalid or expired; start again")
	}
	if err != nil {
		s.Logger.Error("spotify authorization failed", "error", err)
		return echo.NewHTTPError(http.StatusBadGateway, "could not complete spotify authorization")
	}
	return c.String(http.StatusOK, "Spotify connected. You can close this tab.")
}
