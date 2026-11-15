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

const book = `{"book":{"title":"Dune","slug":"dune","pages":412,"cached_image":{"url":"http://img/dune"},
	"cached_contributors":[{"author":{"name":"Frank Herbert"},"contribution":null}]},
	"edition":{"pages":600},"user_book_reads":[{"progress_pages":150,"edition":{"pages":500}}]}`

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
			if b.PagesRead == nil || *b.PagesRead != 150 || b.PagesTotal == nil || *b.PagesTotal != 500 {
				t.Fatalf("pages = %v / %v, want 150 / 500 from the read's edition", b.PagesRead, b.PagesTotal)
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

func TestPageCountFallbacks(t *testing.T) {
	ptr := func(n int) *int { return &n }
	for name, tc := range map[string]struct {
		entry       string
		read, total *int
	}{
		"shelved edition": {`"edition":{"pages":300},"user_book_reads":[{"progress_pages":0,"edition":null}]`, ptr(0), ptr(300)},
		"book pages":      {`"edition":{"pages":0},"user_book_reads":[{"progress_pages":20,"edition":{"pages":null}}]`, ptr(20), ptr(412)},
		"no read":         {`"edition":null,"user_book_reads":[]`, nil, ptr(412)},
	} {
		t.Run(name, func(t *testing.T) {
			body := `{"data":{"me":[{"user_books":[{"book":{"title":"Dune","pages":412},` + tc.entry + `}]}]}}`
			b := setup(t, "tok", respond(body)).CurrentlyReading().Books[0]
			eq := func(got, want *int) bool {
				return (got == nil && want == nil) || (got != nil && want != nil && *got == *want)
			}
			if !eq(b.PagesRead, tc.read) || !eq(b.PagesTotal, tc.total) {
				t.Fatalf("pages = %v / %v", b.PagesRead, b.PagesTotal)
			}
		})
	}
}

func TestRecentlyRead(t *testing.T) {
	var sent string
	c := setup(t, "tok", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Query string `json:"query"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		sent = body.Query
		io.WriteString(w, `{"data":{"me":[{"user_books":[
			{"last_read_date":"2026-10-30","book":{"title":"Dune","slug":"dune","pages":412,"cached_contributors":[{"author":{"name":"Frank Herbert"}}]},"edition":{"pages":500}},
			{"last_read_date":"2026-09-01T00:00:00+00:00","book":{"title":"Emma","pages":0}},
			{"last_read_date":null,"book":{"title":"Undated"}}]}]}}`)
	})
	r := c.RecentlyRead()
	for _, want := range []string{"status_id: {_eq: 3}", "last_read_date: desc_nulls_last", "limit: 5"} {
		if !strings.Contains(sent, want) {
			t.Fatalf("query lacks %q: %s", want, sent)
		}
	}
	if !r.Available || len(r.Books) != 3 {
		t.Fatalf("recent = %+v", r)
	}
	dune, emma, undated := r.Books[0], r.Books[1], r.Books[2]
	if dune.Title != "Dune" || dune.FinishedOn != "2026-10-30" || dune.Authors[0] != "Frank Herbert" ||
		dune.PagesTotal == nil || *dune.PagesTotal != 500 || dune.PagesRead != nil {
		t.Fatalf("dune = %+v", dune)
	}
	if emma.FinishedOn != "2026-09-01" || emma.PagesTotal != nil || undated.FinishedOn != "" {
		t.Fatalf("emma = %+v, undated = %+v", emma, undated)
	}
}

func TestShelvesCacheSeparately(t *testing.T) {
	var calls atomic.Int32
	c := setup(t, "tok", func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var body struct {
			Query string `json:"query"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		title := "Current"
		if strings.Contains(body.Query, "RecentlyRead") {
			title = "Finished"
		}
		io.WriteString(w, `{"data":{"me":[{"user_books":[{"book":{"title":"`+title+`"}}]}]}}`)
	})
	for i := 0; i < 2; i++ {
		if got := c.CurrentlyReading().Books[0].Title; got != "Current" {
			t.Fatalf("current = %s", got)
		}
		if got := c.RecentlyRead().Books[0].Title; got != "Finished" {
			t.Fatalf("recent = %s", got)
		}
	}
	if calls.Load() != 2 {
		t.Fatalf("calls = %d, want one per shelf", calls.Load())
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
	c.current.until = time.Time{}
	r := c.CurrentlyReading()
	if calls.Load() != 2 || !r.Available || len(r.Books) != 1 {
		t.Fatalf("calls=%d reading=%+v", calls.Load(), r)
	}
	if wait := time.Until(c.current.until); wait > failureTTL {
		t.Fatalf("failure cached too long: %v", wait)
	}
}
