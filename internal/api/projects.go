package api

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/labstack/echo/v4"

	"portfolio/internal/store"
)

// SVG is deliberately absent: it can carry scripts.
var photoExtensions = map[string]string{
	"image/jpeg": ".jpg",
	"image/png":  ".png",
	"image/gif":  ".gif",
	"image/webp": ".webp",
}

type projectBody struct {
	Slug        string   `json:"slug"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	RepoURL     string   `json:"repo_url"`
	DemoURL     string   `json:"demo_url"`
	PostSlug    string   `json:"post_slug"`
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
	in, err := body.input()
	if err != nil {
		return err
	}
	if in.Slug == "" {
		if in.Slug = store.Slugify(in.Name); in.Slug == "" {
			return badRequest("could not derive a slug from the name; provide one")
		}
	}
	filename, err := s.savePhoto(fh)
	if err != nil {
		return err
	}
	project, err := s.Store.CreateProject(c.Request().Context(), in, filename)
	if err != nil {
		s.removePhoto(filename)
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
	filename, err := s.savePhoto(fh)
	if err != nil {
		return err
	}
	project, old, err := s.Store.ReplaceProjectPhoto(c.Request().Context(), id, filename)
	if err != nil {
		s.removePhoto(filename)
		return storeError(err)
	}
	s.removePhoto(old)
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
	s.removePhoto(filename)
	return c.NoContent(http.StatusNoContent)
}

// savePhoto checks the file's real content type, ignoring the client's claim,
// and stores it under a random name.
func (s *server) savePhoto(fh *multipart.FileHeader) (string, error) {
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
	if err := os.MkdirAll(s.UploadDir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(s.UploadDir, filename)
	dst, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return "", err
	}
	_, err = io.Copy(dst, src)
	if cerr := dst.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(path)
		return "", err
	}
	return filename, nil
}

func (s *server) removePhoto(filename string) {
	if err := os.Remove(filepath.Join(s.UploadDir, filename)); err != nil && !errors.Is(err, os.ErrNotExist) {
		s.Logger.Warn("could not remove photo", "file", filename, "error", err)
	}
}
