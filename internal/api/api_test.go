package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"portfolio/internal/photos"
	"portfolio/internal/photos/photostest"
	"portfolio/internal/spotify"
	"portfolio/internal/store"
	"portfolio/internal/storetest"
)

const adminKey = "test-admin-key-test-admin-key-test-admin-key"

var pngBytes = append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 64)...)

type testApp struct {
	t       *testing.T
	handler http.Handler
	photos  *photos.Store
}

func newApp(t *testing.T, mutate ...func(*Deps)) *testApp {
	t.Helper()
	st := storetest.Open(t)
	d := Deps{
		Store: st, Photos: photostest.New(t), AdminKey: adminKey, MaxUploadMB: 1,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	for _, m := range mutate {
		m(&d)
	}
	return &testApp{t: t, handler: New(d), photos: d.Photos}
}

func (a *testApp) do(req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	a.handler.ServeHTTP(rec, req)
	return rec
}

func (a *testApp) get(path string) *httptest.ResponseRecorder {
	return a.do(httptest.NewRequest(http.MethodGet, path, nil))
}

func (a *testApp) admin(method, path string, body any) *httptest.ResponseRecorder {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			a.t.Fatal(err)
		}
		r = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, r)
	req.Header.Set("Authorization", "Bearer "+adminKey)
	req.Header.Set("Content-Type", "application/json")
	return a.do(req)
}

type upload struct {
	field, name string
	data        []byte
}

func (a *testApp) form(method, path string, fields map[string]string, files ...upload) *httptest.ResponseRecorder {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for k, v := range fields {
		w.WriteField(k, v)
	}
	for _, f := range files {
		part, err := w.CreateFormFile(f.field, f.name)
		if err != nil {
			a.t.Fatal(err)
		}
		part.Write(f.data)
	}
	w.Close()
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Authorization", "Bearer "+adminKey)
	req.Header.Set("Content-Type", w.FormDataContentType())
	return a.do(req)
}

func (a *testApp) post(fields map[string]string, md string) *httptest.ResponseRecorder {
	return a.form(http.MethodPost, "/api/admin/posts", fields, upload{"file", "post.md", []byte(md)})
}

func (a *testApp) project(fields map[string]string) *httptest.ResponseRecorder {
	return a.form(http.MethodPost, "/api/admin/projects", fields, upload{"photo", "photo.png", pngBytes})
}

func wantStatus(t *testing.T, rec *httptest.ResponseRecorder, want int) {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("status = %d, want %d; body: %s", rec.Code, want, rec.Body)
	}
}

func decode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode %q: %v", rec.Body, err)
	}
	return v
}

func (a *testApp) uploadCount() int {
	n, err := a.photos.Count(context.Background())
	if err != nil {
		a.t.Fatal(err)
	}
	return n
}

func TestAdminRoutesRequireKey(t *testing.T) {
	a := newApp(t)
	for name, header := range map[string]string{"missing": "", "wrong": "Bearer nope", "no scheme": adminKey} {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/admin/posts", nil)
			if header != "" {
				req.Header.Set("Authorization", header)
			}
			wantStatus(t, a.do(req), http.StatusUnauthorized)
		})
	}
	wantStatus(t, a.admin(http.MethodGet, "/api/admin/posts", nil), http.StatusOK)
}

func TestPostUploadRendersSafely(t *testing.T) {
	a := newApp(t)
	md := "# Hello\n\n<script>alert(1)</script>\n\n[bad](javascript:alert(1))\n\n| a |\n|---|\n| b |\n"
	rec := a.post(map[string]string{"title": "Hello World", "summary": "Hi", "tags": "Go, Web Dev"}, md)
	wantStatus(t, rec, http.StatusCreated)
	p := decode[store.Post](t, rec)
	if p.Slug != "hello-world" || !p.Published || p.PublishedAt == nil {
		t.Fatalf("unexpected post: %+v", p)
	}
	if strings.Contains(p.ContentHTML, "<script") || strings.Contains(p.ContentHTML, "javascript:") {
		t.Fatalf("unsafe HTML survived: %s", p.ContentHTML)
	}
	if !strings.Contains(p.ContentHTML, "<table>") {
		t.Fatalf("GFM table not rendered: %s", p.ContentHTML)
	}
	if len(p.Tags) != 2 || p.Tags[0].Slug != "go" || p.Tags[1].Slug != "web-dev" {
		t.Fatalf("tags = %+v", p.Tags)
	}
	wantStatus(t, a.get("/api/posts/hello-world"), http.StatusOK)
}

func TestPostUploadValidation(t *testing.T) {
	a := newApp(t)
	wantStatus(t, a.post(map[string]string{}, "body"), http.StatusBadRequest)
	wantStatus(t, a.post(map[string]string{"title": "Empty"}, "  \n"), http.StatusBadRequest)
	wantStatus(t, a.post(map[string]string{"title": "Binary"}, "\xff\xfe"), http.StatusBadRequest)
	wantStatus(t, a.post(map[string]string{"title": "Bad", "published": "maybe"}, "x"), http.StatusBadRequest)
	wantStatus(t, a.form(http.MethodPost, "/api/admin/posts", map[string]string{"title": "No file"}), http.StatusBadRequest)
	wantStatus(t, a.form(http.MethodPost, "/api/admin/posts", map[string]string{"title": "Ext"},
		upload{"file", "post.exe", []byte("x")}), http.StatusBadRequest)
	wantStatus(t, a.post(map[string]string{"title": "Dup"}, "x"), http.StatusCreated)
	wantStatus(t, a.post(map[string]string{"title": "Dup"}, "x"), http.StatusConflict)
}

func TestDraftsStayPrivate(t *testing.T) {
	a := newApp(t)
	rec := a.post(map[string]string{"title": "Secret", "published": "false", "tags": "hidden"}, "draft words")
	wantStatus(t, rec, http.StatusCreated)
	draft := decode[store.Post](t, rec)

	wantStatus(t, a.get("/api/posts/secret"), http.StatusNotFound)
	if got := decode[postPage](t, a.get("/api/posts")); got.Total != 0 {
		t.Fatalf("draft listed publicly: %+v", got)
	}
	if got := decode[postPage](t, a.get("/api/posts?q=draft")); got.Total != 0 {
		t.Fatalf("draft found by search: %+v", got)
	}
	if got := decode[[]store.Tag](t, a.get("/api/tags")); len(got) != 0 {
		t.Fatalf("draft tag exposed: %+v", got)
	}
	if got := decode[postPage](t, a.admin(http.MethodGet, "/api/admin/posts", nil)); got.Total != 1 {
		t.Fatalf("admin should see the draft: %+v", got)
	}

	// A public project linking to the draft must not reveal it.
	rec = a.project(map[string]string{"name": "Linked", "post_slug": "secret"})
	wantStatus(t, rec, http.StatusCreated)
	if decode[store.Project](t, rec).Post == nil {
		t.Fatal("admin response should include the link")
	}
	if got := decode[store.Project](t, a.get("/api/projects/linked")); got.Post != nil {
		t.Fatalf("draft link exposed: %+v", got.Post)
	}
	if got := decode[[]store.Project](t, a.get("/api/projects")); got[0].Post != nil {
		t.Fatalf("draft link exposed in list: %+v", got[0].Post)
	}

	wantStatus(t, a.form(http.MethodPatch, fmt.Sprintf("/api/admin/posts/%d", draft.ID), map[string]string{"published": "true"}), http.StatusOK)
	got := decode[store.Project](t, a.get("/api/projects/linked"))
	if got.Post == nil || got.Post.Path != "/blog/secret" {
		t.Fatalf("published link missing: %+v", got.Post)
	}
}

func TestPostSearchAndFilter(t *testing.T) {
	a := newApp(t)
	a.post(map[string]string{"title": "Go Tips", "tags": "go"}, "channels and 100% coverage")
	a.post(map[string]string{"title": "Game Jam", "tags": "gamedev,go"}, "shaders")
	a.post(map[string]string{"title": "Rust Notes", "tags": "rust"}, "ownership")

	cases := []struct {
		query string
		want  int
	}{
		{"", 3},
		{"?tag=go", 2},
		{"?tag=rust", 1},
		{"?tag=nope", 0},
		{"?q=shaders", 1},
		{"?q=GAME", 1},
		{"?q=gamedev", 1},
		{"?q=%25", 1}, // a literal %, not a wildcard
		{"?q=_", 0},
		{"?tag=go&q=shaders", 1},
	}
	for _, c := range cases {
		if got := decode[postPage](t, a.get("/api/posts"+c.query)); got.Total != c.want {
			t.Errorf("%q: total = %d, want %d", c.query, got.Total, c.want)
		}
	}

	page := decode[postPage](t, a.get("/api/posts?per_page=2&page=2"))
	if len(page.Items) != 1 || page.Total != 3 {
		t.Fatalf("pagination: %+v", page)
	}
	if page.Items[0].ContentHTML != "" {
		t.Fatal("list should omit post bodies")
	}
	if got := decode[postPage](t, a.get("/api/posts?per_page=9999")); got.PerPage != maxPerPage {
		t.Fatalf("per_page not capped: %d", got.PerPage)
	}
	tags := decode[[]store.Tag](t, a.get("/api/tags"))
	if len(tags) != 3 {
		t.Fatalf("tags = %+v", tags)
	}
}

func TestPostPatchChangesOnlySuppliedFields(t *testing.T) {
	a := newApp(t)
	p := decode[store.Post](t, a.post(map[string]string{"title": "Original", "summary": "S", "tags": "keep"}, "old body"))
	path := fmt.Sprintf("/api/admin/posts/%d", p.ID)

	rec := a.form(http.MethodPatch, path, nil, upload{"file", "new.md", []byte("**new** body")})
	wantStatus(t, rec, http.StatusOK)
	got := decode[store.Post](t, rec)
	if got.Title != "Original" || got.Summary != "S" || len(got.Tags) != 1 || !strings.Contains(got.ContentHTML, "<strong>new</strong>") {
		t.Fatalf("patch result: %+v", got)
	}

	rec = a.form(http.MethodPatch, path, map[string]string{"published": "false"})
	wantStatus(t, rec, http.StatusOK)
	rec = a.form(http.MethodPatch, path, map[string]string{"published": "true"})
	wantStatus(t, rec, http.StatusOK)
	if after := decode[store.Post](t, rec); *after.PublishedAt != *p.PublishedAt {
		t.Fatalf("publish date changed: %s -> %s", *p.PublishedAt, *after.PublishedAt)
	}

	rec = a.form(http.MethodPatch, path, map[string]string{"tags": ""})
	wantStatus(t, rec, http.StatusOK)
	if after := decode[store.Post](t, rec); len(after.Tags) != 0 {
		t.Fatalf("tags not cleared: %+v", after.Tags)
	}
	wantStatus(t, a.form(http.MethodPatch, "/api/admin/posts/999", map[string]string{"title": "x"}), http.StatusNotFound)
}

func TestProjectRepoLinkRules(t *testing.T) {
	cases := []struct {
		url  string
		code int
		host string
	}{
		{"https://github.com/me/app", http.StatusCreated, "github"},
		{"https://codeberg.org/me/app", http.StatusCreated, "codeberg"},
		{"https://gitlab.com/me/app", http.StatusBadRequest, ""},
		{"http://github.com/me/app", http.StatusBadRequest, ""},
		{"https://github.com.evil.example/me/app", http.StatusBadRequest, ""},
		{"https://evil.example/github.com/me/app", http.StatusBadRequest, ""},
		{"https://github.com@evil.example/me/app", http.StatusBadRequest, ""},
		{"https://github.com/me", http.StatusBadRequest, ""},
		{"javascript:alert(1)", http.StatusBadRequest, ""},
	}
	for _, c := range cases {
		t.Run(c.url, func(t *testing.T) {
			a := newApp(t)
			rec := a.project(map[string]string{"name": "App", "repo_url": c.url})
			wantStatus(t, rec, c.code)
			if c.code == http.StatusCreated {
				if got := decode[store.Project](t, rec); got.RepoHost != c.host {
					t.Fatalf("host = %q", got.RepoHost)
				}
			} else if a.uploadCount() != 0 {
				t.Fatal("rejected project left a photo behind")
			}
		})
	}
}

func TestProjectPhotoRules(t *testing.T) {
	a := newApp(t)
	create := func(f ...upload) *httptest.ResponseRecorder {
		return a.form(http.MethodPost, "/api/admin/projects", map[string]string{"name": "P"}, f...)
	}
	wantStatus(t, create(), http.StatusBadRequest)
	wantStatus(t, create(upload{"photo", "x.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>1</script></svg>`)}), http.StatusUnsupportedMediaType)
	// A .png name does not make HTML an image.
	wantStatus(t, create(upload{"photo", "x.png", []byte("<html><script>1</script></html>")}), http.StatusUnsupportedMediaType)
	wantStatus(t, create(upload{"photo", "big.png", append(pngBytes, make([]byte, 1<<20)...)}), http.StatusRequestEntityTooLarge)
	if a.uploadCount() != 0 {
		t.Fatal("rejected uploads left files behind")
	}

	rec := create(upload{"photo", "../../evil.png", pngBytes})
	wantStatus(t, rec, http.StatusCreated)
	p := decode[store.Project](t, rec)
	if strings.Contains(p.PhotoURL, "evil") || !strings.HasSuffix(p.PhotoURL, ".png") {
		t.Fatalf("photo url = %q", p.PhotoURL)
	}
	served := a.get(p.PhotoURL)
	wantStatus(t, served, http.StatusOK)
	if got := served.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("nosniff header = %q", got)
	}
	if rec := a.get("/uploads/"); rec.Code == http.StatusOK {
		t.Fatalf("upload directory is listable: %s", rec.Body)
	}
	if rec := a.get("/uploads/..%2Fphotos%2F" + strings.TrimPrefix(p.PhotoURL, "/uploads/")); rec.Code == http.StatusOK {
		t.Fatal("a crafted name reached the bucket")
	}
	if got := served.Header().Get("Content-Type"); got != "image/png" {
		t.Fatalf("content type = %q", got)
	}
	if !bytes.Equal(served.Body.Bytes(), pngBytes) {
		t.Fatal("served photo differs from the upload")
	}
	if rec := a.do(httptest.NewRequest(http.MethodHead, p.PhotoURL, nil)); rec.Code != http.StatusOK || rec.Header().Get("Content-Length") != fmt.Sprint(len(pngBytes)) {
		t.Fatalf("HEAD: %d, length %q", rec.Code, rec.Header().Get("Content-Length"))
	}

	rec = a.form(http.MethodPut, fmt.Sprintf("/api/admin/projects/%d/photo", p.ID), nil, upload{"photo", "n.png", pngBytes})
	wantStatus(t, rec, http.StatusOK)
	if a.uploadCount() != 1 {
		t.Fatalf("old photo not removed: %d files", a.uploadCount())
	}
	wantStatus(t, a.get(p.PhotoURL), http.StatusNotFound)

	wantStatus(t, a.admin(http.MethodDelete, fmt.Sprintf("/api/admin/projects/%d", p.ID), nil), http.StatusNoContent)
	if a.uploadCount() != 0 {
		t.Fatal("photo not removed with project")
	}
}

func seedSkills(t *testing.T, a *testApp) {
	t.Helper()
	wantStatus(t, a.admin(http.MethodPost, "/api/admin/skill-categories", map[string]any{"name": "Back End", "sort_order": 2}), http.StatusCreated)
	wantStatus(t, a.admin(http.MethodPost, "/api/admin/skill-categories", map[string]any{"name": "Systems", "sort_order": 1}), http.StatusCreated)
	for _, s := range [][2]string{{"Go", "back-end"}, {"C", "systems"}, {"C++", "systems"}, {"C#", "systems"}} {
		wantStatus(t, a.admin(http.MethodPost, "/api/admin/skills", map[string]string{"name": s[0], "category": s[1]}), http.StatusCreated)
	}
}

func TestSkillsAndProjectLinks(t *testing.T) {
	a := newApp(t)
	seedSkills(t, a)

	cats := decode[[]store.SkillCategory](t, a.get("/api/skills"))
	if len(cats) != 2 || cats[0].Name != "Systems" || len(cats[0].Skills) != 3 {
		t.Fatalf("categories = %+v", cats)
	}
	wantStatus(t, a.admin(http.MethodPost, "/api/admin/skills", map[string]string{"name": "Go", "category": "systems"}), http.StatusConflict)
	wantStatus(t, a.admin(http.MethodPost, "/api/admin/skills", map[string]string{"name": "Zig", "category": "nope"}), http.StatusBadRequest)
	wantStatus(t, a.admin(http.MethodDelete, fmt.Sprintf("/api/admin/skill-categories/%d", cats[0].ID), nil), http.StatusConflict)

	rec := a.project(map[string]string{"name": "Engine", "skills": "go,c-plus-plus"})
	wantStatus(t, rec, http.StatusCreated)
	p := decode[store.Project](t, rec)
	if len(p.Skills) != 2 {
		t.Fatalf("skills = %+v", p.Skills)
	}
	wantStatus(t, a.project(map[string]string{"name": "Other"}), http.StatusCreated)
	if got := decode[[]store.Project](t, a.get("/api/projects?skill=go")); len(got) != 1 || got[0].Name != "Engine" {
		t.Fatalf("skill filter = %+v", got)
	}

	before := a.uploadCount()
	wantStatus(t, a.project(map[string]string{"name": "Bad", "skills": "cobol"}), http.StatusBadRequest)
	if a.uploadCount() != before {
		t.Fatal("failed create left a photo behind")
	}
	wantStatus(t, a.project(map[string]string{"name": "Engine"}), http.StatusConflict)
	wantStatus(t, a.project(map[string]string{"name": "Bad", "post_slug": "missing"}), http.StatusBadRequest)

	rec = a.admin(http.MethodPut, fmt.Sprintf("/api/admin/projects/%d", p.ID), map[string]any{
		"name": "Engine 2", "demo_url": "https://demo.example", "skills": []string{"c"},
	})
	wantStatus(t, rec, http.StatusOK)
	updated := decode[store.Project](t, rec)
	if updated.Slug != "engine" || updated.Name != "Engine 2" || updated.PhotoURL != p.PhotoURL || len(updated.Skills) != 1 {
		t.Fatalf("update = %+v", updated)
	}
	wantStatus(t, a.admin(http.MethodPut, fmt.Sprintf("/api/admin/projects/%d", p.ID), map[string]any{
		"name": "X", "demo_url": "javascript:alert(1)",
	}), http.StatusBadRequest)

	wantStatus(t, a.admin(http.MethodDelete, fmt.Sprintf("/api/admin/skills/%d", updated.Skills[0].ID), nil), http.StatusNoContent)
	if got := decode[store.Project](t, a.get("/api/projects/engine")); len(got.Skills) != 0 {
		t.Fatalf("deleted skill still linked: %+v", got.Skills)
	}
}

func TestDeletingPostClearsProjectLink(t *testing.T) {
	a := newApp(t)
	p := decode[store.Post](t, a.post(map[string]string{"title": "Writeup", "tags": "solo"}, "x"))
	wantStatus(t, a.project(map[string]string{"name": "App", "post_slug": "writeup"}), http.StatusCreated)
	wantStatus(t, a.admin(http.MethodDelete, fmt.Sprintf("/api/admin/posts/%d", p.ID), nil), http.StatusNoContent)
	if got := decode[store.Project](t, a.get("/api/projects/app")); got.Post != nil {
		t.Fatalf("link survived: %+v", got.Post)
	}
	if got := decode[[]store.Tag](t, a.get("/api/tags")); len(got) != 0 {
		t.Fatalf("orphan tag: %+v", got)
	}
}

func TestWorkHistory(t *testing.T) {
	a := newApp(t)
	seedSkills(t, a)
	create := func(body map[string]any) *httptest.ResponseRecorder {
		return a.admin(http.MethodPost, "/api/admin/work", body)
	}
	wantStatus(t, create(map[string]any{"company": "Old", "title": "Dev", "start_date": "2018-01", "end_date": "2020-06",
		"description": "- Built **things**", "skills": []string{"go"}}), http.StatusCreated)
	wantStatus(t, create(map[string]any{"company": "Mid", "title": "Dev", "start_date": "2020-07", "end_date": "2023-01",
		"employment_type": "part_time", "startup": true}), http.StatusCreated)
	wantStatus(t, create(map[string]any{"company": "Now", "title": "Lead", "start_date": "2023-02"}), http.StatusCreated)

	got := decode[[]store.WorkEntry](t, a.get("/api/work"))
	if len(got) != 3 || got[0].Company != "Now" || !got[0].Current || got[1].Company != "Mid" || got[2].Company != "Old" {
		t.Fatalf("order = %+v", got)
	}
	if !strings.Contains(got[2].DescriptionHTML, "<strong>things</strong>") || len(got[2].Skills) != 1 {
		t.Fatalf("entry = %+v", got[2])
	}
	if got[1].EmploymentType != store.PartTime || !got[1].Startup || got[2].EmploymentType != store.FullTime || got[2].Startup {
		t.Fatalf("employment: mid = %+v, old = %+v", got[1], got[2])
	}

	wantStatus(t, create(map[string]any{"title": "Dev", "start_date": "2020-01"}), http.StatusBadRequest)
	wantStatus(t, create(map[string]any{"company": "X", "title": "Dev", "start_date": "2020"}), http.StatusBadRequest)
	wantStatus(t, create(map[string]any{"company": "X", "title": "Dev", "start_date": "2020-05", "end_date": "2020-01"}), http.StatusBadRequest)
	wantStatus(t, create(map[string]any{"company": "X", "title": "Dev", "start_date": "2020-05", "skills": []string{"cobol"}}), http.StatusBadRequest)
	wantStatus(t, create(map[string]any{"company": "X", "title": "Dev", "start_date": "2020-05", "employment_type": "contract"}), http.StatusBadRequest)
	wantStatus(t, create(map[string]any{"company": "X", "title": "Dev", "start_date": "2020-05", "startup": "yes"}), http.StatusBadRequest)
	if n := len(decode[[]store.WorkEntry](t, a.get("/api/work"))); n != 3 {
		t.Fatalf("failed create persisted a row: %d", n)
	}

	path := fmt.Sprintf("/api/admin/work/%d", got[0].ID)
	rec := a.admin(http.MethodPut, path, map[string]any{"company": "Now", "title": "Lead", "start_date": "2023-02", "end_date": "2024-01",
		"employment_type": "part_time", "startup": true})
	wantStatus(t, rec, http.StatusOK)
	if e := decode[store.WorkEntry](t, rec); e.Current || e.EmploymentType != store.PartTime || !e.Startup {
		t.Fatalf("updated entry = %+v", e)
	}
	wantStatus(t, a.admin(http.MethodDelete, path, nil), http.StatusNoContent)
	wantStatus(t, a.admin(http.MethodDelete, path, nil), http.StatusNotFound)
}

func TestCORS(t *testing.T) {
	request := func(a *testApp) string {
		req := httptest.NewRequest(http.MethodGet, "/api/posts", nil)
		req.Header.Set("Origin", "https://site.example")
		return a.do(req).Header().Get("Access-Control-Allow-Origin")
	}
	if got := request(newApp(t)); got != "" {
		t.Fatalf("CORS on by default: %q", got)
	}
	allowed := newApp(t, func(d *Deps) { d.CORSOrigins = []string{"https://site.example"} })
	if got := request(allowed); got != "https://site.example" {
		t.Fatalf("allowed origin: %q", got)
	}
	other := newApp(t, func(d *Deps) { d.CORSOrigins = []string{"https://other.example"} })
	if got := request(other); got != "" {
		t.Fatalf("foreign origin: %q", got)
	}
}

func TestNowEndpointsWithoutIntegrations(t *testing.T) {
	a := newApp(t)
	rec := a.get("/api/now/listening")
	wantStatus(t, rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), `"available":false`) {
		t.Fatalf("listening: %s", rec.Body)
	}
	rec = a.get("/api/now/recently-played")
	wantStatus(t, rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), `"available":false`) || !strings.Contains(rec.Body.String(), `"tracks":[]`) {
		t.Fatalf("recently played: %s", rec.Body)
	}
	rec = a.get("/api/now/reading")
	wantStatus(t, rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), `"books":[]`) {
		t.Fatalf("reading: %s", rec.Body)
	}
	rec = a.get("/api/now/recently-read")
	wantStatus(t, rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), `"available":false`) || !strings.Contains(rec.Body.String(), `"books":[]`) {
		t.Fatalf("recently read: %s", rec.Body)
	}
	wantStatus(t, a.admin(http.MethodPost, "/api/admin/spotify/authorize", nil), http.StatusServiceUnavailable)
	wantStatus(t, a.get("/healthz"), http.StatusOK)
}

func TestSpotifyAuthorizeURLIsNotEscaped(t *testing.T) {
	a := newApp(t, func(d *Deps) {
		d.Spotify = spotify.New(spotify.Config{ClientID: "id", ClientSecret: "secret", RedirectURI: "http://127.0.0.1/cb"}, d.Store, d.Logger)
	})
	rec := a.admin(http.MethodPost, "/api/admin/spotify/authorize", nil)
	wantStatus(t, rec, http.StatusOK)
	body := rec.Body.String()
	if strings.Contains(body, `&`) || !strings.Contains(body, "&response_type=code") {
		t.Fatalf("authorize URL should keep literal '&': %s", body)
	}
}

func TestResume(t *testing.T) {
	a := newApp(t)
	seedSkills(t, a)
	wantStatus(t, a.admin(http.MethodPost, "/api/admin/skill-categories", map[string]any{"name": "Empty", "sort_order": 3}), http.StatusCreated)
	wantStatus(t, a.admin(http.MethodPost, "/api/admin/work", map[string]any{
		"company": "Old", "title": "Dev", "company_url": "https://old.example", "start_date": "2018-01", "end_date": "2020-06",
		"description": "Owned **billing**.\n\n- Cut costs\n- Shipped v2", "skills": []string{"go", "c"},
	}), http.StatusCreated)
	wantStatus(t, a.admin(http.MethodPost, "/api/admin/work", map[string]any{"company": "Now", "title": "Lead", "start_date": "2023-02",
		"employment_type": "part_time", "startup": true}), http.StatusCreated)
	wantStatus(t, a.project(map[string]string{"name": "Demo", "demo_url": "https://demo.example", "repo_url": "https://github.com/me/demo", "skills": "go"}), http.StatusCreated)
	wantStatus(t, a.project(map[string]string{"name": "Repo only", "repo_url": "https://codeberg.org/me/repo"}), http.StatusCreated)

	type resumeOut struct {
		Schema       string           `json:"$schema"`
		Basics       map[string]any   `json:"basics"`
		Education    []map[string]any `json:"education"`
		Certificates []map[string]any `json:"certificates"`
		Work         []struct {
			Name, Position, URL, StartDate, EndDate, Summary string
			Highlights, Keywords                             []string
			EmploymentType                                   string
			Startup                                          bool
		} `json:"work"`
		Skills []struct {
			Name     string
			Keywords []string
		} `json:"skills"`
		Projects []struct {
			Name, URL, Repository string
			Keywords              []string
		} `json:"projects"`
	}

	rec := a.get("/api/resume")
	wantStatus(t, rec, http.StatusOK)
	if strings.Contains(rec.Body.String(), `"basics"`) {
		t.Fatalf("basics should be absent before they are set: %s", rec.Body)
	}
	r := decode[resumeOut](t, rec)
	if !strings.Contains(r.Schema, "jsonresume") || len(r.Work) != 2 || r.Education == nil || len(r.Education) != 0 ||
		r.Certificates == nil || len(r.Certificates) != 0 {
		t.Fatalf("resume = %+v", r)
	}
	now, old := r.Work[0], r.Work[1]
	if now.Name != "Now" || now.EndDate != "" || now.Highlights == nil || now.Keywords == nil ||
		now.EmploymentType != "part_time" || !now.Startup {
		t.Fatalf("current role = %+v", now)
	}
	if old.Position != "Dev" || old.URL != "https://old.example" || old.StartDate != "2018-01" || old.EndDate != "2020-06" ||
		old.Summary != "Owned billing." || !reflect.DeepEqual(old.Highlights, []string{"Cut costs", "Shipped v2"}) ||
		!reflect.DeepEqual(old.Keywords, []string{"C", "Go"}) || old.EmploymentType != "full_time" || old.Startup {
		t.Fatalf("past role = %+v", old)
	}
	if len(r.Skills) != 2 || r.Skills[0].Name != "Systems" || !reflect.DeepEqual(r.Skills[0].Keywords, []string{"C", "C#", "C++"}) {
		t.Fatalf("skills = %+v", r.Skills)
	}
	byName := map[string]int{}
	for i, p := range r.Projects {
		byName[p.Name] = i
	}
	demo, repoOnly := r.Projects[byName["Demo"]], r.Projects[byName["Repo only"]]
	if len(r.Projects) != 2 || demo.URL != "https://demo.example" || demo.Repository != "https://github.com/me/demo" ||
		!reflect.DeepEqual(demo.Keywords, []string{"Go"}) || repoOnly.URL != "https://codeberg.org/me/repo" {
		t.Fatalf("projects = %+v", r.Projects)
	}

	basics := map[string]any{
		"name": "Ada", "label": "Engineer", "email": "ada@example.com", "url": "https://ada.example",
		"location": map[string]any{"city": "Austin", "countryCode": "US"},
		"profiles": []map[string]string{{"network": "GitHub", "username": "ada", "url": "https://github.com/ada"}},
	}
	wantStatus(t, a.admin(http.MethodPut, "/api/admin/resume/basics", basics), http.StatusOK)
	r = decode[resumeOut](t, a.get("/api/resume"))
	if r.Basics["name"] != "Ada" || r.Basics["location"].(map[string]any)["city"] != "Austin" || len(r.Basics["profiles"].([]any)) != 1 {
		t.Fatalf("basics = %+v", r.Basics)
	}

	// Validation is covered without a database in resume_test.go.
	wantStatus(t, a.admin(http.MethodPut, "/api/admin/resume/basics", map[string]any{"url": "javascript:alert(1)"}), http.StatusBadRequest)
	if decode[resumeOut](t, a.get("/api/resume")).Basics["name"] != "Ada" {
		t.Fatal("a rejected update changed the basics")
	}

	education := []map[string]any{
		{"institution": "State U", "area": "Computer Science", "studyType": "Bachelor", "startDate": "2014-09", "endDate": "2018-05",
			"courses": []string{"CS101"}},
		{"institution": "Night School", "startDate": "2024"},
	}
	wantStatus(t, a.admin(http.MethodPut, "/api/admin/resume/education", education), http.StatusOK)
	certs := []map[string]any{{"name": "Cloud Cert", "issuer": "Cloud Co", "date": "2021-05", "url": "https://cert.example"}}
	wantStatus(t, a.admin(http.MethodPut, "/api/admin/resume/certificates", certs), http.StatusOK)
	r = decode[resumeOut](t, a.get("/api/resume"))
	if len(r.Education) != 2 || r.Education[0]["institution"] != "State U" || r.Education[0]["studyType"] != "Bachelor" ||
		len(r.Education[0]["courses"].([]any)) != 1 || r.Education[1]["endDate"] != nil {
		t.Fatalf("education = %+v", r.Education)
	}
	if len(r.Certificates) != 1 || r.Certificates[0]["issuer"] != "Cloud Co" || r.Certificates[0]["date"] != "2021-05" {
		t.Fatalf("certificates = %+v", r.Certificates)
	}

	// A PUT replaces the whole list, and a rejected one changes nothing.
	wantStatus(t, a.admin(http.MethodPut, "/api/admin/resume/education", []map[string]any{{"institution": "Only"}}), http.StatusOK)
	wantStatus(t, a.admin(http.MethodPut, "/api/admin/resume/education", []map[string]any{{"area": "No institution"}}), http.StatusBadRequest)
	if r = decode[resumeOut](t, a.get("/api/resume")); len(r.Education) != 1 || r.Education[0]["institution"] != "Only" {
		t.Fatalf("education after replace = %+v", r.Education)
	}
	null := httptest.NewRequest(http.MethodPut, "/api/admin/resume/certificates", strings.NewReader("null"))
	null.Header.Set("Authorization", "Bearer "+adminKey)
	null.Header.Set("Content-Type", "application/json")
	wantStatus(t, a.do(null), http.StatusOK)
	if r = decode[resumeOut](t, a.get("/api/resume")); r.Certificates == nil || len(r.Certificates) != 0 {
		t.Fatalf("null certificates should read back as [], got %+v", r.Certificates)
	}
	wantStatus(t, a.admin(http.MethodDelete, "/api/admin/resume/education", nil), http.StatusNoContent)
	wantStatus(t, a.admin(http.MethodDelete, "/api/admin/resume/certificates", nil), http.StatusNoContent)
	if r = decode[resumeOut](t, a.get("/api/resume")); len(r.Education) != 0 || len(r.Certificates) != 0 {
		t.Fatalf("sections should be empty after delete: %+v %+v", r.Education, r.Certificates)
	}

	anon := httptest.NewRequest(http.MethodPut, "/api/admin/resume/basics", strings.NewReader(`{"name":"Mallory"}`))
	anon.Header.Set("Content-Type", "application/json")
	wantStatus(t, a.do(anon), http.StatusUnauthorized)
	wantStatus(t, a.admin(http.MethodDelete, "/api/admin/resume/basics", nil), http.StatusNoContent)
	if strings.Contains(a.get("/api/resume").Body.String(), `"basics"`) {
		t.Fatal("basics should be gone")
	}
}

func TestProjectInProgress(t *testing.T) {
	a := newApp(t)

	rec := a.project(map[string]string{"name": "Done"})
	wantStatus(t, rec, http.StatusCreated)
	if decode[store.Project](t, rec).InProgress {
		t.Fatal("in_progress should default to false")
	}

	rec = a.project(map[string]string{"name": "Ongoing", "in_progress": "true"})
	wantStatus(t, rec, http.StatusCreated)
	p := decode[store.Project](t, rec)
	if !p.InProgress {
		t.Fatal("in_progress not saved on create")
	}
	if got := decode[store.Project](t, a.get("/api/projects/ongoing")); !got.InProgress {
		t.Fatal("in_progress not returned publicly")
	}

	before := a.uploadCount()
	wantStatus(t, a.project(map[string]string{"name": "Bad", "in_progress": "maybe"}), http.StatusBadRequest)
	if a.uploadCount() != before {
		t.Fatal("rejected project left a photo behind")
	}

	// PUT replaces all metadata, so omitting in_progress resets it.
	rec = a.admin(http.MethodPut, fmt.Sprintf("/api/admin/projects/%d", p.ID), map[string]any{"name": "Ongoing"})
	wantStatus(t, rec, http.StatusOK)
	if decode[store.Project](t, rec).InProgress {
		t.Fatal("omitted in_progress should reset to false")
	}
	rec = a.admin(http.MethodPut, fmt.Sprintf("/api/admin/projects/%d", p.ID), map[string]any{"name": "Ongoing", "in_progress": true})
	wantStatus(t, rec, http.StatusOK)
	if !decode[store.Project](t, rec).InProgress {
		t.Fatal("in_progress not saved on update")
	}
	wantStatus(t, a.admin(http.MethodPut, fmt.Sprintf("/api/admin/projects/%d", p.ID), map[string]any{"name": "Ongoing", "in_progress": "yes"}), http.StatusBadRequest)
}

func TestSkillURL(t *testing.T) {
	a := newApp(t)
	seedSkills(t, a)

	rec := a.admin(http.MethodPost, "/api/admin/skills", map[string]string{"name": "Zig", "category": "systems", "url": " https://ziglang.org "})
	wantStatus(t, rec, http.StatusCreated)
	zig := decode[store.Skill](t, rec)
	if zig.URL != "https://ziglang.org" {
		t.Fatalf("url = %q", zig.URL)
	}
	wantStatus(t, a.admin(http.MethodPost, "/api/admin/skills", map[string]string{"name": "Bad", "category": "systems", "url": "javascript:alert(1)"}), http.StatusBadRequest)

	// The link is returned wherever the skill appears.
	cats := decode[[]store.SkillCategory](t, a.get("/api/skills"))
	var listed string
	for _, sk := range cats[0].Skills {
		if sk.Slug == "zig" {
			listed = sk.URL
		}
	}
	if listed != "https://ziglang.org" {
		t.Fatalf("/api/skills url = %q", listed)
	}
	wantStatus(t, a.project(map[string]string{"name": "Engine", "skills": "zig"}), http.StatusCreated)
	if got := decode[store.Project](t, a.get("/api/projects/engine")); len(got.Skills) != 1 || got.Skills[0].URL != "https://ziglang.org" {
		t.Fatalf("project skills = %+v", got.Skills)
	}

	// PUT replaces the skill, so omitting url clears it.
	rec = a.admin(http.MethodPut, fmt.Sprintf("/api/admin/skills/%d", zig.ID), map[string]string{"name": "Zig", "category": "systems"})
	wantStatus(t, rec, http.StatusOK)
	if got := decode[store.Skill](t, rec); got.URL != "" {
		t.Fatalf("url not cleared: %q", got.URL)
	}
}
