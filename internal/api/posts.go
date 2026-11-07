package api

import (
	"io"
	"mime/multipart"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/labstack/echo/v4"

	"portfolio/internal/markdown"
	"portfolio/internal/store"
)

const (
	maxMarkdownBytes = 2 << 20
	defaultPerPage   = 10
	maxPerPage       = 50
)

type postPage struct {
	Items   []store.Post `json:"items"`
	Total   int          `json:"total"`
	Page    int          `json:"page"`
	PerPage int          `json:"per_page"`
}

func (s *server) listPosts(c echo.Context) error      { return s.respondPosts(c, false) }
func (s *server) adminListPosts(c echo.Context) error { return s.respondPosts(c, true) }

func (s *server) respondPosts(c echo.Context, includeDrafts bool) error {
	page, _ := strconv.Atoi(c.QueryParam("page"))
	page = max(page, 1)
	perPage, err := strconv.Atoi(c.QueryParam("per_page"))
	if err != nil || perPage < 1 {
		perPage = defaultPerPage
	}
	perPage = min(perPage, maxPerPage)

	posts, total, err := s.Store.ListPosts(c.Request().Context(), store.PostFilter{
		Tag:           c.QueryParam("tag"),
		Query:         strings.TrimSpace(c.QueryParam("q")),
		Page:          page,
		PerPage:       perPage,
		IncludeDrafts: includeDrafts,
	})
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, postPage{Items: posts, Total: total, Page: page, PerPage: perPage})
}

func (s *server) getPost(c echo.Context) error {
	post, err := s.Store.PublishedPostBySlug(c.Request().Context(), c.Param("slug"))
	if err != nil {
		return storeError(err)
	}
	return c.JSON(http.StatusOK, post)
}

func (s *server) adminGetPost(c echo.Context) error {
	id, err := pathID(c)
	if err != nil {
		return err
	}
	post, err := s.Store.PostByID(c.Request().Context(), id)
	if err != nil {
		return storeError(err)
	}
	return c.JSON(http.StatusOK, post)
}

func (s *server) listTags(c echo.Context) error {
	tags, err := s.Store.ListTags(c.Request().Context())
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, tags)
}

// createPost takes a multipart form: a markdown "file" plus title, and
// optionally slug, summary, tags and published.
func (s *server) createPost(c echo.Context) error {
	fh, err := c.FormFile("file")
	if err != nil {
		return badRequest("a markdown file is required in the \"file\" form field")
	}
	source, err := readMarkdown(fh)
	if err != nil {
		return err
	}
	rendered, err := markdown.Render(source)
	if err != nil {
		return err
	}
	form, err := c.MultipartForm()
	if err != nil {
		return badRequest("invalid multipart form")
	}

	title := strings.TrimSpace(c.FormValue("title"))
	if title == "" {
		return badRequest("title is required")
	}
	slug := store.Slugify(c.FormValue("slug"))
	if slug == "" {
		slug = store.Slugify(title)
	}
	if slug == "" {
		return badRequest("could not derive a slug from the title; provide one")
	}
	published := true
	if raw := c.FormValue("published"); raw != "" {
		if published, err = strconv.ParseBool(raw); err != nil {
			return badRequest("published must be true or false")
		}
	}
	post, err := s.Store.CreatePost(c.Request().Context(), store.PostInput{
		Slug:        slug,
		Title:       title,
		Summary:     strings.TrimSpace(c.FormValue("summary")),
		ContentMD:   source,
		ContentHTML: rendered,
		Published:   published,
		Tags:        splitList(form.Value["tags"]),
	})
	if err != nil {
		return storeError(err)
	}
	return c.JSON(http.StatusCreated, post)
}

// updatePost takes the same form as createPost. Only supplied fields change,
// so a corrected file can be uploaded on its own.
func (s *server) updatePost(c echo.Context) error {
	id, err := pathID(c)
	if err != nil {
		return err
	}
	form, err := c.MultipartForm()
	if err != nil {
		return badRequest("expected a multipart form")
	}
	field := func(name string) *string {
		if v, ok := form.Value[name]; ok && len(v) > 0 {
			trimmed := strings.TrimSpace(v[0])
			return &trimmed
		}
		return nil
	}

	patch := store.PostPatch{Title: field("title"), Summary: field("summary")}
	if patch.Title != nil && *patch.Title == "" {
		return badRequest("title cannot be empty")
	}
	if raw := field("slug"); raw != nil {
		slug := store.Slugify(*raw)
		if slug == "" {
			return badRequest("slug has no usable characters")
		}
		patch.Slug = &slug
	}
	if raw := field("published"); raw != nil {
		published, err := strconv.ParseBool(*raw)
		if err != nil {
			return badRequest("published must be true or false")
		}
		patch.Published = &published
	}
	if values, ok := form.Value["tags"]; ok {
		tags := splitList(values)
		patch.Tags = &tags
	}
	if files := form.File["file"]; len(files) > 0 {
		source, err := readMarkdown(files[0])
		if err != nil {
			return err
		}
		rendered, err := markdown.Render(source)
		if err != nil {
			return err
		}
		patch.ContentMD, patch.ContentHTML = &source, &rendered
	}

	post, err := s.Store.UpdatePost(c.Request().Context(), id, patch)
	if err != nil {
		return storeError(err)
	}
	return c.JSON(http.StatusOK, post)
}

func (s *server) deletePost(c echo.Context) error {
	id, err := pathID(c)
	if err != nil {
		return err
	}
	if err := s.Store.DeletePost(c.Request().Context(), id); err != nil {
		return storeError(err)
	}
	return c.NoContent(http.StatusNoContent)
}

func readMarkdown(fh *multipart.FileHeader) (string, error) {
	switch strings.ToLower(filepath.Ext(fh.Filename)) {
	case ".md", ".markdown":
	default:
		return "", badRequest("file must have a .md or .markdown extension")
	}
	f, err := fh.Open()
	if err != nil {
		return "", err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxMarkdownBytes+1))
	if err != nil {
		return "", err
	}
	if len(data) > maxMarkdownBytes {
		return "", echo.NewHTTPError(http.StatusRequestEntityTooLarge, "markdown file is too large")
	}
	if !utf8.Valid(data) {
		return "", badRequest("markdown file must be UTF-8 text")
	}
	if strings.TrimSpace(string(data)) == "" {
		return "", badRequest("markdown file is empty")
	}
	return string(data), nil
}
