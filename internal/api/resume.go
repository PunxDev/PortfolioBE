package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/mail"
	"strings"
	"time"

	"github.com/labstack/echo/v4"

	"portfolio/internal/markdown"
	"portfolio/internal/store"
)

// The JSON Resume schema version this output follows.
const resumeSchema = "https://raw.githubusercontent.com/jsonresume/resume-schema/v1.0.0/schema.json"

// Keys in the settings table for the sections saved through the admin API.
const (
	basicsSetting       = "resume_basics"
	educationSetting    = "resume_education"
	certificatesSetting = "resume_certificates"
)

// resumeBasics is the JSON Resume "basics" section. Unknown fields are
// rejected when it is saved, so a typo doesn't silently disappear.
type resumeBasics struct {
	Name     string          `json:"name,omitempty"`
	Label    string          `json:"label,omitempty"`
	Image    string          `json:"image,omitempty"`
	Email    string          `json:"email,omitempty"`
	Phone    string          `json:"phone,omitempty"`
	URL      string          `json:"url,omitempty"`
	Summary  string          `json:"summary,omitempty"`
	Location *resumeLocation `json:"location,omitempty"`
	Profiles []resumeProfile `json:"profiles,omitempty"`
}

type resumeLocation struct {
	Address     string `json:"address,omitempty"`
	PostalCode  string `json:"postalCode,omitempty"`
	City        string `json:"city,omitempty"`
	CountryCode string `json:"countryCode,omitempty"`
	Region      string `json:"region,omitempty"`
}

type resumeProfile struct {
	Network  string `json:"network,omitempty"`
	Username string `json:"username,omitempty"`
	URL      string `json:"url,omitempty"`
}

type resumeWork struct {
	Name       string   `json:"name"`
	Position   string   `json:"position"`
	URL        string   `json:"url,omitempty"`
	Location   string   `json:"location,omitempty"`
	StartDate  string   `json:"startDate"`
	EndDate    string   `json:"endDate,omitempty"` // omitted for a current role
	Summary    string   `json:"summary,omitempty"`
	Highlights []string `json:"highlights"`
	Keywords   []string `json:"keywords"` // not in the schema, which allows extra fields
	// Also not in the schema. Same values as /api/work.
	EmploymentType string `json:"employmentType"`
	Startup        bool   `json:"startup"`
}

type resumeSkill struct {
	Name     string   `json:"name"`
	Keywords []string `json:"keywords"`
}

type resumeProject struct {
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	URL         string   `json:"url,omitempty"`
	Repository  string   `json:"repository,omitempty"` // not in the schema
	Keywords    []string `json:"keywords"`
}

// resumeEducation and resumeCertificate are JSON Resume entries, saved as
// lists through the admin API rather than built from other records.
type resumeEducation struct {
	Institution string   `json:"institution"`
	URL         string   `json:"url,omitempty"`
	Area        string   `json:"area,omitempty"`
	StudyType   string   `json:"studyType,omitempty"`
	StartDate   string   `json:"startDate,omitempty"`
	EndDate     string   `json:"endDate,omitempty"`
	Score       string   `json:"score,omitempty"`
	Courses     []string `json:"courses,omitempty"`
}

type resumeCertificate struct {
	Name   string `json:"name"`
	Date   string `json:"date,omitempty"`
	URL    string `json:"url,omitempty"`
	Issuer string `json:"issuer,omitempty"`
}

type resume struct {
	Schema       string              `json:"$schema"`
	Basics       *resumeBasics       `json:"basics,omitempty"`
	Work         []resumeWork        `json:"work"`
	Education    []resumeEducation   `json:"education"`
	Certificates []resumeCertificate `json:"certificates"`
	Skills       []resumeSkill       `json:"skills"`
	Projects     []resumeProject     `json:"projects"`
}

func (s *server) getResume(c echo.Context) error {
	ctx := c.Request().Context()
	var basics resumeBasics
	hasBasics, err := loadSetting(ctx, s.Store, basicsSetting, &basics)
	if err != nil {
		return err
	}
	education := []resumeEducation{}
	if _, err := loadSetting(ctx, s.Store, educationSetting, &education); err != nil {
		return err
	}
	certificates := []resumeCertificate{}
	if _, err := loadSetting(ctx, s.Store, certificatesSetting, &certificates); err != nil {
		return err
	}
	work, err := s.Store.ListWork(ctx)
	if err != nil {
		return err
	}
	cats, err := s.Store.ListSkillsByCategory(ctx)
	if err != nil {
		return err
	}
	projects, err := s.Store.ListProjects(ctx, "")
	if err != nil {
		return err
	}

	r := resume{Schema: resumeSchema, Work: []resumeWork{}, Education: education, Certificates: certificates,
		Skills: []resumeSkill{}, Projects: []resumeProject{}}
	if hasBasics {
		r.Basics = &basics
	}
	// A list saved as JSON null comes back nil.
	if r.Education == nil {
		r.Education = []resumeEducation{}
	}
	if r.Certificates == nil {
		r.Certificates = []resumeCertificate{}
	}
	for _, w := range work {
		summary, highlights := markdown.Split(w.DescriptionMD)
		entry := resumeWork{
			Name: w.Company, Position: w.Title, URL: w.CompanyURL, Location: w.Location,
			StartDate: w.StartDate, Summary: summary, Highlights: highlights, Keywords: skillNames(w.Skills),
			EmploymentType: w.EmploymentType, Startup: w.Startup,
		}
		if w.EndDate != nil {
			entry.EndDate = *w.EndDate
		}
		r.Work = append(r.Work, entry)
	}
	for _, cat := range cats {
		if len(cat.Skills) > 0 {
			r.Skills = append(r.Skills, resumeSkill{Name: cat.Name, Keywords: skillNames(cat.Skills)})
		}
	}
	for _, p := range projects {
		url := p.DemoURL
		if url == "" {
			url = p.RepoURL
		}
		r.Projects = append(r.Projects, resumeProject{
			Name: p.Name, Description: p.Description, URL: url, Repository: p.RepoURL, Keywords: skillNames(p.Skills),
		})
	}
	return c.JSON(http.StatusOK, r)
}

func skillNames(skills []store.Skill) []string {
	names := make([]string, len(skills))
	for i, sk := range skills {
		names[i] = sk.Name
	}
	return names
}

// loadSetting decodes a saved section into dst and reports whether it was set.
func loadSetting(ctx context.Context, st *store.Store, key string, dst any) (bool, error) {
	raw, err := st.GetSetting(ctx, key)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal([]byte(raw), dst)
}

// putSetting saves a request body of type T as a resume section. Unknown
// fields are rejected, so a typo is reported rather than silently dropped.
func putSetting[T any](s *server, key string, validate func(T) error) echo.HandlerFunc {
	return func(c echo.Context) error {
		body, err := io.ReadAll(c.Request().Body)
		if err != nil {
			return badRequest("could not read body")
		}
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.DisallowUnknownFields()
		var v T
		if err := dec.Decode(&v); err != nil {
			return badRequest("invalid body: " + err.Error())
		}
		if dec.More() {
			return badRequest("body must hold a single JSON value")
		}
		if err := validate(v); err != nil {
			return err
		}
		stored, err := json.Marshal(v)
		if err != nil {
			return err
		}
		if err := s.Store.SetSetting(c.Request().Context(), key, string(stored)); err != nil {
			return err
		}
		return c.JSON(http.StatusOK, v)
	}
}

func deleteSetting(s *server, key string) echo.HandlerFunc {
	return func(c echo.Context) error {
		if err := s.Store.DeleteSetting(c.Request().Context(), key); err != nil {
			return err
		}
		return c.NoContent(http.StatusNoContent)
	}
}

// optionalURL checks a link field, which may be empty.
func optionalURL(field, v string) error {
	if v == "" {
		return nil
	}
	if err := store.ValidateWebURL(v); err != nil {
		return badRequest(field + " " + err.Error())
	}
	return nil
}

// optionalDate checks a JSON Resume date: YYYY, YYYY-MM or YYYY-MM-DD.
func optionalDate(field, v string) error {
	if v == "" {
		return nil
	}
	for _, layout := range []string{"2006", "2006-01", "2006-01-02"} {
		if t, err := time.Parse(layout, v); err == nil && t.Format(layout) == v {
			return nil
		}
	}
	return badRequest(field + " must use the format YYYY, YYYY-MM or YYYY-MM-DD")
}

func validateBasics(b resumeBasics) error {
	if err := optionalURL("url", b.URL); err != nil {
		return err
	}
	if err := optionalURL("image", b.Image); err != nil {
		return err
	}
	for _, p := range b.Profiles {
		if err := optionalURL("profile url", p.URL); err != nil {
			return err
		}
	}
	if b.Email != "" {
		if a, err := mail.ParseAddress(b.Email); err != nil || a.Address != b.Email {
			return badRequest("email must be a plain email address")
		}
	}
	if b.Location != nil && b.Location.CountryCode != "" && len(b.Location.CountryCode) != 2 {
		return badRequest("location.countryCode must be a two-letter code, such as US")
	}
	return nil
}

func validateEducation(list []resumeEducation) error {
	for i, e := range list {
		at := fmt.Sprintf("education[%d].", i)
		if strings.TrimSpace(e.Institution) == "" {
			return badRequest(at + "institution is required")
		}
		for _, err := range []error{
			optionalURL(at+"url", e.URL), optionalDate(at+"startDate", e.StartDate), optionalDate(at+"endDate", e.EndDate),
		} {
			if err != nil {
				return err
			}
		}
		// Dates of different precision compare correctly as text, except that
		// "2020" sorts before "2020-05" although it covers it.
		if e.StartDate != "" && e.EndDate != "" && e.EndDate < e.StartDate && !strings.HasPrefix(e.StartDate, e.EndDate) {
			return badRequest(at + "endDate cannot be before startDate")
		}
	}
	return nil
}

func validateCertificates(list []resumeCertificate) error {
	for i, cert := range list {
		at := fmt.Sprintf("certificates[%d].", i)
		if strings.TrimSpace(cert.Name) == "" {
			return badRequest(at + "name is required")
		}
		if err := optionalURL(at+"url", cert.URL); err != nil {
			return err
		}
		if err := optionalDate(at+"date", cert.Date); err != nil {
			return err
		}
	}
	return nil
}
