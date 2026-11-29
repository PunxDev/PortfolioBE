package store

import (
	"context"
	"database/sql"
	"fmt"
)

type Skill struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Slug     string `json:"slug"`
	Category string `json:"category"`
	URL      string `json:"url,omitempty"`
}

type SkillCategory struct {
	ID        int64   `json:"id"`
	Name      string  `json:"name"`
	Slug      string  `json:"slug"`
	SortOrder int     `json:"sort_order"`
	Skills    []Skill `json:"skills"`
}

func (s *Store) CreateCategory(ctx context.Context, name string, sortOrder int) (SkillCategory, error) {
	slug := Slugify(name)
	var id int64
	err := s.db.QueryRowContext(ctx, `INSERT INTO skill_categories (name, slug, sort_order) VALUES ($1, $2, $3) RETURNING id`,
		name, slug, sortOrder).Scan(&id)
	if err != nil {
		return SkillCategory{}, mapErr(err)
	}
	return SkillCategory{ID: id, Name: name, Slug: slug, SortOrder: sortOrder, Skills: []Skill{}}, nil
}

func (s *Store) UpdateCategory(ctx context.Context, id int64, name string, sortOrder int) (SkillCategory, error) {
	slug := Slugify(name)
	res, err := s.db.ExecContext(ctx, `UPDATE skill_categories SET name = $1, slug = $2, sort_order = $3 WHERE id = $4`, name, slug, sortOrder, id)
	if err != nil {
		return SkillCategory{}, mapErr(err)
	}
	if err := requireRow(res); err != nil {
		return SkillCategory{}, err
	}
	cats, err := s.ListSkillsByCategory(ctx)
	if err != nil {
		return SkillCategory{}, err
	}
	for _, c := range cats {
		if c.ID == id {
			return c, nil
		}
	}
	return SkillCategory{}, ErrNotFound
}

// DeleteCategory fails with ErrInUse while the category still has skills.
func (s *Store) DeleteCategory(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM skill_categories WHERE id = $1`, id)
	if err != nil {
		return mapErr(err)
	}
	return requireRow(res)
}

func categoryID(ctx context.Context, q querier, slug string) (int64, error) {
	var id int64
	err := q.QueryRowContext(ctx, `SELECT id FROM skill_categories WHERE slug = $1`, slug).Scan(&id)
	if err == sql.ErrNoRows {
		return 0, fmt.Errorf("%w: unknown category %q", ErrInvalidRef, slug)
	}
	return id, err
}

func (s *Store) CreateSkill(ctx context.Context, name, category, url string) (Skill, error) {
	catID, err := categoryID(ctx, s.db, category)
	if err != nil {
		return Skill{}, err
	}
	var id int64
	err = s.db.QueryRowContext(ctx, `INSERT INTO skills (name, slug, category_id, url) VALUES ($1, $2, $3, $4) RETURNING id`,
		name, Slugify(name), catID, url).Scan(&id)
	if err != nil {
		return Skill{}, mapErr(err)
	}
	return s.skillByID(ctx, id)
}

func (s *Store) UpdateSkill(ctx context.Context, id int64, name, category, url string) (Skill, error) {
	catID, err := categoryID(ctx, s.db, category)
	if err != nil {
		return Skill{}, err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE skills SET name = $1, slug = $2, category_id = $3, url = $4 WHERE id = $5`,
		name, Slugify(name), catID, url, id)
	if err != nil {
		return Skill{}, mapErr(err)
	}
	if err := requireRow(res); err != nil {
		return Skill{}, err
	}
	return s.skillByID(ctx, id)
}

func (s *Store) DeleteSkill(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM skills WHERE id = $1`, id)
	if err != nil {
		return mapErr(err)
	}
	return requireRow(res)
}

func (s *Store) skillByID(ctx context.Context, id int64) (Skill, error) {
	var sk Skill
	err := s.db.QueryRowContext(ctx, `SELECT s.id, s.name, s.slug, c.name, s.url FROM skills s
		JOIN skill_categories c ON c.id = s.category_id WHERE s.id = $1`, id).Scan(&sk.ID, &sk.Name, &sk.Slug, &sk.Category, &sk.URL)
	return sk, mapErr(err)
}

// ListSkillsByCategory returns every category, including empty ones, with its skills.
func (s *Store) ListSkillsByCategory(ctx context.Context) ([]SkillCategory, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT c.id, c.name, c.slug, c.sort_order, s.id, s.name, s.slug, s.url
		FROM skill_categories c LEFT JOIN skills s ON s.category_id = c.id
		ORDER BY c.sort_order, c.name, s.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cats := []SkillCategory{}
	for rows.Next() {
		var c SkillCategory
		var id sql.NullInt64
		var name, slug, url sql.NullString
		if err := rows.Scan(&c.ID, &c.Name, &c.Slug, &c.SortOrder, &id, &name, &slug, &url); err != nil {
			return nil, err
		}
		if len(cats) == 0 || cats[len(cats)-1].ID != c.ID {
			c.Skills = []Skill{}
			cats = append(cats, c)
		}
		if id.Valid {
			last := &cats[len(cats)-1]
			last.Skills = append(last.Skills, Skill{ID: id.Int64, Name: name.String, Slug: slug.String, Category: last.Name, URL: url.String})
		}
	}
	return cats, rows.Err()
}

// setSkillLinks replaces the rows in a join table (project_skills or work_skills).
// table and ownerCol are always constants from this package.
func setSkillLinks(ctx context.Context, tx *sql.Tx, table, ownerCol string, ownerID int64, slugs []string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE `+ownerCol+` = $1`, ownerID); err != nil {
		return err
	}
	for _, slug := range slugs {
		var skillID int64
		err := tx.QueryRowContext(ctx, `SELECT id FROM skills WHERE slug = $1`, slug).Scan(&skillID)
		if err == sql.ErrNoRows {
			return fmt.Errorf("%w: unknown skill %q", ErrInvalidRef, slug)
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO `+table+` (`+ownerCol+`, skill_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`, ownerID, skillID); err != nil {
			return err
		}
	}
	return nil
}

// linkedSkills loads skills for a set of owners, keyed by owner ID.
func (s *Store) linkedSkills(ctx context.Context, table, ownerCol string, ids []int64) (map[int64][]Skill, error) {
	out := make(map[int64][]Skill, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	var a args
	rows, err := s.db.QueryContext(ctx, `SELECT l.`+ownerCol+`, s.id, s.name, s.slug, c.name, s.url FROM `+table+` l
		JOIN skills s ON s.id = l.skill_id JOIN skill_categories c ON c.id = s.category_id
		WHERE l.`+ownerCol+` IN (`+a.addIDs(ids)+`) ORDER BY s.name`, a...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var owner int64
		var sk Skill
		if err := rows.Scan(&owner, &sk.ID, &sk.Name, &sk.Slug, &sk.Category, &sk.URL); err != nil {
			return nil, err
		}
		out[owner] = append(out[owner], sk)
	}
	return out, rows.Err()
}
