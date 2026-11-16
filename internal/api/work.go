package api

import (
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/labstack/echo/v4"

	"portfolio/internal/markdown"
	"portfolio/internal/store"
)

const monthLayout = "2006-01"

type workBody struct {
	Company    string  `json:"company"`
	Title      string  `json:"title"`
	Location   string  `json:"location"`
	CompanyURL string  `json:"company_url"`
	StartDate  string  `json:"start_date"` // YYYY-MM
	EndDate    *string `json:"end_date"`   // YYYY-MM, or null for a current role
	// EmploymentType is full_time or part_time, and defaults to full_time.
	EmploymentType string   `json:"employment_type"`
	Startup        bool     `json:"startup"`
	Description    string   `json:"description"`
	Skills         []string `json:"skills"`
}

func bindWork(c echo.Context) (store.WorkInput, error) {
	var b workBody
	if err := c.Bind(&b); err != nil {
		return store.WorkInput{}, badRequest("invalid JSON body")
	}
	in := store.WorkInput{
		Company:        strings.TrimSpace(b.Company),
		Title:          strings.TrimSpace(b.Title),
		Location:       strings.TrimSpace(b.Location),
		CompanyURL:     strings.TrimSpace(b.CompanyURL),
		StartDate:      b.StartDate,
		EndDate:        b.EndDate,
		EmploymentType: strings.TrimSpace(b.EmploymentType),
		Startup:        b.Startup,
		DescriptionMD:  strings.TrimSpace(b.Description),
		Skills:         b.Skills,
	}
	if in.Company == "" || in.Title == "" {
		return in, badRequest("company and title are required")
	}
	if in.EmploymentType == "" {
		in.EmploymentType = store.FullTime
	}
	if !slices.Contains(store.EmploymentTypes, in.EmploymentType) {
		return in, badRequest("employment_type must be one of: " + strings.Join(store.EmploymentTypes, ", "))
	}
	if in.CompanyURL != "" {
		if err := store.ValidateWebURL(in.CompanyURL); err != nil {
			return in, badRequest("company_url " + err.Error())
		}
	}
	start, err := time.Parse(monthLayout, in.StartDate)
	if err != nil {
		return in, badRequest("start_date must use the format YYYY-MM")
	}
	if in.EndDate != nil {
		end, err := time.Parse(monthLayout, *in.EndDate)
		if err != nil {
			return in, badRequest("end_date must use the format YYYY-MM")
		}
		if end.Before(start) {
			return in, badRequest("end_date cannot be before start_date")
		}
	}
	if in.DescriptionHTML, err = markdown.Render(in.DescriptionMD); err != nil {
		return in, err
	}
	return in, nil
}

func (s *server) listWork(c echo.Context) error {
	entries, err := s.Store.ListWork(c.Request().Context())
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, entries)
}

func (s *server) createWork(c echo.Context) error {
	in, err := bindWork(c)
	if err != nil {
		return err
	}
	entry, err := s.Store.CreateWork(c.Request().Context(), in)
	if err != nil {
		return storeError(err)
	}
	return c.JSON(http.StatusCreated, entry)
}

func (s *server) updateWork(c echo.Context) error {
	id, err := pathID(c)
	if err != nil {
		return err
	}
	in, err := bindWork(c)
	if err != nil {
		return err
	}
	entry, err := s.Store.UpdateWork(c.Request().Context(), id, in)
	if err != nil {
		return storeError(err)
	}
	return c.JSON(http.StatusOK, entry)
}

func (s *server) deleteWork(c echo.Context) error {
	id, err := pathID(c)
	if err != nil {
		return err
	}
	if err := s.Store.DeleteWork(c.Request().Context(), id); err != nil {
		return storeError(err)
	}
	return c.NoContent(http.StatusNoContent)
}
