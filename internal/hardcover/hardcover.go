// Package hardcover reports what the site owner is reading and has read.
package hardcover

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	defaultEndpoint = "https://api.hardcover.app/v1/graphql"
	bookBaseURL     = "https://hardcover.app/books/"
	userAgent       = "portfolio-backend (personal site)"

	cacheTTL     = 15 * time.Minute
	failureTTL   = 2 * time.Minute
	fetchTimeout = 10 * time.Second
)

// status_id 2 is "Currently Reading" and 3 is "Read". The cached_* JSON fields keep the query
// shallow, because Hardcover limits query depth. Progress lives on the latest
// read, and page counts are taken from the edition being read when known.
const currentQuery = `query CurrentlyReading {
  me {
    user_books(where: {status_id: {_eq: 2}}) {
      book { title slug pages cached_image cached_contributors }
      edition { pages }
      user_book_reads(order_by: {id: desc}, limit: 1) {
        progress_pages
        edition { pages }
      }
    }
  }
}`

// RecentLimit is how many finished books RecentlyRead returns.
const RecentLimit = 5

// Books marked read without a date sort last.
var recentQuery = fmt.Sprintf(`query RecentlyRead {
  me {
    user_books(where: {status_id: {_eq: 3}}, order_by: [{last_read_date: desc_nulls_last}, {id: desc}], limit: %d) {
      last_read_date
      book { title slug pages cached_image cached_contributors }
      edition { pages }
    }
  }
}`, RecentLimit)

type Book struct {
	Title    string   `json:"title"`
	Authors  []string `json:"authors"`
	CoverURL string   `json:"cover_url,omitempty"`
	URL      string   `json:"url,omitempty"`
	// PagesRead and PagesTotal are omitted when Hardcover does not know them.
	PagesRead  *int `json:"pages_read,omitempty"`
	PagesTotal *int `json:"pages_total,omitempty"`
	// FinishedOn is the YYYY-MM-DD date a recently read book was finished,
	// omitted when Hardcover has no date.
	FinishedOn string `json:"finished_on,omitempty"`
}

// Reading is the public response. Available is false when Hardcover could not
// be consulted, which is different from not reading anything.
type Reading struct {
	Available bool   `json:"available"`
	Books     []Book `json:"books"`
}

type Client struct {
	endpoint, token string
	http            *http.Client
	log             *slog.Logger

	current, recent shelf
}

// shelf caches one query's result.
type shelf struct {
	mu    sync.Mutex // held across fetches so concurrent visitors share one call
	value Reading
	until time.Time
}

// New creates a client. endpoint may be empty to use Hardcover's API.
func New(token, endpoint string, log *slog.Logger) *Client {
	if endpoint == "" {
		endpoint = defaultEndpoint
	}
	// Accept the token with or without a "Bearer " prefix.
	token = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(token), "Bearer "))
	return &Client{endpoint: endpoint, token: token, http: &http.Client{Timeout: fetchTimeout}, log: log}
}

// CurrentlyReading returns the books on the "Currently Reading" shelf.
func (c *Client) CurrentlyReading() Reading {
	return c.load(&c.current, currentQuery)
}

// RecentlyRead returns the last RecentLimit books finished, newest first.
func (c *Client) RecentlyRead() Reading {
	return c.load(&c.recent, recentQuery)
}

// load returns the shelf's cached list, refreshing it when stale. After a
// failure the last good list is kept, since reading changes slowly.
func (c *Client) load(s *shelf, query string) Reading {
	s.mu.Lock()
	defer s.mu.Unlock()
	if time.Now().Before(s.until) {
		return s.value
	}
	ctx, cancel := context.WithTimeout(context.Background(), fetchTimeout)
	defer cancel()

	books, err := c.fetch(ctx, query)
	if err != nil {
		c.log.Warn("hardcover lookup failed", "error", err)
		s.until = time.Now().Add(failureTTL)
		if !s.value.Available {
			s.value = Reading{Books: []Book{}}
		}
		return s.value
	}
	s.value = Reading{Available: true, Books: books}
	s.until = time.Now().Add(cacheTTL)
	return s.value
}

func (c *Client) fetch(ctx context.Context, query string) ([]Book, error) {
	payload, err := json.Marshal(map[string]string{"query": query})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", userAgent)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("hardcover returned status %d", resp.StatusCode)
	}

	var body struct {
		Data struct {
			Me json.RawMessage `json:"me"`
		} `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, fmt.Errorf("decode hardcover response: %w", err)
	}
	if len(body.Errors) > 0 {
		return nil, fmt.Errorf("hardcover query error: %s", body.Errors[0].Message)
	}
	return parseMe(body.Data.Me)
}

type edition struct {
	Pages *int `json:"pages"`
}

type userBooks struct {
	UserBooks []struct {
		LastReadDate string `json:"last_read_date"`
		Book         struct {
			Title              string          `json:"title"`
			Slug               string          `json:"slug"`
			Pages              *int            `json:"pages"`
			CachedImage        json.RawMessage `json:"cached_image"`
			CachedContributors json.RawMessage `json:"cached_contributors"`
		} `json:"book"`
		Edition *edition `json:"edition"`
		Reads   []struct {
			ProgressPages *int     `json:"progress_pages"`
			Edition       *edition `json:"edition"`
		} `json:"user_book_reads"`
	} `json:"user_books"`
}

// parseMe accepts "me" as either a list or a single object, since the
// published examples do not settle which shape the API returns.
func parseMe(raw json.RawMessage) ([]Book, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil, errors.New("hardcover response has no user")
	}
	var users []userBooks
	if raw[0] == '[' {
		if err := json.Unmarshal(raw, &users); err != nil {
			return nil, fmt.Errorf("decode hardcover user: %w", err)
		}
	} else {
		var one userBooks
		if err := json.Unmarshal(raw, &one); err != nil {
			return nil, fmt.Errorf("decode hardcover user: %w", err)
		}
		users = []userBooks{one}
	}
	if len(users) == 0 {
		return nil, errors.New("hardcover response has no user")
	}
	books := []Book{}
	for _, ub := range users[0].UserBooks {
		b := Book{
			Title:      ub.Book.Title,
			Authors:    parseAuthors(ub.Book.CachedContributors),
			CoverURL:   parseImage(ub.Book.CachedImage),
			FinishedOn: dateOnly(ub.LastReadDate),
		}
		if ub.Book.Slug != "" {
			b.URL = bookBaseURL + ub.Book.Slug
		}
		var readEdition *edition
		if len(ub.Reads) > 0 {
			b.PagesRead = ub.Reads[0].ProgressPages
			readEdition = ub.Reads[0].Edition
		}
		b.PagesTotal = firstPositive(pagesOf(readEdition), pagesOf(ub.Edition), ub.Book.Pages)
		books = append(books, b)
	}
	return books, nil
}

// dateOnly trims a timestamp to its date, in case Hardcover returns one.
func dateOnly(s string) string {
	if len(s) > len("2006-01-02") {
		return s[:len("2006-01-02")]
	}
	return s
}

func pagesOf(e *edition) *int {
	if e == nil {
		return nil
	}
	return e.Pages
}

// firstPositive skips missing and zero page counts, which Hardcover uses for
// editions it has no count for.
func firstPositive(counts ...*int) *int {
	for _, n := range counts {
		if n != nil && *n > 0 {
			return n
		}
	}
	return nil
}

// The cached_* fields are free-form JSON, so a surprising shape loses the
// cover or authors rather than failing the whole response.
func parseImage(raw json.RawMessage) string {
	var img struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(raw, &img); err != nil {
		return ""
	}
	return img.URL
}

func parseAuthors(raw json.RawMessage) []string {
	authors := []string{}
	var contributors []struct {
		Name   string `json:"name"`
		Author struct {
			Name string `json:"name"`
		} `json:"author"`
	}
	if err := json.Unmarshal(raw, &contributors); err != nil {
		return authors
	}
	for _, c := range contributors {
		switch {
		case c.Author.Name != "":
			authors = append(authors, c.Author.Name)
		case c.Name != "":
			authors = append(authors, c.Name)
		}
	}
	return authors
}
