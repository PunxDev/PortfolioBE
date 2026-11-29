package store

import (
	"context"
	"database/sql"
	"fmt"
)

// PostRef links a project to a blog post. Path is the site route for the post.
type PostRef struct {
	Slug      string `json:"slug"`
	Title     string `json:"title"`
	Path      string `json:"path"`
	Published bool   `json:"published"`
}

type Project struct {
	ID          int64    `json:"id"`
	Slug        string   `json:"slug"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	PhotoURL    string   `json:"photo_url"`
	RepoURL     string   `json:"repo_url,omitempty"`
	RepoHost    string   `json:"repo_host,omitempty"`
	DemoURL     string   `json:"demo_url,omitempty"`
	Post        *PostRef `json:"post,omitempty"`
	InProgress  bool     `json:"in_progress"`
	SortOrder   int      `json:"sort_order"`
	Skills      []Skill  `json:"skills"`
	CreatedAt   string   `json:"created_at"`
	UpdatedAt   string   `json:"updated_at"`

	photoFilename string
}

type ProjectInput struct {
	Slug, Name, Description, RepoURL, DemoURL, PostSlug string
	SortOrder                                           int
	InProgress                                          bool
	Skills                                              []string
}

const projectSelect = `SELECT p.id, p.slug, p.name, p.description, p.photo_filename, p.repo_url, p.demo_url,
	p.in_progress, p.sort_order, p.created_at, p.updated_at, po.slug, po.title, po.published
	FROM projects p LEFT JOIN posts po ON po.id = p.post_id `

func scanProject(row interface{ Scan(...any) error }, includeDrafts bool) (Project, error) {
	var p Project
	var postSlug, postTitle sql.NullString
	var postPublished sql.NullBool
	if err := row.Scan(&p.ID, &p.Slug, &p.Name, &p.Description, &p.photoFilename, &p.RepoURL, &p.DemoURL,
		&p.InProgress, &p.SortOrder, textTime{&p.CreatedAt}, textTime{&p.UpdatedAt}, &postSlug, &postTitle, &postPublished); err != nil {
		return p, err
	}
	p.PhotoURL = "/uploads/" + p.photoFilename
	p.RepoHost = repoHost(p.RepoURL)
	p.Skills = []Skill{}
	if postSlug.Valid && (postPublished.Bool || includeDrafts) {
		p.Post = &PostRef{Slug: postSlug.String, Title: postTitle.String, Path: "/blog/" + postSlug.String, Published: postPublished.Bool}
	}
	return p, nil
}

func postIDForSlug(ctx context.Context, q querier, slug string) (any, error) {
	if slug == "" {
		return nil, nil
	}
	var id int64
	err := q.QueryRowContext(ctx, `SELECT id FROM posts WHERE slug = $1`, slug).Scan(&id)
	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("%w: unknown post %q", ErrInvalidRef, slug)
	}
	return id, err
}

func (s *Store) CreateProject(ctx context.Context, in ProjectInput, photoFilename string) (Project, error) {
	var id int64
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		postID, err := postIDForSlug(ctx, tx, in.PostSlug)
		if err != nil {
			return err
		}
		ts := now()
		err = tx.QueryRowContext(ctx, `INSERT INTO projects
			(slug, name, description, photo_filename, repo_url, demo_url, post_id, in_progress, sort_order, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $10) RETURNING id`,
			in.Slug, in.Name, in.Description, photoFilename, in.RepoURL, in.DemoURL, postID, in.InProgress, in.SortOrder, ts).Scan(&id)
		if err != nil {
			return err
		}
		return setSkillLinks(ctx, tx, "project_skills", "project_id", id, in.Skills)
	})
	if err != nil {
		return Project{}, mapErr(err)
	}
	return s.projectByID(ctx, id)
}

// UpdateProject replaces a project's metadata. An empty Slug keeps the current one.
func (s *Store) UpdateProject(ctx context.Context, id int64, in ProjectInput) (Project, error) {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		postID, err := postIDForSlug(ctx, tx, in.PostSlug)
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `UPDATE projects SET slug = COALESCE(NULLIF($1, ''), slug), name = $2, description = $3,
			repo_url = $4, demo_url = $5, post_id = $6, in_progress = $7, sort_order = $8, updated_at = $9 WHERE id = $10`,
			in.Slug, in.Name, in.Description, in.RepoURL, in.DemoURL, postID, in.InProgress, in.SortOrder, now(), id)
		if err != nil {
			return err
		}
		if err := requireRow(res); err != nil {
			return err
		}
		return setSkillLinks(ctx, tx, "project_skills", "project_id", id, in.Skills)
	})
	if err != nil {
		return Project{}, mapErr(err)
	}
	return s.projectByID(ctx, id)
}

// ReplaceProjectPhoto stores a new photo and returns the project and the old filename.
func (s *Store) ReplaceProjectPhoto(ctx context.Context, id int64, filename string) (Project, string, error) {
	var old string
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, `SELECT photo_filename FROM projects WHERE id = $1 FOR UPDATE`, id).Scan(&old); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE projects SET photo_filename = $1, updated_at = $2 WHERE id = $3`, filename, now(), id)
		return err
	})
	if err != nil {
		return Project{}, "", mapErr(err)
	}
	p, err := s.projectByID(ctx, id)
	return p, old, err
}

// DeleteProject removes a project and returns its photo filename for cleanup.
func (s *Store) DeleteProject(ctx context.Context, id int64) (string, error) {
	var filename string
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, `SELECT photo_filename FROM projects WHERE id = $1 FOR UPDATE`, id).Scan(&filename); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM projects WHERE id = $1`, id)
		return err
	})
	return filename, mapErr(err)
}

// ListProjects returns projects, optionally only those using the given skill slug.
func (s *Store) ListProjects(ctx context.Context, skill string) ([]Project, error) {
	query, args := projectSelect, []any{}
	if skill != "" {
		query += `WHERE EXISTS (SELECT 1 FROM project_skills ps JOIN skills s ON s.id = ps.skill_id
			WHERE ps.project_id = p.id AND s.slug = $1) `
		args = append(args, skill)
	}
	rows, err := s.db.QueryContext(ctx, query+`ORDER BY p.sort_order, p.created_at DESC, p.id DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	projects := []Project{}
	for rows.Next() {
		p, err := scanProject(rows, false)
		if err != nil {
			return nil, err
		}
		projects = append(projects, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	return projects, s.attachProjectSkills(ctx, projects)
}

// ProjectBySlug is the public lookup, so links to draft posts are hidden.
func (s *Store) ProjectBySlug(ctx context.Context, slug string) (Project, error) {
	return s.oneProject(ctx, `WHERE p.slug = $1`, slug, false)
}

func (s *Store) projectByID(ctx context.Context, id int64) (Project, error) {
	return s.oneProject(ctx, `WHERE p.id = $1`, id, true)
}

func (s *Store) oneProject(ctx context.Context, cond string, arg any, includeDrafts bool) (Project, error) {
	p, err := scanProject(s.db.QueryRowContext(ctx, projectSelect+cond, arg), includeDrafts)
	if err != nil {
		return Project{}, mapErr(err)
	}
	projects := []Project{p}
	if err := s.attachProjectSkills(ctx, projects); err != nil {
		return Project{}, err
	}
	return projects[0], nil
}

func (s *Store) attachProjectSkills(ctx context.Context, projects []Project) error {
	ids := make([]int64, len(projects))
	for i := range projects {
		ids[i] = projects[i].ID
	}
	linked, err := s.linkedSkills(ctx, "project_skills", "project_id", ids)
	if err != nil {
		return err
	}
	for i := range projects {
		if sk, ok := linked[projects[i].ID]; ok {
			projects[i].Skills = sk
		}
	}
	return nil
}
