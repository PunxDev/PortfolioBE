# Portfolio back end

JSON API for a personal portfolio site, built with Go, Echo and [Neon](https://neon.tech): PostgreSQL for content, and Neon Object Storage for project photos. It serves blog posts, projects, skills, work history, and "now listening" and "now reading" widgets.

## Running it

```sh
cp .env.example .env        # then set ADMIN_API_KEY, DATABASE_URL and the storage settings
set -a; source .env; set +a
go run ./cmd/server
```

`DATABASE_URL` is a PostgreSQL connection string, and `AWS_ENDPOINT_URL_S3`, `AWS_REGION`, `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY` and `PHOTO_BUCKET` point at the photo bucket. For local work, create a `dev` branch in your Neon project and use its database connection string and storage endpoint, so you never write test data to production. The branch starts with a copy of production's content and photos. Step 2 of [deployment_instructions.md](deployment_instructions.md) shows where to find each value. Migrations run at startup, and the server checks it can reach the bucket.

The server only reads these settings from its environment, never from `~/.aws`, so it can't use your own AWS account by mistake.

Run the tests with `go test ./...`. Photo tests use an in-memory S3 server, so they need no bucket. The store and API tests need a database, and are skipped unless `TEST_DATABASE_URL` is set:

```sh
TEST_DATABASE_URL='postgresql://...' go test ./...
```

Each test creates its own schema in that database and drops it afterwards, so **don't point it at production**. A separate Neon branch or a local server is fine.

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
| `/api/resume` | Everything above in the [JSON Resume](https://jsonresume.org/schema) format |
| `/api/now/listening` | Current Spotify track |
| `/api/now/recently-played` | The 10 tracks most recently played on Spotify, newest first |
| `/api/now/reading` | Books currently being read on Hardcover |
| `/api/now/recently-read` | The 5 books most recently finished on Hardcover, newest first |
| `/uploads/:file` | Project photos, from a project's `photo_url`. Fetched from the bucket, and cacheable for a year |
| `/healthz` | Health check |

A project's `post.path` is the site route of its linked post, for example `/blog/my-post`. The front end needs a matching route. Links to unpublished posts are left out of public responses.

`/api/resume` follows JSON Resume v1.0.0. It is built from the same records as the other routes:

- `basics`, `education` and `certificates` come from the admin endpoints below. `basics` is left out until it has been set, and the other two are empty lists.
- `work` is the work history. Top-level list items in a description become `highlights`, and the rest becomes the plain-text `summary`. A current role has no `endDate`. Each job's skills are listed as `keywords`, which the schema allows but doesn't define for jobs. `employmentType` and `startup` aren't in the schema either, and use the same values as `/api/work`.
- `skills` has one entry per category that has skills, with the skill names as `keywords`.
- `projects` uses the demo link as `url` when there is one, and the repository link otherwise. `repository` always holds the repository link. It isn't in the schema either.

The `/api/now/*` routes always answer `200`. Check `available`: `false` means the service is not set up or could not be reached, while `true` with no track or books means nothing is playing or being read.

Each book from `/api/now/reading` has `pages_read` and `pages_total` for showing progress. `pages_total` is the page count of the edition being read, which Hardcover also uses for its own percentage. Either field is left out when Hardcover doesn't know it, so check both before dividing.

Tracks from `/api/now/recently-played` have the same fields as the `/api/now/listening` track, without `progress_ms`, plus `played_at` (an RFC 3339 UTC timestamp). Spotify leaves out podcast episodes, and a track usually appears only after about 30 seconds of play. A track played twice appears twice.

Books from `/api/now/recently-read` have the same fields, plus `finished_on` (`YYYY-MM-DD`), the last date the book was finished. They have no `pages_read`. Books marked read without a date come last and have no `finished_on`.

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

`name` and `photo` (JPEG, PNG, GIF or WebP) are required. `repo_url` must be an `https://github.com` or `https://codeberg.org` repository. Optional fields also include `slug`, `sort_order` (lowest first) and `in_progress` (`true` or `false`, default `false`).

- `PUT /api/admin/projects/:id` takes a JSON body using the same field names, with `skills` as an array. It replaces all metadata, so omitted fields are cleared. The slug is kept if omitted.
- `PUT /api/admin/projects/:id/photo` replaces the photo (multipart `photo` field).
- `DELETE /api/admin/projects/:id` deletes the project and its photo.

Replacing or deleting a photo removes it from the bucket for good, and restoring the database in Neon doesn't bring it back.

### Skills

```sh
curl -X POST localhost:8080/api/admin/skill-categories \
  -H "Authorization: Bearer $ADMIN_API_KEY" -H "Content-Type: application/json" \
  -d '{"name": "Back End", "sort_order": 1}'

curl -X POST localhost:8080/api/admin/skills \
  -H "Authorization: Bearer $ADMIN_API_KEY" -H "Content-Type: application/json" \
  -d '{"name": "Go", "category": "back-end", "url": "https://go.dev"}'
```

Both also support `PUT /:id` and `DELETE /:id`. A skill's `url` is optional and must be an absolute http or https link. It is returned with the skill wherever it appears, including on projects and work history. `PUT` replaces the whole skill, so an omitted `url` is cleared. A category with skills in it cannot be deleted. Slugs spell out symbols, so `C++` becomes `c-plus-plus` and `C#` becomes `c-sharp`.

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
    "employment_type": "full_time",
    "startup": true,
    "description": "- Built things\n- Led **other** things",
    "skills": ["go"]
  }'
```

Dates use `YYYY-MM`, and a `null` `end_date` marks a current role. `employment_type` is `full_time` or `part_time`, and defaults to `full_time`. `startup` marks a role at a startup, and defaults to `false`. `description` is markdown. `PUT /api/admin/work/:id` replaces an entry and `DELETE /api/admin/work/:id` removes it. Because `PUT` replaces the whole entry, leaving out `employment_type` or `startup` resets them to their defaults.

### Resume basics

```sh
curl -X PUT localhost:8080/api/admin/resume/basics \
  -H "Authorization: Bearer $ADMIN_API_KEY" -H "Content-Type: application/json" \
  -d '{
    "name": "Your Name",
    "label": "Software Engineer",
    "email": "you@example.com",
    "url": "https://your.site",
    "summary": "A short introduction.",
    "location": {"city": "Austin", "region": "Texas", "countryCode": "US"},
    "profiles": [{"network": "GitHub", "username": "you", "url": "https://github.com/you"}]
  }'
```

This sets the `basics` section of `/api/resume`. Every field is optional, and each request replaces the whole object. The fields are the ones JSON Resume defines (`name`, `label`, `image`, `email`, `phone`, `url`, `summary`, `location` and `profiles`), and anything else is rejected, to catch typos. Links must be absolute `http` or `https` URLs. `DELETE /api/admin/resume/basics` removes the section.

The basics are public as soon as they are saved, so only include contact details you're happy to publish.

### Education and certificates

```sh
curl -X PUT localhost:8080/api/admin/resume/education \
  -H "Authorization: Bearer $ADMIN_API_KEY" -H "Content-Type: application/json" \
  -d '[{
    "institution": "State University",
    "url": "https://state.example.edu",
    "area": "Computer Science",
    "studyType": "Bachelor",
    "startDate": "2014-09",
    "endDate": "2018-05",
    "score": "3.8",
    "courses": ["CS101 - Intro to Programming"]
  }]'

curl -X PUT localhost:8080/api/admin/resume/certificates \
  -H "Authorization: Bearer $ADMIN_API_KEY" -H "Content-Type: application/json" \
  -d '[{"name": "Cloud Practitioner", "issuer": "Amazon Web Services", "date": "2021-05", "url": "https://example.com/cert"}]'
```

Each takes a list, which replaces the saved one, and the order you send is the order shown. `institution` and a certificate's `name` are required, and every other field is optional. As with the basics, only JSON Resume's field names are accepted. Dates use `YYYY`, `YYYY-MM` or `YYYY-MM-DD`. Leave out an education `endDate` if you're still studying. To change one entry, send the whole list again. `DELETE` on either route clears it.

## Spotify setup

1. Create an app in the [Spotify developer dashboard](https://developer.spotify.com/dashboard) and register your `SPOTIFY_REDIRECT_URI` on it. Spotify requires HTTPS, or `http://127.0.0.1:<port>` locally.
2. Set the three `SPOTIFY_*` variables and restart.
3. Request an authorization link and open it in a browser:

   ```sh
   curl -X POST localhost:8080/api/admin/spotify/authorize -H "Authorization: Bearer $ADMIN_API_KEY"
   ```

**You need to repeat step 3 about every six months**, because Spotify expires refresh tokens six months after authorization. `GET /api/admin/spotify/status` shows the `reauthorize_by` date. When the token expires, the widget reports `available: false` and the server logs an error.

`/api/now/recently-played` needs the `user-read-recently-played` scope, which was added after the first release. If you connected before then, `GET /api/admin/spotify/status` lists it under `missing_scopes`, and the route reports `available: false`. Repeat step 3 to fix it. `missing_scopes` appears once Spotify has reported the granted scopes, at the latest after the next token refresh (within an hour).

The refresh token is stored unencrypted in the database's `settings` table.

## Hardcover setup

Copy your API token from [Hardcover's settings](https://hardcover.app/settings) into `HARDCOVER_API_TOKEN` and restart. Third-party sources report that tokens expire after a year, so if the widget stops working, check the server log and replace the token.

Results are cached for 15 minutes, the current Spotify track for 20 seconds, and recently played tracks for 1 minute, so visitor traffic does not reach either service's rate limits.

## Postman

The `postman/` directory holds a collection covering every route, a local environment and sample upload files.

1. Import `postman/portfolio-api.postman_collection.json` and `postman/portfolio-local.postman_environment.json`.
2. Select the **Portfolio Local** environment and set `adminApiKey` to your `ADMIN_API_KEY`.
3. In Settings > General, set **Working Directory** to this repository's root so the upload files are found.
4. Start the server, then run the whole collection in order.

A full run creates its own records, tests them and deletes them in the Cleanup folder. It also replaces the resume basics, education and certificates, and then deletes them. If a run stops early, those records stay in the database, and any published ones are public until you delete them, so use a development database, such as a Neon `dev` branch, for testing.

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
internal/store      PostgreSQL access, migrations, validation
internal/storetest  Per-test database schemas
internal/photos     Photo storage in Neon Object Storage (S3 API)
internal/spotify    Spotify client and OAuth flow
internal/hardcover  Hardcover client
internal/markdown   Markdown rendering
internal/config     Environment configuration
docs/steps          Progress summaries
postman             Postman collection, environment and upload fixtures
```
