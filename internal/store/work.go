package store

import (
	"context"
	"database/sql"
)

// Employment types. The database only accepts these values.
const (
	FullTime = "full_time"
	PartTime = "part_time"
)

// EmploymentTypes lists the accepted employment types.
var EmploymentTypes = []string{FullTime, PartTime}

type WorkEntry struct {
	ID              int64   `json:"id"`
	Company         string  `json:"company"`
	Title           string  `json:"title"`
	Location        string  `json:"location,omitempty"`
	CompanyURL      string  `json:"company_url,omitempty"`
	StartDate       string  `json:"start_date"`
	EndDate         *string `json:"end_date"`
	Current         bool    `json:"current"`
	EmploymentType  string  `json:"employment_type"`
	Startup         bool    `json:"startup"`
	DescriptionMD   string  `json:"description_markdown"`
	DescriptionHTML string  `json:"description_html"`
	Skills          []Skill `json:"skills"`
	CreatedAt       string  `json:"created_at"`
	UpdatedAt       string  `json:"updated_at"`
}

type WorkInput struct {
	Company, Title, Location, CompanyURL, StartDate string
	EndDate                                         *string
	EmploymentType                                  string
	Startup                                         bool
	DescriptionMD, DescriptionHTML                  string
	Skills                                          []string
}

const workSelect = `SELECT id, company, title, location, company_url, start_date, end_date,
	employment_type, startup, description_md, description_html, created_at, updated_at FROM work_history `

func scanWork(row interface{ Scan(...any) error }) (WorkEntry, error) {
	var w WorkEntry
	var end sql.NullString
	if err := row.Scan(&w.ID, &w.Company, &w.Title, &w.Location, &w.CompanyURL, &w.StartDate, &end,
		&w.EmploymentType, &w.Startup, &w.DescriptionMD, &w.DescriptionHTML, textTime{&w.CreatedAt}, textTime{&w.UpdatedAt}); err != nil {
		return w, err
	}
	if end.Valid {
		w.EndDate = &end.String
	}
	w.Current = !end.Valid
	w.Skills = []Skill{}
	return w, nil
}

func (s *Store) CreateWork(ctx context.Context, in WorkInput) (WorkEntry, error) {
	var id int64
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		ts := now()
		err := tx.QueryRowContext(ctx, `INSERT INTO work_history
			(company, title, location, company_url, start_date, end_date, employment_type, startup,
			 description_md, description_html, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $11) RETURNING id`,
			in.Company, in.Title, in.Location, in.CompanyURL, in.StartDate, in.EndDate, in.EmploymentType, in.Startup,
			in.DescriptionMD, in.DescriptionHTML, ts).Scan(&id)
		if err != nil {
			return err
		}
		return setSkillLinks(ctx, tx, "work_skills", "work_id", id, in.Skills)
	})
	if err != nil {
		return WorkEntry{}, mapErr(err)
	}
	return s.workByID(ctx, id)
}

func (s *Store) UpdateWork(ctx context.Context, id int64, in WorkInput) (WorkEntry, error) {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE work_history SET company = $1, title = $2, location = $3, company_url = $4,
			start_date = $5, end_date = $6, employment_type = $7, startup = $8, description_md = $9, description_html = $10,
			updated_at = $11 WHERE id = $12`,
			in.Company, in.Title, in.Location, in.CompanyURL, in.StartDate, in.EndDate, in.EmploymentType, in.Startup,
			in.DescriptionMD, in.DescriptionHTML, now(), id)
		if err != nil {
			return err
		}
		if err := requireRow(res); err != nil {
			return err
		}
		return setSkillLinks(ctx, tx, "work_skills", "work_id", id, in.Skills)
	})
	if err != nil {
		return WorkEntry{}, mapErr(err)
	}
	return s.workByID(ctx, id)
}

func (s *Store) DeleteWork(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM work_history WHERE id = $1`, id)
	if err != nil {
		return err
	}
	return requireRow(res)
}

// ListWork returns current roles first, then the rest, newest first.
func (s *Store) ListWork(ctx context.Context) ([]WorkEntry, error) {
	rows, err := s.db.QueryContext(ctx, workSelect+`ORDER BY end_date IS NOT NULL, end_date DESC, start_date DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	entries := []WorkEntry{}
	for rows.Next() {
		w, err := scanWork(rows)
		if err != nil {
			return nil, err
		}
		entries = append(entries, w)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	return entries, s.attachWorkSkills(ctx, entries)
}

func (s *Store) workByID(ctx context.Context, id int64) (WorkEntry, error) {
	w, err := scanWork(s.db.QueryRowContext(ctx, workSelect+`WHERE id = $1`, id))
	if err != nil {
		return WorkEntry{}, mapErr(err)
	}
	entries := []WorkEntry{w}
	if err := s.attachWorkSkills(ctx, entries); err != nil {
		return WorkEntry{}, err
	}
	return entries[0], nil
}

func (s *Store) attachWorkSkills(ctx context.Context, entries []WorkEntry) error {
	ids := make([]int64, len(entries))
	for i := range entries {
		ids[i] = entries[i].ID
	}
	linked, err := s.linkedSkills(ctx, "work_skills", "work_id", ids)
	if err != nil {
		return err
	}
	for i := range entries {
		if sk, ok := linked[entries[i].ID]; ok {
			entries[i].Skills = sk
		}
	}
	return nil
}
