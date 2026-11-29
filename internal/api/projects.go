package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/labstack/echo/v4"

	"portfolio/internal/photos"
	"portfolio/internal/store"
)

// SVG is deliberately absent: it can carry scripts.
var photoExtensions = map[string]string{
	"image/jpeg": ".jpg",
	"image/png":  ".png",
	"image/gif":  ".gif",
	"image/webp": ".webp",
}

// photoName matches the names savePhoto generates, and nothing else.
var photoName = regexp.MustCompile(`^[0-9a-f]{32}\.(jpg|png|gif|webp)$`)

var photoTypes = map[string]string{".jpg": "image/jpeg", ".png": "image/png", ".gif": "image/gif", ".webp": "image/webp"}

type projectBody struct {
	Slug        string   `json:"slug"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	RepoURL     string   `json:"repo_url"`
	DemoURL     string   `json:"demo_url"`
	PostSlug    string   `json:"post_slug"`
	InProgress  bool     `json:"in_progress"`
	SortOrder   int      `json:"sort_order"`
	Skills      []string `json:"skills"`
}

func (b projectBody) input() (store.ProjectInput, error) {
	in := store.ProjectInput{
		Slug:        store.Slugify(b.Slug),
		Name:        strings.TrimSpace(b.Name),
		Description: strings.TrimSpace(b.Description),
		RepoURL:     strings.TrimSpace(b.RepoURL),
		DemoURL:     strings.TrimSpace(b.DemoURL),
		PostSlug:    strings.TrimSpace(b.PostSlug),
		InProgress:  b.InProgress,
		SortOrder:   b.SortOrder,
		Skills:      b.Skills,
	}
	if in.Name == "" {
		return in, badRequest("name is required")
	}
	if in.RepoURL != "" {
		if _, err := store.ValidateRepoURL(in.RepoURL); err != nil {
			return in, badRequest(err.Error())
		}
	}
	if in.DemoURL != "" {
		if err := store.ValidateWebURL(in.DemoURL); err != nil {
			return in, badRequest("demo_url " + err.Error())
		}
	}
	return in, nil
}

func (s *server) listProjects(c echo.Context) error {
	projects, err := s.Store.ListProjects(c.Request().Context(), c.QueryParam("skill"))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, projects)
}

func (s *server) getProject(c echo.Context) error {
	project, err := s.Store.ProjectBySlug(c.Request().Context(), c.Param("slug"))
	if err != nil {
		return storeError(err)
	}
	return c.JSON(http.StatusOK, project)
}

// createProject takes a multipart form, because every project needs a photo.
func (s *server) createProject(c echo.Context) error {
	fh, err := c.FormFile("photo")
	if err != nil {
		return badRequest("an image is required in the \"photo\" form field")
	}
	form, err := c.MultipartForm()
	if err != nil {
		return badRequest("invalid multipart form")
	}
	body := projectBody{
		Slug:        c.FormValue("slug"),
		Name:        c.FormValue("name"),
		Description: c.FormValue("description"),
		RepoURL:     c.FormValue("repo_url"),
		DemoURL:     c.FormValue("demo_url"),
		PostSlug:    c.FormValue("post_slug"),
		Skills:      splitList(form.Value["skills"]),
	}
	if raw := c.FormValue("sort_order"); raw != "" {
		if body.SortOrder, err = strconv.Atoi(raw); err != nil {
			return badRequest("sort_order must be a number")
		}
	}
	if raw := c.FormValue("in_progress"); raw != "" {
		if body.InProgress, err = strconv.ParseBool(raw); err != nil {
			return badRequest("in_progress must be true or false")
		}
	}
	in, err := body.input()
	if err != nil {
		return err
	}
	if in.Slug == "" {
		if in.Slug = store.Slugify(in.Name); in.Slug == "" {
			return badRequest("could not derive a slug from the name; provide one")
		}
	}
	filename, err := s.savePhoto(c.Request().Context(), fh)
	if err != nil {
		return err
	}
	project, err := s.Store.CreateProject(c.Request().Context(), in, filename)
	if err != nil {
		s.removePhoto(c.Request().Context(), filename)
		return storeError(err)
	}
	return c.JSON(http.StatusCreated, project)
}

// updateProject replaces all metadata with the JSON body; the photo is kept.
func (s *server) updateProject(c echo.Context) error {
	id, err := pathID(c)
	if err != nil {
		return err
	}
	var body projectBody
	if err := c.Bind(&body); err != nil {
		return badRequest("invalid JSON body")
	}
	in, err := body.input()
	if err != nil {
		return err
	}
	project, err := s.Store.UpdateProject(c.Request().Context(), id, in)
	if err != nil {
		return storeError(err)
	}
	return c.JSON(http.StatusOK, project)
}

func (s *server) replaceProjectPhoto(c echo.Context) error {
	id, err := pathID(c)
	if err != nil {
		return err
	}
	fh, err := c.FormFile("photo")
	if err != nil {
		return badRequest("an image is required in the \"photo\" form field")
	}
	filename, err := s.savePhoto(c.Request().Context(), fh)
	if err != nil {
		return err
	}
	project, old, err := s.Store.ReplaceProjectPhoto(c.Request().Context(), id, filename)
	if err != nil {
		s.removePhoto(c.Request().Context(), filename)
		return storeError(err)
	}
	s.removePhoto(c.Request().Context(), old)
	return c.JSON(http.StatusOK, project)
}

func (s *server) deleteProject(c echo.Context) error {
	id, err := pathID(c)
	if err != nil {
		return err
	}
	filename, err := s.Store.DeleteProject(c.Request().Context(), id)
	if err != nil {
		return storeError(err)
	}
	s.removePhoto(c.Request().Context(), filename)
	return c.NoContent(http.StatusNoContent)
}

// savePhoto checks the file's real content type, ignoring the client's claim,
// and stores it under a random name.
func (s *server) savePhoto(ctx context.Context, fh *multipart.FileHeader) (string, error) {
	if fh.Size > s.MaxUploadMB<<20 {
		return "", echo.NewHTTPError(http.StatusRequestEntityTooLarge, "photo is too large")
	}
	src, err := fh.Open()
	if err != nil {
		return "", err
	}
	defer src.Close()

	head := make([]byte, 512)
	n, err := io.ReadFull(src, head)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return "", err
	}
	ext, ok := photoExtensions[http.DetectContentType(head[:n])]
	if !ok {
		return "", echo.NewHTTPError(http.StatusUnsupportedMediaType, "photo must be a JPEG, PNG, GIF or WebP image")
	}
	if _, err := src.Seek(0, io.SeekStart); err != nil {
		return "", err
	}

	random := make([]byte, 16)
	if _, err := rand.Read(random); err != nil {
		return "", err
	}
	filename := hex.EncodeToString(random) + ext
	if err := s.Photos.Put(ctx, filename, photoTypes[ext], src, fh.Size); err != nil {
		return "", err
	}
	return filename, nil
}

// removePhoto deletes a photo that is no longer referenced. It carries on if
// the request is cancelled, so a dropped connection doesn't leave it behind.
func (s *server) removePhoto(ctx context.Context, filename string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if err := s.Photos.Delete(ctx, filename); err != nil {
		s.Logger.Warn("could not remove photo", "file", filename, "error", err)
	}
}

// servePhoto streams a photo from object storage. Names are random and never
// reused, so browsers and CDNs may cache them for good.
func (s *server) servePhoto(c echo.Context) error {
	name := c.Param("file")
	if !photoName.MatchString(name) {
		return echo.ErrNotFound
	}
	ctx := c.Request().Context()
	var obj photos.Object
	var err error
	if c.Request().Method == http.MethodHead {
		obj, err = s.Photos.Head(ctx, name)
	} else {
		obj, err = s.Photos.Get(ctx, name)
	}
	if errors.Is(err, photos.ErrNotFound) {
		return echo.ErrNotFound
	}
	if err != nil {
		return err
	}
	h := c.Response().Header()
	h.Set("Cache-Control", "public, max-age=31536000, immutable")
	h.Set(echo.HeaderContentLength, strconv.FormatInt(obj.Size, 10))
	if obj.ETag != "" {
		h.Set("ETag", obj.ETag)
	}
	// The type comes from the name savePhoto chose, not from stored metadata.
	ctype := photoTypes[name[strings.LastIndexByte(name, '.'):]]
	if obj.Body == nil {
		h.Set(echo.HeaderContentType, ctype)
		return c.NoContent(http.StatusOK)
	}
	defer obj.Body.Close()
	return c.Stream(http.StatusOK, ctype, obj.Body)
}
