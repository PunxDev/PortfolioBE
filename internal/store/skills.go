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
	res, err := s.db.ExecContext(ctx, `INSERT INTO skill_categories (name, slug, sort_order) VALUES (?, ?, ?)`, name, slug, sortOrder)
	if err != nil {
		return SkillCategory{}, mapErr(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return SkillCategory{}, err
	}
	return SkillCategory{ID: id, Name: name, Slug: slug, SortOrder: sortOrder, Skills: []Skill{}}, nil
}

func (s *Store) UpdateCategory(ctx context.Context, id int64, name string, sortOrder int) (SkillCategory, error) {
	slug := Slugify(name)
	res, err := s.db.ExecContext(ctx, `UPDATE skill_categories SET name = ?, slug = ?, sort_order = ? WHERE id = ?`, name, slug, sortOrder, id)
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
	res, err := s.db.ExecContext(ctx, `DELETE FROM skill_categories WHERE id = ?`, id)
	if err != nil {
		return mapErr(err)
	}
	return requireRow(res)
}

func categoryID(ctx context.Context, q querier, slug string) (int64, error) {
	var id int64
	err := q.QueryRowContext(ctx, `SELECT id FROM skill_categories WHERE slug = ?`, slug).Scan(&id)
	if err == sql.ErrNoRows {
		return 0, fmt.Errorf("%w: unknown category %q", ErrInvalidRef, slug)
	}
	return id, err
}

func (s *Store) CreateSkill(ctx context.Context, name, category string) (Skill, error) {
	catID, err := categoryID(ctx, s.db, category)
	if err != nil {
		return Skill{}, err
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO skills (name, slug, category_id) VALUES (?, ?, ?)`, name, Slugify(name), catID)
	if err != nil {
		return Skill{}, mapErr(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Skill{}, err
	}
	return s.skillByID(ctx, id)
}

func (s *Store) UpdateSkill(ctx context.Context, id int64, name, category string) (Skill, error) {
	catID, err := categoryID(ctx, s.db, category)
	if err != nil {
		return Skill{}, err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE skills SET name = ?, slug = ?, category_id = ? WHERE id = ?`, name, Slugify(name), catID, id)
	if err != nil {
		return Skill{}, mapErr(err)
	}
	if err := requireRow(res); err != nil {
		return Skill{}, err
	}
	return s.skillByID(ctx, id)
}

func (s *Store) DeleteSkill(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM skills WHERE id = ?`, id)
	if err != nil {
		return mapErr(err)
	}
	return requireRow(res)
}

func (s *Store) skillByID(ctx context.Context, id int64) (Skill, error) {
	var sk Skill
	err := s.db.QueryRowContext(ctx, `SELECT s.id, s.name, s.slug, c.name FROM skills s
		JOIN skill_categories c ON c.id = s.category_id WHERE s.id = ?`, id).Scan(&sk.ID, &sk.Name, &sk.Slug, &sk.Category)
	return sk, mapErr(err)
}

// ListSkillsByCategory returns every category, including empty ones, with its skills.
func (s *Store) ListSkillsByCategory(ctx context.Context) ([]SkillCategory, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT c.id, c.name, c.slug, c.sort_order, s.id, s.name, s.slug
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
		var name, slug sql.NullString
		if err := rows.Scan(&c.ID, &c.Name, &c.Slug, &c.SortOrder, &id, &name, &slug); err != nil {
			return nil, err
		}
		if len(cats) == 0 || cats[len(cats)-1].ID != c.ID {
			c.Skills = []Skill{}
			cats = append(cats, c)
		}
		if id.Valid {
			last := &cats[len(cats)-1]
			last.Skills = append(last.Skills, Skill{ID: id.Int64, Name: name.String, Slug: slug.String, Category: last.Name})
		}
	}
	return cats, rows.Err()
}

// setSkillLinks replaces the rows in a join table (project_skills or work_skills).
// table and ownerCol are always constants from this package.
func setSkillLinks(ctx context.Context, tx *sql.Tx, table, ownerCol string, ownerID int64, slugs []string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE `+ownerCol+` = ?`, ownerID); err != nil {
		return err
	}
	for _, slug := range slugs {
		var skillID int64
		err := tx.QueryRowContext(ctx, `SELECT id FROM skills WHERE slug = ?`, slug).Scan(&skillID)
		if err == sql.ErrNoRows {
			return fmt.Errorf("%w: unknown skill %q", ErrInvalidRef, slug)
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO `+table+` (`+ownerCol+`, skill_id) VALUES (?, ?)`, ownerID, skillID); err != nil {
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
	rows, err := s.db.QueryContext(ctx, `SELECT l.`+ownerCol+`, s.id, s.name, s.slug, c.name FROM `+table+` l
		JOIN skills s ON s.id = l.skill_id JOIN skill_categories c ON c.id = s.category_id
		WHERE l.`+ownerCol+` IN (`+placeholders(len(ids))+`) ORDER BY s.name`, int64Args(ids)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var owner int64
		var sk Skill
		if err := rows.Scan(&owner, &sk.ID, &sk.Name, &sk.Slug, &sk.Category); err != nil {
			return nil, err
		}
		out[owner] = append(out[owner], sk)
	}
	return out, rows.Err()
}
