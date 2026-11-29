package api

import (
	"net/http"
	"strings"

	"github.com/labstack/echo/v4"

	"portfolio/internal/store"
)

type categoryBody struct {
	Name      string `json:"name"`
	SortOrder int    `json:"sort_order"`
}

type skillBody struct {
	Name     string `json:"name"`
	Category string `json:"category"` // category slug
	URL      string `json:"url"`
}

func (s *server) listSkills(c echo.Context) error {
	cats, err := s.Store.ListSkillsByCategory(c.Request().Context())
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, cats)
}

func bindCategory(c echo.Context) (categoryBody, error) {
	var b categoryBody
	if err := c.Bind(&b); err != nil {
		return b, badRequest("invalid JSON body")
	}
	b.Name = strings.TrimSpace(b.Name)
	if store.Slugify(b.Name) == "" {
		return b, badRequest("name is required")
	}
	return b, nil
}

func (s *server) createCategory(c echo.Context) error {
	b, err := bindCategory(c)
	if err != nil {
		return err
	}
	cat, err := s.Store.CreateCategory(c.Request().Context(), b.Name, b.SortOrder)
	if err != nil {
		return storeError(err)
	}
	return c.JSON(http.StatusCreated, cat)
}

func (s *server) updateCategory(c echo.Context) error {
	id, err := pathID(c)
	if err != nil {
		return err
	}
	b, err := bindCategory(c)
	if err != nil {
		return err
	}
	cat, err := s.Store.UpdateCategory(c.Request().Context(), id, b.Name, b.SortOrder)
	if err != nil {
		return storeError(err)
	}
	return c.JSON(http.StatusOK, cat)
}

func (s *server) deleteCategory(c echo.Context) error {
	id, err := pathID(c)
	if err != nil {
		return err
	}
	if err := s.Store.DeleteCategory(c.Request().Context(), id); err != nil {
		return storeError(err)
	}
	return c.NoContent(http.StatusNoContent)
}

func bindSkill(c echo.Context) (skillBody, error) {
	var b skillBody
	if err := c.Bind(&b); err != nil {
		return b, badRequest("invalid JSON body")
	}
	b.Name = strings.TrimSpace(b.Name)
	if store.Slugify(b.Name) == "" {
		return b, badRequest("name is required")
	}
	if b.Category == "" {
		return b, badRequest("category is required")
	}
	b.URL = strings.TrimSpace(b.URL)
	if b.URL != "" {
		if err := store.ValidateWebURL(b.URL); err != nil {
			return b, badRequest("url " + err.Error())
		}
	}
	return b, nil
}

func (s *server) createSkill(c echo.Context) error {
	b, err := bindSkill(c)
	if err != nil {
		return err
	}
	skill, err := s.Store.CreateSkill(c.Request().Context(), b.Name, b.Category, b.URL)
	if err != nil {
		return storeError(err)
	}
	return c.JSON(http.StatusCreated, skill)
}

func (s *server) updateSkill(c echo.Context) error {
	id, err := pathID(c)
	if err != nil {
		return err
	}
	b, err := bindSkill(c)
	if err != nil {
		return err
	}
	skill, err := s.Store.UpdateSkill(c.Request().Context(), id, b.Name, b.Category, b.URL)
	if err != nil {
		return storeError(err)
	}
	return c.JSON(http.StatusOK, skill)
}

func (s *server) deleteSkill(c echo.Context) error {
	id, err := pathID(c)
	if err != nil {
		return err
	}
	if err := s.Store.DeleteSkill(c.Request().Context(), id); err != nil {
		return storeError(err)
	}
	return c.NoContent(http.StatusNoContent)
}
