package hardcover

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const book = `{"book":{"title":"Dune","slug":"dune","cached_image":{"url":"http://img/dune"},
	"cached_contributors":[{"author":{"name":"Frank Herbert"},"contribution":null}]}}`

func setup(t *testing.T, token string, handler http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return New(token, srv.URL, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func respond(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, body) }
}

func TestParsesBothShapesOfMe(t *testing.T) {
	for name, body := range map[string]string{
		"list":   `{"data":{"me":[{"user_books":[` + book + `]}]}}`,
		"object": `{"data":{"me":{"user_books":[` + book + `]}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			r := setup(t, "tok", respond(body)).CurrentlyReading()
			if !r.Available || len(r.Books) != 1 {
				t.Fatalf("reading = %+v", r)
			}
			b := r.Books[0]
			if b.Title != "Dune" || b.CoverURL != "http://img/dune" || b.URL != "https://hardcover.app/books/dune" ||
				len(b.Authors) != 1 || b.Authors[0] != "Frank Herbert" {
				t.Fatalf("book = %+v", b)
			}
		})
	}
}

func TestSendsTokenAndQuery(t *testing.T) {
	for _, token := range []string{"abc", "Bearer abc", "  Bearer abc\n"} {
		var auth, sent string
		c := setup(t, token, func(w http.ResponseWriter, r *http.Request) {
			auth = r.Header.Get("Authorization")
			var body struct {
				Query string `json:"query"`
			}
			json.NewDecoder(r.Body).Decode(&body)
			sent = body.Query
			io.WriteString(w, `{"data":{"me":[{"user_books":[]}]}}`)
		})
		r := c.CurrentlyReading()
		if auth != "Bearer abc" {
			t.Fatalf("token %q sent as %q", token, auth)
		}
		if !strings.Contains(sent, "status_id: {_eq: 2}") {
			t.Fatalf("query = %s", sent)
		}
		if !r.Available || r.Books == nil || len(r.Books) != 0 {
			t.Fatalf("empty shelf = %+v", r)
		}
	}
}

func TestUnexpectedCachedFieldsDegrade(t *testing.T) {
	body := `{"data":{"me":[{"user_books":[{"book":{"title":"Odd","slug":"","cached_image":"nope","cached_contributors":{"x":1}}}]}]}}`
	r := setup(t, "tok", respond(body)).CurrentlyReading()
	if !r.Available || r.Books[0].Title != "Odd" || r.Books[0].CoverURL != "" || len(r.Books[0].Authors) != 0 || r.Books[0].URL != "" {
		t.Fatalf("reading = %+v", r)
	}
}

func TestFailuresReportUnavailable(t *testing.T) {
	for name, h := range map[string]http.HandlerFunc{
		"graphql error": respond(`{"errors":[{"message":"depth exceeded"}]}`),
		"no user":       respond(`{"data":{"me":[]}}`),
		"null user":     respond(`{"data":{"me":null}}`),
		"bad json":      respond(`<html>`),
		"401":           func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(401) },
	} {
		t.Run(name, func(t *testing.T) {
			r := setup(t, "tok", h).CurrentlyReading()
			if r.Available || r.Books == nil {
				t.Fatalf("reading = %+v", r)
			}
		})
	}
}

func TestCachesAndKeepsLastGoodList(t *testing.T) {
	var calls atomic.Int32
	var fail atomic.Bool
	c := setup(t, "tok", func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		if fail.Load() {
			w.WriteHeader(500)
			return
		}
		io.WriteString(w, `{"data":{"me":[{"user_books":[`+book+`]}]}}`)
	})
	c.CurrentlyReading()
	c.CurrentlyReading()
	if calls.Load() != 1 {
		t.Fatalf("calls = %d", calls.Load())
	}
	fail.Store(true)
	c.cachedUntil = time.Time{}
	r := c.CurrentlyReading()
	if calls.Load() != 2 || !r.Available || len(r.Books) != 1 {
		t.Fatalf("calls=%d reading=%+v", calls.Load(), r)
	}
	if wait := time.Until(c.cachedUntil); wait > failureTTL {
		t.Fatalf("failure cached too long: %v", wait)
	}
}
