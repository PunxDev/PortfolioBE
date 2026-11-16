// Package api exposes the HTTP interface.
package api

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"

	"portfolio/internal/hardcover"
	"portfolio/internal/photos"
	"portfolio/internal/spotify"
	"portfolio/internal/store"
)

type Deps struct {
	Store       *store.Store
	AdminKey    string
	Photos      *photos.Store
	MaxUploadMB int64
	CORSOrigins []string
	Spotify     *spotify.Client   // nil when not configured
	Hardcover   *hardcover.Client // nil when not configured
	Logger      *slog.Logger
}

type server struct{ Deps }

func New(d Deps) *echo.Echo {
	s := &server{d}
	e := echo.New()
	e.HideBanner, e.HidePort = true, true

	e.Use(middleware.Recover())
	e.Use(middleware.RequestLoggerWithConfig(middleware.RequestLoggerConfig{
		// The path only: the Spotify callback carries an auth code in its query.
		LogURIPath: true, LogMethod: true, LogStatus: true, LogLatency: true, LogError: true, HandleError: true,
		LogValuesFunc: func(_ echo.Context, v middleware.RequestLoggerValues) error {
			d.Logger.Info("request", "method", v.Method, "path", v.URIPath, "status", v.Status, "latency", v.Latency, "error", v.Error)
			return nil
		},
	}))
	e.Use(middleware.Secure())
	// Echo treats an empty origin list as "*", so only enable CORS when configured.
	if len(d.CORSOrigins) > 0 {
		e.Use(middleware.CORSWithConfig(middleware.CORSConfig{
			AllowOrigins: d.CORSOrigins,
			AllowMethods: []string{http.MethodGet, http.MethodHead},
		}))
	}

	e.GET("/healthz", s.health)
	e.GET("/uploads/:file", s.servePhoto)
	e.HEAD("/uploads/:file", s.servePhoto)

	pub := e.Group("/api")
	pub.GET("/posts", s.listPosts)
	pub.GET("/posts/:slug", s.getPost)
	pub.GET("/tags", s.listTags)
	pub.GET("/projects", s.listProjects)
	pub.GET("/projects/:slug", s.getProject)
	pub.GET("/skills", s.listSkills)
	pub.GET("/work", s.listWork)
	pub.GET("/resume", s.getResume)
	pub.GET("/now/listening", s.nowListening)
	pub.GET("/now/recently-played", s.recentlyPlayed)
	pub.GET("/now/reading", s.nowReading)
	pub.GET("/now/recently-read", s.recentlyRead)
	pub.GET("/spotify/callback", s.spotifyCallback)

	// Authentication runs first so anonymous callers cannot send large bodies.
	admin := e.Group("/api/admin", requireAdmin(d.AdminKey), middleware.BodyLimit(fmt.Sprintf("%dM", d.MaxUploadMB+1)))
	admin.GET("/posts", s.adminListPosts)
	admin.GET("/posts/:id", s.adminGetPost)
	admin.POST("/posts", s.createPost)
	admin.PATCH("/posts/:id", s.updatePost)
	admin.DELETE("/posts/:id", s.deletePost)
	admin.POST("/projects", s.createProject)
	admin.PUT("/projects/:id", s.updateProject)
	admin.PUT("/projects/:id/photo", s.replaceProjectPhoto)
	admin.DELETE("/projects/:id", s.deleteProject)
	admin.POST("/skill-categories", s.createCategory)
	admin.PUT("/skill-categories/:id", s.updateCategory)
	admin.DELETE("/skill-categories/:id", s.deleteCategory)
	admin.POST("/skills", s.createSkill)
	admin.PUT("/skills/:id", s.updateSkill)
	admin.DELETE("/skills/:id", s.deleteSkill)
	admin.POST("/work", s.createWork)
	admin.PUT("/work/:id", s.updateWork)
	admin.DELETE("/work/:id", s.deleteWork)
	admin.PUT("/resume/basics", putSetting(s, basicsSetting, validateBasics))
	admin.DELETE("/resume/basics", deleteSetting(s, basicsSetting))
	admin.PUT("/resume/education", putSetting(s, educationSetting, validateEducation))
	admin.DELETE("/resume/education", deleteSetting(s, educationSetting))
	admin.PUT("/resume/certificates", putSetting(s, certificatesSetting, validateCertificates))
	admin.DELETE("/resume/certificates", deleteSetting(s, certificatesSetting))
	admin.POST("/spotify/authorize", s.spotifyAuthorize)
	admin.GET("/spotify/status", s.spotifyStatus)
	return e
}

func requireAdmin(key string) echo.MiddlewareFunc {
	want := sha256.Sum256([]byte(key))
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			token, ok := strings.CutPrefix(c.Request().Header.Get(echo.HeaderAuthorization), "Bearer ")
			got := sha256.Sum256([]byte(token))
			if !ok || subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
				return echo.NewHTTPError(http.StatusUnauthorized, "invalid or missing API key")
			}
			return next(c)
		}
	}
}

func (s *server) health(c echo.Context) error {
	if err := s.Store.Ping(c.Request().Context()); err != nil {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "database unavailable")
	}
	return c.JSON(http.StatusOK, map[string]string{"status": "ok"})
}

// storeError maps store errors to HTTP errors. Anything unexpected stays a
// plain error, which Echo reports as a generic 500.
func storeError(err error) error {
	switch {
	case errors.Is(err, store.ErrNotFound):
		return echo.NewHTTPError(http.StatusNotFound, "not found")
	case errors.Is(err, store.ErrConflict):
		return echo.NewHTTPError(http.StatusConflict, "a record with that name or slug already exists")
	case errors.Is(err, store.ErrInUse):
		return echo.NewHTTPError(http.StatusConflict, "record is still in use")
	case errors.Is(err, store.ErrInvalidRef):
		return badRequest(err.Error())
	}
	return err
}

func badRequest(msg string) error { return echo.NewHTTPError(http.StatusBadRequest, msg) }

func pathID(c echo.Context) (int64, error) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		return 0, badRequest("id must be a number")
	}
	return id, nil
}

// splitList flattens repeated and comma-separated form values.
func splitList(values []string) []string {
	out := []string{}
	for _, v := range values {
		for _, item := range strings.Split(v, ",") {
			if item = strings.TrimSpace(item); item != "" {
				out = append(out, item)
			}
		}
	}
	return out
}
