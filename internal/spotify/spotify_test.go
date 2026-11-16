package spotify

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type memSettings struct {
	mu sync.Mutex
	m  map[string]string
}

func (s *memSettings) GetSetting(_ context.Context, k string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[k]
	if !ok {
		return "", errors.New("missing")
	}
	return v, nil
}
func (s *memSettings) SetSetting(_ context.Context, k, v string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[k] = v
	return nil
}
func (s *memSettings) DeleteSetting(_ context.Context, k string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, k)
	return nil
}

const trackJSON = `{"is_playing":true,"progress_ms":1000,"item":{"type":"track","name":"Song","duration_ms":5000,
	"artists":[{"name":"A"},{"name":"B"}],"album":{"name":"LP","images":[{"url":"http://img/big"},{"url":"http://img/small"}]},
	"external_urls":{"spotify":"http://open/track"}}}`

const recentJSON = `{"items":[
	{"played_at":"2026-11-15T20:44:04.589Z","track":{"name":"Newer","duration_ms":3000,"artists":[{"name":"A"}],
		"album":{"name":"LP","images":[{"url":"http://img/big"}]},"external_urls":{"spotify":"http://open/newer"}}},
	{"played_at":"2026-11-15T20:40:00Z","track":{"name":"Older","duration_ms":4000,"artists":[],"album":{"name":"EP","images":[]},
		"external_urls":{}}}]}`

type fake struct {
	tokenCalls, playerCalls atomic.Int32
	recentCalls             atomic.Int32
	recentStatus            int
	recentBody              string
	recentQuery             url.Values
	tokenStatus             int
	tokenBody               string
	playerStatus            int
	playerBody              string
	playerHeader            map[string]string
	lastForm                url.Values
	lastBasicUser           string
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/token":
		f.tokenCalls.Add(1)
		r.ParseForm()
		f.lastForm = r.PostForm
		f.lastBasicUser, _, _ = r.BasicAuth()
		w.WriteHeader(f.tokenStatus)
		io.WriteString(w, f.tokenBody)
	case "/v1/me/player/currently-playing":
		f.playerCalls.Add(1)
		for k, v := range f.playerHeader {
			w.Header().Set(k, v)
		}
		w.WriteHeader(f.playerStatus)
		io.WriteString(w, f.playerBody)
	case "/v1/me/player/recently-played":
		f.recentCalls.Add(1)
		f.recentQuery = r.URL.Query()
		w.WriteHeader(f.recentStatus)
		io.WriteString(w, f.recentBody)
	default:
		http.NotFound(w, r)
	}
}

func setup(t *testing.T, f *fake, connected bool) (*Client, *memSettings) {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	settings := &memSettings{m: map[string]string{}}
	if connected {
		settings.m[keyRefreshToken] = "refresh-1"
	}
	c := New(Config{ClientID: "id", ClientSecret: "secret", RedirectURI: "http://127.0.0.1/cb", AccountsURL: srv.URL, APIURL: srv.URL},
		settings, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return c, settings
}

func okToken() *fake {
	return &fake{tokenStatus: 200, tokenBody: `{"access_token":"tok","expires_in":3600}`, playerStatus: 200, playerBody: trackJSON,
		recentStatus: 200, recentBody: recentJSON}
}

func TestNowPlayingMapsTrackAndCaches(t *testing.T) {
	f := okToken()
	c, _ := setup(t, f, true)
	np := c.NowPlaying()
	if !np.Available || !np.IsPlaying || np.Track == nil {
		t.Fatalf("np = %+v", np)
	}
	tr := np.Track
	if tr.Name != "Song" || tr.Album != "LP" || tr.ImageURL != "http://img/big" || tr.URL != "http://open/track" ||
		strings.Join(tr.Artists, ",") != "A,B" || tr.ProgressMS != 1000 || tr.DurationMS != 5000 {
		t.Fatalf("track = %+v", tr)
	}
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() { defer wg.Done(); c.NowPlaying() }()
	}
	wg.Wait()
	if f.playerCalls.Load() != 1 || f.tokenCalls.Load() != 1 {
		t.Fatalf("calls: player=%d token=%d", f.playerCalls.Load(), f.tokenCalls.Load())
	}
}

func TestNothingPlaying(t *testing.T) {
	for name, cfg := range map[string]struct {
		status int
		body   string
	}{
		"204":           {204, ""},
		"podcast or ad": {200, `{"is_playing":true,"item":null,"currently_playing_type":"episode"}`},
	} {
		t.Run(name, func(t *testing.T) {
			f := okToken()
			f.playerStatus, f.playerBody = cfg.status, cfg.body
			c, _ := setup(t, f, true)
			np := c.NowPlaying()
			if !np.Available || np.IsPlaying || np.Track != nil {
				t.Fatalf("np = %+v", np)
			}
		})
	}
}

func TestNotConnectedMakesNoCalls(t *testing.T) {
	f := okToken()
	c, _ := setup(t, f, false)
	if np := c.NowPlaying(); np.Available {
		t.Fatalf("np = %+v", np)
	}
	if f.tokenCalls.Load() != 0 {
		t.Fatal("should not call Spotify without a token")
	}
}

func TestInvalidGrantDisconnects(t *testing.T) {
	f := okToken()
	f.tokenStatus, f.tokenBody = 400, `{"error":"invalid_grant"}`
	c, settings := setup(t, f, true)
	if np := c.NowPlaying(); np.Available {
		t.Fatalf("np = %+v", np)
	}
	if _, ok := settings.m[keyRefreshToken]; ok {
		t.Fatal("dead refresh token kept")
	}
	if c.Status(context.Background()).Connected {
		t.Fatal("status should be disconnected")
	}
	c.cachedUntil = time.Time{}
	c.NowPlaying()
	if f.tokenCalls.Load() != 1 {
		t.Fatalf("retried a dead token: %d calls", f.tokenCalls.Load())
	}
}

func TestTransientTokenFailureKeepsRefreshToken(t *testing.T) {
	f := okToken()
	f.tokenStatus, f.tokenBody = 503, `<html>down</html>`
	c, settings := setup(t, f, true)
	c.NowPlaying()
	if settings.m[keyRefreshToken] != "refresh-1" {
		t.Fatal("refresh token lost on a transient failure")
	}
}

func TestRotatedRefreshTokenIsSaved(t *testing.T) {
	f := okToken()
	f.tokenBody = `{"access_token":"tok","expires_in":3600,"refresh_token":"refresh-2"}`
	c, settings := setup(t, f, true)
	c.NowPlaying()
	if settings.m[keyRefreshToken] != "refresh-2" {
		t.Fatalf("token = %q", settings.m[keyRefreshToken])
	}
}

func TestRateLimitHonorsRetryAfter(t *testing.T) {
	f := okToken()
	f.playerStatus, f.playerHeader = 429, map[string]string{"Retry-After": "120"}
	c, _ := setup(t, f, true)
	if np := c.NowPlaying(); np.Available {
		t.Fatalf("np = %+v", np)
	}
	if wait := time.Until(c.cachedUntil); wait < 100*time.Second {
		t.Fatalf("backoff = %v", wait)
	}
	c.NowPlaying()
	if f.playerCalls.Load() != 1 {
		t.Fatal("called Spotify during backoff")
	}
}

func TestUnauthorizedDropsAccessToken(t *testing.T) {
	f := okToken()
	f.playerStatus = 401
	c, _ := setup(t, f, true)
	c.NowPlaying()
	if c.accessToken != "" {
		t.Fatal("rejected access token kept")
	}
}

func TestAuthorizationFlow(t *testing.T) {
	f := okToken()
	f.tokenBody = `{"access_token":"tok","expires_in":3600,"refresh_token":"fresh"}`
	c, settings := setup(t, f, false)
	ctx := context.Background()

	raw, err := c.AuthorizeURL()
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if q.Get("scope") != "user-read-currently-playing user-read-recently-played" || q.Get("client_id") != "id" || q.Get("redirect_uri") != "http://127.0.0.1/cb" || q.Get("response_type") != "code" {
		t.Fatalf("query = %v", q)
	}

	if err := c.CompleteAuthorization(ctx, "code", "forged"); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("forged state: %v", err)
	}
	if f.tokenCalls.Load() != 0 {
		t.Fatal("forged state reached Spotify")
	}
	state := q.Get("state")
	if err := c.CompleteAuthorization(ctx, "code", state); err != nil {
		t.Fatal(err)
	}
	if f.lastForm.Get("code") != "code" || f.lastForm.Get("grant_type") != "authorization_code" || f.lastBasicUser != "id" {
		t.Fatalf("token request: %v user=%q", f.lastForm, f.lastBasicUser)
	}
	if settings.m[keyRefreshToken] != "fresh" {
		t.Fatal("refresh token not saved")
	}
	if err := c.CompleteAuthorization(ctx, "code", state); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("state reused: %v", err)
	}
	st := c.Status(ctx)
	if !st.Connected || st.ReauthorizeBy == nil || st.ReauthorizeBy.Before(time.Now().AddDate(0, 5, 0)) {
		t.Fatalf("status = %+v", st)
	}
}

func TestExpiredStateRejected(t *testing.T) {
	c, _ := setup(t, okToken(), false)
	c.states["old"] = time.Now().Add(-time.Minute)
	if err := c.CompleteAuthorization(context.Background(), "code", "old"); !errors.Is(err, ErrInvalidState) {
		t.Fatal(fmt.Sprint("expired state accepted: ", err))
	}
}

func TestRecentlyPlayedMapsTracksAndCaches(t *testing.T) {
	f := okToken()
	c, _ := setup(t, f, true)
	rp := c.RecentlyPlayed()
	if !rp.Available || len(rp.Tracks) != 2 {
		t.Fatalf("rp = %+v", rp)
	}
	if f.recentQuery.Get("limit") != fmt.Sprint(RecentLimit) {
		t.Fatalf("query = %v", f.recentQuery)
	}
	n, o := rp.Tracks[0], rp.Tracks[1]
	want := time.Date(2026, 11, 15, 20, 44, 4, 589e6, time.UTC)
	if n.Name != "Newer" || n.Album != "LP" || n.ImageURL != "http://img/big" || n.URL != "http://open/newer" ||
		strings.Join(n.Artists, ",") != "A" || n.DurationMS != 3000 || !n.PlayedAt.Equal(want) {
		t.Fatalf("newer = %+v", n)
	}
	if o.Name != "Older" || o.Artists == nil || len(o.Artists) != 0 || o.ImageURL != "" {
		t.Fatalf("older = %+v", o)
	}
	c.RecentlyPlayed()
	c.NowPlaying()
	if f.recentCalls.Load() != 1 || f.tokenCalls.Load() != 1 {
		t.Fatalf("calls: recent=%d token=%d", f.recentCalls.Load(), f.tokenCalls.Load())
	}
}

func TestRecentlyPlayedKeepsLastGoodListOnFailure(t *testing.T) {
	f := okToken()
	c, _ := setup(t, f, true)
	c.RecentlyPlayed()
	f.recentStatus = 503
	c.recentUntil = time.Time{}
	if rp := c.RecentlyPlayed(); !rp.Available || len(rp.Tracks) != 2 {
		t.Fatalf("rp = %+v", rp)
	}
	if wait := time.Until(c.recentUntil); wait > cacheTTL+time.Second {
		t.Fatalf("retry after failure = %v", wait)
	}
}

func TestRecentlyPlayedUnavailable(t *testing.T) {
	for name, status := range map[string]int{"missing scope": 403, "server error": 500} {
		t.Run(name, func(t *testing.T) {
			f := okToken()
			f.recentStatus = status
			c, _ := setup(t, f, true)
			if rp := c.RecentlyPlayed(); rp.Available || rp.Tracks == nil || len(rp.Tracks) != 0 {
				t.Fatalf("rp = %+v", rp)
			}
		})
	}
	c, _ := setup(t, okToken(), false)
	if rp := c.RecentlyPlayed(); rp.Available || rp.Tracks == nil {
		t.Fatalf("not connected: %+v", rp)
	}
}

func TestStatusReportsMissingScopes(t *testing.T) {
	f := okToken()
	c, settings := setup(t, f, true)
	ctx := context.Background()
	if st := c.Status(ctx); st.MissingScopes != nil {
		t.Fatalf("unknown scope should report nothing: %+v", st)
	}
	f.tokenBody = `{"access_token":"tok","expires_in":3600,"scope":"user-read-currently-playing"}`
	c.NowPlaying()
	if settings.m[keyScope] != "user-read-currently-playing" {
		t.Fatalf("scope = %q", settings.m[keyScope])
	}
	if st := c.Status(ctx); strings.Join(st.MissingScopes, ",") != "user-read-recently-played" {
		t.Fatalf("status = %+v", st)
	}
	settings.m[keyScope] = "user-read-recently-played user-read-currently-playing"
	if st := c.Status(ctx); st.MissingScopes != nil {
		t.Fatalf("status = %+v", st)
	}
}
