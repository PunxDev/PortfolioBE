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
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	scopeCurrentlyPlaying = "user-read-currently-playing"
	scopeRecentlyPlayed   = "user-read-recently-played"

	keyRefreshToken = "spotify_refresh_token"
	keyAuthorizedAt = "spotify_authorized_at"
	keyScope        = "spotify_scope"

	// RecentLimit is how many tracks RecentlyPlayed returns. It is fixed so
	// every visitor shares one cached result.
	RecentLimit = 10

	cacheTTL       = 20 * time.Second
	recentCacheTTL = time.Minute
	stateTTL       = 10 * time.Minute
	tokenLeeway    = 30 * time.Second
	fetchTimeout   = 8 * time.Second

	// Spotify expires refresh tokens six months after the user authorizes,
	// and refreshing does not extend that.
	refreshTokenMonths = 6
)

// scopes are what AuthorizeURL requests. Adding one here means the owner has
// to authorize again; Status lists it under missing_scopes until they do.
var scopes = []string{scopeCurrentlyPlaying, scopeRecentlyPlayed}

var (
	// ErrInvalidState means the OAuth callback did not come from a flow started here.
	ErrInvalidState = errors.New("invalid or expired state")
	errNotConnected = errors.New("spotify account not connected")
	errInvalidGrant = errors.New("spotify refresh token rejected")
	errForbidden    = errors.New("spotify refused the request; the token may lack a scope, so re-authorize via POST /api/admin/spotify/authorize")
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

// PlayedTrack is one entry in the listening history.
type PlayedTrack struct {
	Name       string    `json:"name"`
	Artists    []string  `json:"artists"`
	Album      string    `json:"album"`
	ImageURL   string    `json:"image_url,omitempty"`
	URL        string    `json:"url,omitempty"`
	DurationMS int       `json:"duration_ms"`
	PlayedAt   time.Time `json:"played_at"`
}

// RecentlyPlayed is the public response for the listening history, newest
// first. Available is false when Spotify could not be consulted.
type RecentlyPlayed struct {
	Available bool          `json:"available"`
	Tracks    []PlayedTrack `json:"tracks"`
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
	// MissingScopes lists requested scopes the current token was not granted.
	// Authorizing again fixes it. Left out until Spotify has reported the
	// granted scopes, which happens on the next token refresh.
	MissingScopes []string `json:"missing_scopes,omitempty"`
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
	recent      RecentlyPlayed
	recentUntil time.Time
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
		"scope":         {strings.Join(scopes, " ")},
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
	if err := c.saveScope(ctx, tok.Scope); err != nil {
		return err
	}
	c.storeAccessToken(tok)
	c.cachedUntil, c.recentUntil = time.Time{}, time.Time{}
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
	if granted, err := c.settings.GetSetting(ctx, keyScope); err == nil {
		have := strings.Fields(granted)
		for _, want := range scopes {
			if !slices.Contains(have, want) {
				st.MissingScopes = append(st.MissingScopes, want)
			}
		}
	}
	return st
}

// saveScope records the scopes Spotify granted. An empty value means the
// response did not say, so the last known value is kept.
func (c *Client) saveScope(ctx context.Context, scope string) error {
	if scope == "" {
		return nil
	}
	return c.settings.SetSetting(ctx, keyScope, scope)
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

// RecentlyPlayed returns the cached listening history, refreshing it when
// stale. After a transient failure it keeps serving the last good list.
func (c *Client) RecentlyPlayed() RecentlyPlayed {
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Now().Before(c.recentUntil) {
		return c.recent
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*fetchTimeout)
	defer cancel()

	rp, retryAfter, err := c.fetchRecent(ctx)
	ttl := recentCacheTTL
	switch {
	case err == nil:
		c.recent = rp
	case errors.Is(err, errNotConnected):
		c.recent = RecentlyPlayed{Tracks: []PlayedTrack{}}
	default:
		c.log.Warn("spotify recently played lookup failed", "error", err)
		ttl = cacheTTL // retry sooner than a normal refresh
		if !c.recent.Available {
			c.recent = RecentlyPlayed{Tracks: []PlayedTrack{}}
		}
	}
	c.recentUntil = time.Now().Add(max(ttl, retryAfter))
	return c.recent
}

// get calls a Spotify Web API path with a valid access token. A nil response
// with a nil error means 204 No Content. The caller closes the body.
func (c *Client) get(ctx context.Context, path string) (*http.Response, time.Duration, error) {
	token, err := c.validAccessToken(ctx)
	if err != nil {
		return nil, 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.cfg.APIURL+path, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, err
	}
	if resp.StatusCode == http.StatusOK {
		return resp, 0, nil
	}
	resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusNoContent:
		return nil, 0, nil
	case http.StatusUnauthorized:
		c.accessToken = ""
		return nil, 0, errors.New("spotify rejected the access token")
	case http.StatusForbidden:
		return nil, 0, errForbidden
	case http.StatusTooManyRequests:
		secs, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
		return nil, time.Duration(secs) * time.Second, errors.New("spotify rate limited the request")
	default:
		return nil, 0, fmt.Errorf("spotify returned status %d", resp.StatusCode)
	}
}

func (c *Client) fetchRecent(ctx context.Context) (RecentlyPlayed, time.Duration, error) {
	resp, retryAfter, err := c.get(ctx, "/v1/me/player/recently-played?limit="+strconv.Itoa(RecentLimit))
	if err != nil {
		return RecentlyPlayed{}, retryAfter, err
	}
	rp := RecentlyPlayed{Available: true, Tracks: []PlayedTrack{}}
	if resp == nil {
		return rp, 0, nil
	}
	defer resp.Body.Close()
	var body struct {
		Items []struct {
			Track    trackItem `json:"track"`
			PlayedAt time.Time `json:"played_at"`
		} `json:"items"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return RecentlyPlayed{}, 0, fmt.Errorf("decode spotify response: %w", err)
	}
	for _, it := range body.Items {
		t := it.Track.toTrack()
		rp.Tracks = append(rp.Tracks, PlayedTrack{
			Name: t.Name, Artists: t.Artists, Album: t.Album, ImageURL: t.ImageURL, URL: t.URL,
			DurationMS: t.DurationMS, PlayedAt: it.PlayedAt.UTC(),
		})
	}
	return rp, 0, nil
}

// trackItem is Spotify's track object, as far as this package reads it.
type trackItem struct {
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
}

func (it trackItem) toTrack() *Track {
	t := &Track{
		Name:       it.Name,
		Artists:    []string{},
		Album:      it.Album.Name,
		URL:        it.ExternalURLs.Spotify,
		DurationMS: it.DurationMS,
	}
	for _, a := range it.Artists {
		t.Artists = append(t.Artists, a.Name)
	}
	if len(it.Album.Images) > 0 {
		t.ImageURL = it.Album.Images[0].URL
	}
	return t
}

func (c *Client) fetch(ctx context.Context) (NowPlaying, time.Duration, error) {
	resp, retryAfter, err := c.get(ctx, "/v1/me/player/currently-playing")
	if err != nil {
		return NowPlaying{}, retryAfter, err
	}
	if resp == nil {
		return NowPlaying{Available: true}, 0, nil
	}
	defer resp.Body.Close()

	var body struct {
		IsPlaying  bool       `json:"is_playing"`
		ProgressMS int        `json:"progress_ms"`
		Item       *trackItem `json:"item"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return NowPlaying{}, 0, fmt.Errorf("decode spotify response: %w", err)
	}
	// Item is null for ads and podcast episodes.
	if body.Item == nil {
		return NowPlaying{Available: true}, 0, nil
	}
	track := body.Item.toTrack()
	track.ProgressMS = body.ProgressMS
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
	if err := c.saveScope(ctx, tok.Scope); err != nil {
		return "", err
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
	Scope        string `json:"scope"`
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
