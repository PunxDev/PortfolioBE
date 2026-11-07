package store

import (
	"errors"
	"net/url"
	"strings"
)

var repoHosts = map[string]string{"github.com": "github", "codeberg.org": "codeberg"}

// ValidateRepoURL requires an https GitHub or Codeberg repository URL and
// returns the host label ("github" or "codeberg").
func ValidateRepoURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", errors.New("repo_url is not a valid URL")
	}
	label, ok := repoHosts[strings.ToLower(u.Host)]
	if u.Scheme != "https" || !ok || u.User != nil {
		return "", errors.New("repo_url must be an https://github.com or https://codeberg.org link")
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return "", errors.New("repo_url must point to a repository (owner/name)")
	}
	return label, nil
}

// ValidateWebURL requires an absolute http(s) URL, which keeps schemes such as
// javascript: out of links rendered by the front end.
func ValidateWebURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("must be an absolute http or https URL")
	}
	return nil
}

func repoHost(raw string) string {
	label, err := ValidateRepoURL(raw)
	if err != nil {
		return ""
	}
	return label
}
