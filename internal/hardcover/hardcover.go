// Package hardcover reports what the site owner is currently reading.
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

// status_id 2 is "Currently Reading". The cached_* JSON fields keep the query
// shallow, because Hardcover limits query depth.
const query = `query CurrentlyReading {
  me {
    user_books(where: {status_id: {_eq: 2}}) {
      book { title slug cached_image cached_contributors }
    }
  }
}`

type Book struct {
	Title    string   `json:"title"`
	Authors  []string `json:"authors"`
	CoverURL string   `json:"cover_url,omitempty"`
	URL      string   `json:"url,omitempty"`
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

	mu          sync.Mutex // held across fetches so concurrent visitors share one call
	cached      Reading
	cachedUntil time.Time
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

// CurrentlyReading returns the cached list, refreshing it when stale. After a
// failure the last good list is kept, since reading changes slowly.
func (c *Client) CurrentlyReading() Reading {
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Now().Before(c.cachedUntil) {
		return c.cached
	}
	ctx, cancel := context.WithTimeout(context.Background(), fetchTimeout)
	defer cancel()

	books, err := c.fetch(ctx)
	if err != nil {
		c.log.Warn("hardcover lookup failed", "error", err)
		c.cachedUntil = time.Now().Add(failureTTL)
		if !c.cached.Available {
			c.cached = Reading{Books: []Book{}}
		}
		return c.cached
	}
	c.cached = Reading{Available: true, Books: books}
	c.cachedUntil = time.Now().Add(cacheTTL)
	return c.cached
}

func (c *Client) fetch(ctx context.Context) ([]Book, error) {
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

type userBooks struct {
	UserBooks []struct {
		Book struct {
			Title              string          `json:"title"`
			Slug               string          `json:"slug"`
			CachedImage        json.RawMessage `json:"cached_image"`
			CachedContributors json.RawMessage `json:"cached_contributors"`
		} `json:"book"`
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
			Title:    ub.Book.Title,
			Authors:  parseAuthors(ub.Book.CachedContributors),
			CoverURL: parseImage(ub.Book.CachedImage),
		}
		if ub.Book.Slug != "" {
			b.URL = bookBaseURL + ub.Book.Slug
		}
		books = append(books, b)
	}
	return books, nil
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
