# Portfolio back end

JSON API for a personal portfolio site, built with Go, Echo and SQLite. It serves blog posts, projects, skills, work history, and "now listening" and "now reading" widgets.

## Running it

```sh
cp .env.example .env        # then set ADMIN_API_KEY
set -a; source .env; set +a
go run ./cmd/server
```

The database and uploads are created under `data/`, and migrations run at startup. **Back up `data/`**: it holds all content, the photos and the Spotify token.

Run the tests with `go test ./...`.

To host it on a VPS, see [deployment_instructions.md](deployment_instructions.md).

## Public API

All routes are `GET`.

| Route | Purpose |
| --- | --- |
| `/api/posts` | Published posts, without bodies. Query: `q` (search), `tag` (tag slug), `page`, `per_page` (max 50) |
| `/api/posts/:slug` | One published post, with `content_html` and `content_markdown` |
| `/api/tags` | Tags on published posts, with counts |
| `/api/projects` | Projects. Query: `skill` (skill slug) |
| `/api/projects/:slug` | One project |
| `/api/skills` | Skills grouped by category |
| `/api/work` | Work history, current roles first |
| `/api/now/listening` | Current Spotify track |
| `/api/now/reading` | Books currently being read on Hardcover |
| `/uploads/:file` | Project photos, from a project's `photo_url` |
| `/healthz` | Health check |

A project's `post.path` is the site route of its linked post, for example `/blog/my-post`. The front end needs a matching route. Links to unpublished posts are left out of public responses.

The `/api/now/*` routes always answer `200`. Check `available`: `false` means the service is not set up or could not be reached, while `true` with no track or books means nothing is playing or being read.

## Admin API

Every `/api/admin/*` route needs the header `Authorization: Bearer $ADMIN_API_KEY`.

### Blog posts

```sh
curl -X POST localhost:8080/api/admin/posts \
  -H "Authorization: Bearer $ADMIN_API_KEY" \
  -F file=@post.md \
  -F title="My first post" \
  -F summary="A short description" \
  -F tags="go,web dev"
```

| Field | Notes |
| --- | --- |
| `file` | Required `.md` or `.markdown` file, UTF-8, up to 2 MB |
| `title` | Required |
| `slug` | Optional, generated from the title |
| `summary`, `tags` | Optional. Tags are comma-separated and created as needed |
| `published` | Optional, defaults to `true`. Use `false` for a draft |

- `GET /api/admin/posts` and `GET /api/admin/posts/:id` include drafts.
- `PATCH /api/admin/posts/:id` takes the same form, and only the fields you send change.
- `DELETE /api/admin/posts/:id` deletes a post.

Raw HTML in markdown is dropped when rendering, so `content_html` is safe to insert into a page.

### Projects

Create skills first if you want to attach them.

```sh
curl -X POST localhost:8080/api/admin/projects \
  -H "Authorization: Bearer $ADMIN_API_KEY" \
  -F name="My Project" \
  -F photo=@screenshot.png \
  -F description="What it does" \
  -F repo_url=https://codeberg.org/me/my-project \
  -F demo_url=https://demo.example.com \
  -F post_slug=my-first-post \
  -F skills="go,c-plus-plus"
```

`name` and `photo` (JPEG, PNG, GIF or WebP) are required. `repo_url` must be an `https://github.com` or `https://codeberg.org` repository. Optional fields also include `slug` and `sort_order` (lowest first).

- `PUT /api/admin/projects/:id` takes a JSON body using the same field names, with `skills` as an array. It replaces all metadata, so omitted fields are cleared. The slug is kept if omitted.
- `PUT /api/admin/projects/:id/photo` replaces the photo (multipart `photo` field).
- `DELETE /api/admin/projects/:id` deletes the project and its photo.

### Skills

```sh
curl -X POST localhost:8080/api/admin/skill-categories \
  -H "Authorization: Bearer $ADMIN_API_KEY" -H "Content-Type: application/json" \
  -d '{"name": "Back End", "sort_order": 1}'

curl -X POST localhost:8080/api/admin/skills \
  -H "Authorization: Bearer $ADMIN_API_KEY" -H "Content-Type: application/json" \
  -d '{"name": "Go", "category": "back-end"}'
```

Both also support `PUT /:id` and `DELETE /:id`. A category with skills in it cannot be deleted. Slugs spell out symbols, so `C++` becomes `c-plus-plus` and `C#` becomes `c-sharp`.

### Work history

```sh
curl -X POST localhost:8080/api/admin/work \
  -H "Authorization: Bearer $ADMIN_API_KEY" -H "Content-Type: application/json" \
  -d '{
    "company": "Acme",
    "title": "Software Engineer",
    "location": "Remote",
    "company_url": "https://acme.example",
    "start_date": "2022-03",
    "end_date": null,
    "description": "- Built things\n- Led **other** things",
    "skills": ["go"]
  }'
```

Dates use `YYYY-MM`, and a `null` `end_date` marks a current role. `description` is markdown. `PUT /api/admin/work/:id` replaces an entry and `DELETE /api/admin/work/:id` removes it.

## Spotify setup

1. Create an app in the [Spotify developer dashboard](https://developer.spotify.com/dashboard) and register your `SPOTIFY_REDIRECT_URI` on it. Spotify requires HTTPS, or `http://127.0.0.1:<port>` locally.
2. Set the three `SPOTIFY_*` variables and restart.
3. Request an authorization link and open it in a browser:

   ```sh
   curl -X POST localhost:8080/api/admin/spotify/authorize -H "Authorization: Bearer $ADMIN_API_KEY"
   ```

**You need to repeat step 3 about every six months**, because Spotify expires refresh tokens six months after authorization. `GET /api/admin/spotify/status` shows the `reauthorize_by` date. When the token expires, the widget reports `available: false` and the server logs an error.

The refresh token is stored unencrypted in the SQLite `settings` table.

## Hardcover setup

Copy your API token from [Hardcover's settings](https://hardcover.app/settings) into `HARDCOVER_API_TOKEN` and restart. Third-party sources report that tokens expire after a year, so if the widget stops working, check the server log and replace the token.

Results are cached for 15 minutes, and Spotify results for 20 seconds, so visitor traffic does not reach either service's rate limits.

## Postman

The `postman/` directory holds a collection covering every route, a local environment and sample upload files.

1. Import `postman/portfolio-api.postman_collection.json` and `postman/portfolio-local.postman_environment.json`.
2. Select the **Portfolio Local** environment and set `adminApiKey` to your `ADMIN_API_KEY`.
3. In Settings > General, set **Working Directory** to this repository's root so the upload files are found.
4. Start the server, then run the whole collection in order.

A full run creates its own records, tests them and deletes them in the Cleanup folder. If a run stops early, those records stay in the database, and any published ones are public until you delete them, so use a local database for testing.

To send a single request, first send the Create request it depends on, which saves the IDs and slugs it needs. The Public API assertions expect the records made by the Admin folders.

To run it from the command line:

```sh
set -a; source .env; set +a
npx newman run postman/portfolio-api.postman_collection.json \
  -e postman/portfolio-local.postman_environment.json \
  --env-var adminApiKey="$ADMIN_API_KEY"
```

## Layout

```
cmd/server          Entry point
internal/api        Routes, handlers, admin authentication
internal/store      SQLite access, migrations, validation
internal/spotify    Spotify client and OAuth flow
internal/hardcover  Hardcover client
internal/markdown   Markdown rendering
internal/config     Environment configuration
docs/steps          Progress summaries
postman             Postman collection, environment and upload fixtures
```
