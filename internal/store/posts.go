package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

type Tag struct {
	Name  string `json:"name"`
	Slug  string `json:"slug"`
	Count int    `json:"count,omitempty"`
}

type Post struct {
	ID          int64   `json:"id"`
	Slug        string  `json:"slug"`
	Title       string  `json:"title"`
	Summary     string  `json:"summary"`
	ContentMD   string  `json:"content_markdown,omitempty"`
	ContentHTML string  `json:"content_html,omitempty"`
	Published   bool    `json:"published"`
	PublishedAt *string `json:"published_at"`
	CreatedAt   string  `json:"created_at"`
	UpdatedAt   string  `json:"updated_at"`
	Tags        []Tag   `json:"tags"`
}

type PostInput struct {
	Slug, Title, Summary, ContentMD, ContentHTML string
	Published                                    bool
	Tags                                         []string
}

// PostPatch holds optional changes; nil fields are left untouched.
type PostPatch struct {
	Slug, Title, Summary, ContentMD, ContentHTML *string
	Published                                    *bool
	Tags                                         *[]string
}

type PostFilter struct {
	Tag, Query    string
	Page, PerPage int
	IncludeDrafts bool
}

const postCols = `p.id, p.slug, p.title, p.summary, p.published, p.published_at, p.created_at, p.updated_at`

func scanPost(row interface{ Scan(...any) error }, extra ...any) (Post, error) {
	var p Post
	var publishedAt sql.NullString
	dest := append([]any{&p.ID, &p.Slug, &p.Title, &p.Summary, &p.Published, &publishedAt, &p.CreatedAt, &p.UpdatedAt}, extra...)
	if err := row.Scan(dest...); err != nil {
		return p, err
	}
	if publishedAt.Valid {
		p.PublishedAt = &publishedAt.String
	}
	p.Tags = []Tag{}
	return p, nil
}

func (s *Store) CreatePost(ctx context.Context, in PostInput) (Post, error) {
	var id int64
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		ts := now()
		var publishedAt any
		if in.Published {
			publishedAt = ts
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO posts
			(slug, title, summary, content_md, content_html, published, published_at, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			in.Slug, in.Title, in.Summary, in.ContentMD, in.ContentHTML, in.Published, publishedAt, ts, ts)
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		return setPostTags(ctx, tx, id, in.Tags)
	})
	if err != nil {
		return Post{}, mapErr(err)
	}
	return s.PostByID(ctx, id)
}

func (s *Store) UpdatePost(ctx context.Context, id int64, in PostPatch) (Post, error) {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		sets := []string{"updated_at = ?"}
		ts := now()
		args := []any{ts}
		add := func(col string, v any) {
			sets = append(sets, col+" = ?")
			args = append(args, v)
		}
		if in.Slug != nil {
			add("slug", *in.Slug)
		}
		if in.Title != nil {
			add("title", *in.Title)
		}
		if in.Summary != nil {
			add("summary", *in.Summary)
		}
		if in.ContentMD != nil {
			add("content_md", *in.ContentMD)
			add("content_html", *in.ContentHTML)
		}
		if in.Published != nil {
			add("published", *in.Published)
			if *in.Published {
				// Keep the original date when a post is re-published.
				sets = append(sets, "published_at = COALESCE(published_at, ?)")
				args = append(args, ts)
			}
		}
		args = append(args, id)
		res, err := tx.ExecContext(ctx, `UPDATE posts SET `+strings.Join(sets, ", ")+` WHERE id = ?`, args...)
		if err != nil {
			return err
		}
		if err := requireRow(res); err != nil {
			return err
		}
		if in.Tags != nil {
			return setPostTags(ctx, tx, id, *in.Tags)
		}
		return nil
	})
	if err != nil {
		return Post{}, mapErr(err)
	}
	return s.PostByID(ctx, id)
}

func (s *Store) DeletePost(ctx context.Context, id int64) error {
	return mapErr(s.inTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM posts WHERE id = ?`, id)
		if err != nil {
			return err
		}
		if err := requireRow(res); err != nil {
			return err
		}
		return pruneTags(ctx, tx)
	}))
}

func setPostTags(ctx context.Context, tx *sql.Tx, postID int64, names []string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM post_tags WHERE post_id = ?`, postID); err != nil {
		return err
	}
	for _, name := range names {
		name = strings.TrimSpace(name)
		slug := Slugify(name)
		if slug == "" {
			return fmt.Errorf("%w: tag %q has no usable characters", ErrInvalidRef, name)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO tags (name, slug) VALUES (?, ?) ON CONFLICT (slug) DO NOTHING`, name, slug); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO post_tags (post_id, tag_id)
			SELECT ?, id FROM tags WHERE slug = ?`, postID, slug); err != nil {
			return err
		}
	}
	return pruneTags(ctx, tx)
}

func pruneTags(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM tags WHERE id NOT IN (SELECT tag_id FROM post_tags)`)
	return err
}

// ListPosts returns one page of posts without their bodies, plus the total match count.
func (s *Store) ListPosts(ctx context.Context, f PostFilter) ([]Post, int, error) {
	where := []string{"1 = 1"}
	var args []any
	if !f.IncludeDrafts {
		where = append(where, "p.published = 1")
	}
	if f.Tag != "" {
		where = append(where, `EXISTS (SELECT 1 FROM post_tags pt JOIN tags t ON t.id = pt.tag_id
			WHERE pt.post_id = p.id AND t.slug = ?)`)
		args = append(args, f.Tag)
	}
	if f.Query != "" {
		like := "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(f.Query) + "%"
		where = append(where, `(p.title LIKE ? ESCAPE '\' OR p.summary LIKE ? ESCAPE '\' OR p.content_md LIKE ? ESCAPE '\'
			OR EXISTS (SELECT 1 FROM post_tags pt JOIN tags t ON t.id = pt.tag_id
				WHERE pt.post_id = p.id AND t.name LIKE ? ESCAPE '\'))`)
		args = append(args, like, like, like, like)
	}
	cond := strings.Join(where, " AND ")

	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM posts p WHERE `+cond, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+postCols+` FROM posts p WHERE `+cond+`
		ORDER BY COALESCE(p.published_at, p.created_at) DESC, p.id DESC LIMIT ? OFFSET ?`,
		append(args, f.PerPage, (f.Page-1)*f.PerPage)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	posts := []Post{}
	for rows.Next() {
		p, err := scanPost(rows)
		if err != nil {
			return nil, 0, err
		}
		posts = append(posts, p)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	rows.Close()
	return posts, total, s.attachTags(ctx, posts)
}

func (s *Store) PostByID(ctx context.Context, id int64) (Post, error) {
	return s.onePost(ctx, `p.id = ?`, id)
}

// PublishedPostBySlug never returns drafts.
func (s *Store) PublishedPostBySlug(ctx context.Context, slug string) (Post, error) {
	return s.onePost(ctx, `p.slug = ? AND p.published = 1`, slug)
}

func (s *Store) onePost(ctx context.Context, cond string, arg any) (Post, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+postCols+`, p.content_md, p.content_html FROM posts p WHERE `+cond, arg)
	var md, html string
	p, err := scanPost(row, &md, &html)
	if err != nil {
		return Post{}, mapErr(err)
	}
	p.ContentMD, p.ContentHTML = md, html
	posts := []Post{p}
	if err := s.attachTags(ctx, posts); err != nil {
		return Post{}, err
	}
	return posts[0], nil
}

func (s *Store) attachTags(ctx context.Context, posts []Post) error {
	if len(posts) == 0 {
		return nil
	}
	index := make(map[int64]*Post, len(posts))
	ids := make([]int64, len(posts))
	for i := range posts {
		index[posts[i].ID] = &posts[i]
		ids[i] = posts[i].ID
	}
	rows, err := s.db.QueryContext(ctx, `SELECT pt.post_id, t.name, t.slug FROM post_tags pt
		JOIN tags t ON t.id = pt.tag_id WHERE pt.post_id IN (`+placeholders(len(ids))+`) ORDER BY t.name`, int64Args(ids)...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var t Tag
		if err := rows.Scan(&id, &t.Name, &t.Slug); err != nil {
			return err
		}
		index[id].Tags = append(index[id].Tags, t)
	}
	return rows.Err()
}

// ListTags returns tags used by at least one published post.
func (s *Store) ListTags(ctx context.Context) ([]Tag, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT t.name, t.slug, COUNT(*) FROM tags t
		JOIN post_tags pt ON pt.tag_id = t.id
		JOIN posts p ON p.id = pt.post_id AND p.published = 1
		GROUP BY t.id ORDER BY t.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tags := []Tag{}
	for rows.Next() {
		var t Tag
		if err := rows.Scan(&t.Name, &t.Slug, &t.Count); err != nil {
			return nil, err
		}
		tags = append(tags, t)
	}
	return tags, rows.Err()
}
