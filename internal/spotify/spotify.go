// Package spotify reports what the site owner is currently listening to.
package spotify

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	scope = "user-read-currently-playing"

	keyRefreshToken = "spotify_refresh_token"
	keyAuthorizedAt = "spotify_authorized_at"

	cacheTTL     = 20 * time.Second
	stateTTL     = 10 * time.Minute
	tokenLeeway  = 30 * time.Second
	fetchTimeout = 8 * time.Second

	// Spotify expires refresh tokens six months after the user authorizes,
	// and refreshing does not extend that.
	refreshTokenMonths = 6
)

var (
	// ErrInvalidState means the OAuth callback did not come from a flow started here.
	ErrInvalidState = errors.New("invalid or expired state")
	errNotConnected = errors.New("spotify account not connected")
	errInvalidGrant = errors.New("spotify refresh token rejected")
)

// Settings persists the refresh token. store.Store implements it; GetSetting
// must return an error when the key is missing.
type Settings interface {
	GetSetting(ctx context.Context, key string) (string, error)
	SetSetting(ctx context.Context, key, value string) error
	DeleteSetting(ctx context.Context, key string) error
}

type Config struct {
	ClientID, ClientSecret, RedirectURI string
	// AccountsURL and APIURL override Spotify's hosts in tests.
	AccountsURL, APIURL string
}

type Track struct {
	Name       string   `json:"name"`
	Artists    []string `json:"artists"`
	Album      string   `json:"album"`
	ImageURL   string   `json:"image_url,omitempty"`
	URL        string   `json:"url,omitempty"`
	ProgressMS int      `json:"progress_ms"`
	DurationMS int      `json:"duration_ms"`
}

// NowPlaying is the public response. Available is false when Spotify could not
// be consulted, which is different from nothing playing.
type NowPlaying struct {
	Available bool   `json:"available"`
	IsPlaying bool   `json:"is_playing"`
	Track     *Track `json:"track"`
}

type Status struct {
	Connected     bool       `json:"connected"`
	AuthorizedAt  *time.Time `json:"authorized_at,omitempty"`
	ReauthorizeBy *time.Time `json:"reauthorize_by,omitempty"`
}

type Client struct {
	cfg      Config
	settings Settings
	http     *http.Client
	log      *slog.Logger

	mu          sync.Mutex // guards everything below; held across fetches so concurrent visitors share one call
	accessToken string
	tokenExpiry time.Time
	cached      NowPlaying
	cachedUntil time.Time
	states      map[string]time.Time
}

func New(cfg Config, settings Settings, log *slog.Logger) *Client {
	if cfg.AccountsURL == "" {
		cfg.AccountsURL = "https://accounts.spotify.com"
	}
	if cfg.APIURL == "" {
		cfg.APIURL = "https://api.spotify.com"
	}
	return &Client{
		cfg: cfg, settings: settings, log: log,
		http:   &http.Client{Timeout: fetchTimeout},
		states: map[string]time.Time{},
	}
}

// AuthorizeURL starts the OAuth flow and returns the URL to open in a browser.
func (c *Client) AuthorizeURL() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	state := hex.EncodeToString(b)

	c.mu.Lock()
	defer c.mu.Unlock()
	for s, expiry := range c.states {
		if time.Now().After(expiry) {
			delete(c.states, s)
		}
	}
	c.states[state] = time.Now().Add(stateTTL)

	q := url.Values{
		"client_id":     {c.cfg.ClientID},
		"response_type": {"code"},
		"redirect_uri":  {c.cfg.RedirectURI},
		"scope":         {scope},
		"state":         {state},
	}
	return c.cfg.AccountsURL + "/authorize?" + q.Encode(), nil
}

// CompleteAuthorization validates the state and exchanges the code for tokens.
func (c *Client) CompleteAuthorization(ctx context.Context, code, state string) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	expiry, ok := c.states[state]
	delete(c.states, state) // single use
	if !ok || time.Now().After(expiry) {
		return ErrInvalidState
	}
	tok, err := c.requestToken(ctx, url.Values{
		"grant_type":   {"authorization_code"},
		"code":         {code},
		"redirect_uri": {c.cfg.RedirectURI},
	})
	if err != nil {
		return err
	}
	if tok.RefreshToken == "" {
		return errors.New("spotify returned no refresh token")
	}
	if err := c.settings.SetSetting(ctx, keyRefreshToken, tok.RefreshToken); err != nil {
		return err
	}
	if err := c.settings.SetSetting(ctx, keyAuthorizedAt, time.Now().UTC().Format(time.RFC3339)); err != nil {
		return err
	}
	c.storeAccessToken(tok)
	c.cachedUntil = time.Time{}
	return nil
}

// Status reports whether an account is connected and when it needs re-authorizing.
func (c *Client) Status(ctx context.Context) Status {
	if _, err := c.settings.GetSetting(ctx, keyRefreshToken); err != nil {
		return Status{}
	}
	st := Status{Connected: true}
	if raw, err := c.settings.GetSetting(ctx, keyAuthorizedAt); err == nil {
		if at, err := time.Parse(time.RFC3339, raw); err == nil {
			by := at.AddDate(0, refreshTokenMonths, 0)
			st.AuthorizedAt, st.ReauthorizeBy = &at, &by
		}
	}
	return st
}

// NowPlaying returns the cached state, refreshing it when stale. Failures are
// cached too, so an outage or rate limit does not multiply upstream calls.
func (c *Client) NowPlaying() NowPlaying {
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Now().Before(c.cachedUntil) {
		return c.cached
	}
	// Detached from the visitor's request: the result is shared with everyone.
	ctx, cancel := context.WithTimeout(context.Background(), 2*fetchTimeout)
	defer cancel()

	np, retryAfter, err := c.fetch(ctx)
	ttl := max(cacheTTL, retryAfter)
	if err != nil {
		if !errors.Is(err, errNotConnected) {
			c.log.Warn("spotify lookup failed", "error", err)
		}
		np = NowPlaying{}
	}
	c.cached, c.cachedUntil = np, time.Now().Add(ttl)
	return np
}

func (c *Client) fetch(ctx context.Context) (NowPlaying, time.Duration, error) {
	token, err := c.validAccessToken(ctx)
	if err != nil {
		return NowPlaying{}, 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.cfg.APIURL+"/v1/me/player/currently-playing", nil)
	if err != nil {
		return NowPlaying{}, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := c.http.Do(req)
	if err != nil {
		return NowPlaying{}, 0, err
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNoContent:
		return NowPlaying{Available: true}, 0, nil
	case http.StatusUnauthorized:
		c.accessToken = ""
		return NowPlaying{}, 0, errors.New("spotify rejected the access token")
	case http.StatusTooManyRequests:
		secs, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
		return NowPlaying{}, time.Duration(secs) * time.Second, errors.New("spotify rate limited the request")
	default:
		return NowPlaying{}, 0, fmt.Errorf("spotify returned status %d", resp.StatusCode)
	}

	var body struct {
		IsPlaying  bool `json:"is_playing"`
		ProgressMS int  `json:"progress_ms"`
		Item       *struct {
			Type       string `json:"type"`
			Name       string `json:"name"`
			DurationMS int    `json:"duration_ms"`
			Artists    []struct {
				Name string `json:"name"`
			} `json:"artists"`
			Album struct {
				Name   string `json:"name"`
				Images []struct {
					URL string `json:"url"`
				} `json:"images"`
			} `json:"album"`
			ExternalURLs struct {
				Spotify string `json:"spotify"`
			} `json:"external_urls"`
		} `json:"item"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return NowPlaying{}, 0, fmt.Errorf("decode spotify response: %w", err)
	}
	// Item is null for ads and podcast episodes.
	if body.Item == nil {
		return NowPlaying{Available: true}, 0, nil
	}
	track := &Track{
		Name:       body.Item.Name,
		Artists:    []string{},
		Album:      body.Item.Album.Name,
		URL:        body.Item.ExternalURLs.Spotify,
		ProgressMS: body.ProgressMS,
		DurationMS: body.Item.DurationMS,
	}
	for _, a := range body.Item.Artists {
		track.Artists = append(track.Artists, a.Name)
	}
	if len(body.Item.Album.Images) > 0 {
		track.ImageURL = body.Item.Album.Images[0].URL
	}
	return NowPlaying{Available: true, IsPlaying: body.IsPlaying, Track: track}, 0, nil
}

func (c *Client) validAccessToken(ctx context.Context) (string, error) {
	if c.accessToken != "" && time.Now().Before(c.tokenExpiry) {
		return c.accessToken, nil
	}
	refresh, err := c.settings.GetSetting(ctx, keyRefreshToken)
	if err != nil {
		return "", errNotConnected
	}
	tok, err := c.requestToken(ctx, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}})
	if errors.Is(err, errInvalidGrant) {
		// Spotify says not to retry: the owner has to authorize again.
		c.log.Error("spotify refresh token expired or revoked; re-authorize via POST /api/admin/spotify/authorize")
		if derr := c.settings.DeleteSetting(ctx, keyRefreshToken); derr != nil {
			return "", derr
		}
		return "", errNotConnected
	}
	if err != nil {
		return "", err
	}
	if tok.RefreshToken != "" && tok.RefreshToken != refresh {
		if err := c.settings.SetSetting(ctx, keyRefreshToken, tok.RefreshToken); err != nil {
			return "", err
		}
	}
	c.storeAccessToken(tok)
	return c.accessToken, nil
}

func (c *Client) storeAccessToken(tok tokenResponse) {
	c.accessToken = tok.AccessToken
	c.tokenExpiry = time.Now().Add(time.Duration(tok.ExpiresIn)*time.Second - tokenLeeway)
}

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int    `json:"expires_in"`
	Error        string `json:"error"`
}

func (c *Client) requestToken(ctx context.Context, form url.Values) (tokenResponse, error) {
	var tok tokenResponse
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.AccountsURL+"/api/token", strings.NewReader(form.Encode()))
	if err != nil {
		return tok, err
	}
	req.SetBasicAuth(c.cfg.ClientID, c.cfg.ClientSecret)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.http.Do(req)
	if err != nil {
		return tok, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if err != nil {
		return tok, err
	}
	// A non-JSON error page leaves tok empty; the status check below covers it.
	_ = json.Unmarshal(body, &tok)
	if tok.Error == "invalid_grant" {
		return tok, errInvalidGrant
	}
	if resp.StatusCode != http.StatusOK || tok.AccessToken == "" {
		return tok, fmt.Errorf("spotify token endpoint returned status %d (%s)", resp.StatusCode, tok.Error)
	}
	return tok, nil
}
