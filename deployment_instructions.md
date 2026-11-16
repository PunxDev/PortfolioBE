# Deployment instructions

How to run the portfolio back end on a VPS, using systemd to keep it running, Caddy for HTTPS, and Neon for all stored data: PostgreSQL for content and Neon Object Storage for project photos.

```
Visitor ──HTTPS──> Caddy (ports 80, 443) ──> Go server (127.0.0.1:8080) ──TLS──> Neon PostgreSQL (content)
                                                        │
                                                        └──────────TLS──> Neon Object Storage (photos)
```

The VPS stores no data of its own, so there is nothing on it to back up. If it is lost, set up a new one with this guide and point it at the same Neon project.

These steps assume Ubuntu 24.04 or Debian 12 or later. The API gets its own subdomain, so it works wherever the front end is hosted.

Replace these placeholders throughout:

| Placeholder | Meaning |
| --- | --- |
| `SERVER_IP` | Your VPS's public IP address |
| `api.example.com` | The domain for this API |
| `https://example.com` | The address of your front end |

**What you need:** a VPS with SSH access as root, a [Neon](https://neon.tech) account, a domain you can add DNS records to, and this repository on your own computer with Go installed. The smallest VPS plan is enough. The VPS disk only holds the program and its configuration.

## 1. Point the domain at the server

At your DNS provider, add an `A` record for `api.example.com` pointing to `SERVER_IP`. If your VPS has an IPv6 address, add an `AAAA` record too.

Do this first, because Caddy can't get an HTTPS certificate until the record works. Check it from your computer:

```sh
dig +short api.example.com
```

## 2. Create the Neon database and photo bucket

### The database

1. In the Neon console, create a project. **Pick the region closest to your VPS**, because every API request makes database queries and the distance adds to each one. Object Storage is only available in some regions: AWS US East (Ohio) `aws-us-east-2`, US East (N. Virginia) `aws-us-east-1`, Europe (Frankfurt) `aws-eu-central-1` and Asia Pacific (Singapore) `aws-ap-southeast-1`. Check Neon's docs for newer ones.
2. Use the default `main` branch and `neondb` database, or create a database named `portfolio`.
3. Open **Connect**, choose your database, turn **Connection pooling off**, and copy the connection string. It looks like this:

   ```
   postgresql://neondb_owner:PASSWORD@ep-example-123456.us-east-2.aws.neon.tech/neondb?sslmode=require
   ```

   The server keeps its own small pool of connections, so the direct (non-pooled) address is the right one. Keep `sslmode=require` in the string so the connection is encrypted.

4. Save the connection string in your password manager. It contains the database password.

You don't need to create any tables. The server applies its migrations when it starts.

### The photo bucket

1. In the project, select the `main` branch and open the **Object storage** tab.
2. Click **New bucket**, name it `portfolio-photos`, and leave the access level as **private**. The server serves photos itself, so the bucket doesn't need to be public. Neon can't change a bucket's access level later.
3. Create a credential for the server: go to the project's **Settings** > **Credentials** > **Create credential**, name it `portfolio-server`, and give it the `storage:read` and `storage:write` scopes. Save the access key ID (`nak_live_...`) and secret (`nsk_live_...`) in your password manager.
4. Open **Connect** and the **Storage** tab, and copy the S3 endpoint and region. The endpoint looks like `https://br-example-123456.storage.c-2.us-east-2.aws.neon.tech`, and the region like `us-east-2`.

Each Neon branch has its own endpoint and its own copy of the bucket, so use the endpoint for `main`. A credential works on the branch it was created on and that branch's children.

### A branch for development (optional)

Create a second branch in Neon, such as `dev`, and use its database connection string and storage endpoint in your local `.env`. It starts as a copy of `main`, including the photos, and changes made on it don't affect production. See `README.md`.

## 3. Secure the server

Log in as root:

```sh
ssh root@SERVER_IP
```

Install updates, turn on automatic security updates, and create a `deploy` user for day-to-day logins:

```sh
apt update && apt upgrade -y
apt install -y ufw rsync unattended-upgrades
printf 'APT::Periodic::Update-Package-Lists "1";\nAPT::Periodic::Unattended-Upgrade "1";\n' > /etc/apt/apt.conf.d/20auto-upgrades

adduser deploy
usermod -aG sudo deploy
rsync --archive --chown=deploy:deploy ~/.ssh /home/deploy
```

`adduser` asks for a password, which `sudo` will need. The last command copies root's SSH keys to `deploy`, so root must already log in with an SSH key. If it doesn't, run `ssh-copy-id deploy@SERVER_IP` from your computer before continuing.

**Open a second terminal and confirm `ssh deploy@SERVER_IP` and `sudo whoami` both work.** The next commands turn off root and password logins, so a mistake here could lock you out.

```sh
cat > /etc/ssh/sshd_config.d/10-hardening.conf <<'EOF'
PermitRootLogin no
PasswordAuthentication no
EOF
sshd -t && systemctl restart ssh

ufw allow OpenSSH
ufw allow 80/tcp
ufw allow 443
ufw --force enable
```

**The firewall is required, not optional.** The Go server listens on every network interface, so without it port 8080 would be open to the internet over plain HTTP. If your VPS provider has its own firewall, allow ports 22, 80 and 443 there too. Outgoing connections, including the one to Neon on port 5432, are allowed by default.

Log out, then do everything else as `deploy`.

## 4. Create the service account and directories

```sh
ssh deploy@SERVER_IP

sudo useradd --system --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin portfolio
sudo install -d -m 755 /opt/portfolio
sudo install -d -m 700 /etc/portfolio
```

| Path | Holds |
| --- | --- |
| `/opt/portfolio/server` | The program |
| `/etc/portfolio/portfolio.env` | Configuration and secrets, including the Neon credentials |

The `portfolio` account can't log in and has no home directory. The server doesn't write to the disk at all, so the service in step 7 makes the whole file system read-only for it.

## 5. Build and upload the server

Run these **on your own computer**, from the repository root. The result is a single file with no dependencies, so the VPS doesn't need Go. Run `uname -m` on the VPS first: if it prints `aarch64`, use `GOARCH=arm64`.

```sh
go test ./...
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='-s -w' -o server ./cmd/server
scp server deploy@SERVER_IP:/tmp/portfolio-server
```

`go test` only runs the database tests when `TEST_DATABASE_URL` is set, and skips them otherwise. See `README.md`.

Then install it **on the VPS**:

```sh
sudo install -o root -g root -m 755 /tmp/portfolio-server /opt/portfolio/server
rm /tmp/portfolio-server
```

## 6. Configure the server

Generate a new admin key for production, rather than reusing your local one, and save it in your password manager:

```sh
openssl rand -hex 32
```

Create the configuration file. Mode `600` means only root can read it, and systemd passes the values to the server.

```sh
sudo install -m 600 /dev/null /etc/portfolio/portfolio.env
sudo nano /etc/portfolio/portfolio.env
```

```ini
ADMIN_API_KEY=paste-the-generated-key-here

# The Neon connection string from step 2
DATABASE_URL=postgresql://neondb_owner:PASSWORD@ep-example-123456.us-east-2.aws.neon.tech/neondb?sslmode=require

# Neon Object Storage, from step 2
AWS_ENDPOINT_URL_S3=https://br-example-123456.storage.c-2.us-east-2.aws.neon.tech
AWS_REGION=us-east-2
AWS_ACCESS_KEY_ID=nak_live_...
AWS_SECRET_ACCESS_KEY=nsk_live_...
PHOTO_BUCKET=portfolio-photos

PORT=8080
MAX_UPLOAD_MB=10

# Comma-separated, with no trailing slashes
CORS_ALLOWED_ORIGINS=https://example.com,https://www.example.com

# Optional. See step 10.
SPOTIFY_CLIENT_ID=
SPOTIFY_CLIENT_SECRET=
SPOTIFY_REDIRECT_URI=https://api.example.com/api/spotify/callback
HARDCOVER_API_TOKEN=
```

Paste the values as they are, without quotes. The `AWS_*` names are the standard ones S3 tools use, but they hold your Neon credentials, not an AWS account's.

## 7. Run it as a service

```sh
sudo nano /etc/systemd/system/portfolio.service
```

```ini
[Unit]
Description=Portfolio API
After=network-online.target
Wants=network-online.target

[Service]
User=portfolio
Group=portfolio
EnvironmentFile=/etc/portfolio/portfolio.env
ExecStart=/opt/portfolio/server
Restart=on-failure
RestartSec=5

# Limit what the server can reach if it is ever compromised
NoNewPrivileges=true
PrivateTmp=true
PrivateDevices=true
ProtectSystem=strict
ProtectHome=true
ProtectKernelTunables=true
ProtectKernelModules=true
ProtectControlGroups=true
RestrictSUIDSGID=true

[Install]
WantedBy=multi-user.target
```

Start it, and set it to start on boot:

```sh
sudo systemctl daemon-reload
sudo systemctl enable --now portfolio
systemctl status portfolio --no-pager
curl localhost:8080/healthz
```

The last command should print `{"status":"ok"}`. When it starts, the server connects to the database, creates the tables, and checks it can reach the photo bucket. If it fails to start, check `journalctl -u portfolio -n 50` for the error.

## 8. Add HTTPS with Caddy

Caddy gets and renews the HTTPS certificate automatically.

```sh
sudo apt install -y caddy
sudo nano /etc/caddy/Caddyfile
```

Replace the file's contents with:

```
api.example.com {
	encode zstd gzip
	reverse_proxy 127.0.0.1:8080
}
```

Then apply it:

```sh
sudo caddy validate --config /etc/caddy/Caddyfile
sudo systemctl reload caddy
```

## 9. Check the deployment

Run these **from your own computer**:

```sh
curl https://api.example.com/healthz
curl https://api.example.com/api/posts
curl --connect-timeout 5 http://SERVER_IP:8080/healthz
```

The first two should return JSON. **The third must fail with a timeout or refused connection.** If it returns `{"status":"ok"}`, the firewall isn't working, so go back to step 3.

Confirm the admin key works. This should return an empty post list, not a `401`:

```sh
export ADMIN_API_KEY=your-production-key
curl https://api.example.com/api/admin/posts -H "Authorization: Bearer $ADMIN_API_KEY"
```

In the Neon console's **Tables** view you should now see the `posts`, `projects` and other tables. After you add a project, its photo appears under `photos/` in the bucket's **Object storage** tab.

To publish real content, use the requests in `README.md` with `https://api.example.com` in place of `localhost:8080`.

**Don't run the full Postman collection against production.** It publishes test records while it runs, and leaves them there if it stops early. Single requests are fine.

## 10. Connect Spotify and Hardcover (optional)

**Spotify:**

1. In the [Spotify developer dashboard](https://developer.spotify.com/dashboard), add `https://api.example.com/api/spotify/callback` as a redirect URI. It must exactly match `SPOTIFY_REDIRECT_URI`.
2. Set the three `SPOTIFY_*` values in `/etc/portfolio/portfolio.env`, then run `sudo systemctl restart portfolio`.
3. Request a link and open the returned `authorize_url` in your browser:

   ```sh
   curl -X POST https://api.example.com/api/admin/spotify/authorize -H "Authorization: Bearer $ADMIN_API_KEY"
   ```

4. Check that it worked. `connected` should be `true`, there should be no `missing_scopes`, and `reauthorize_by` is when you need to repeat step 3:

   ```sh
   curl https://api.example.com/api/admin/spotify/status -H "Authorization: Bearer $ADMIN_API_KEY"
   ```

**Hardcover:** set `HARDCOVER_API_TOKEN` in the same file, restart the service, then check `https://api.example.com/api/now/reading`.

## Backups and restoring

Everything is stored in Neon, so there are no backup jobs to run on the VPS.

**Content:** Neon keeps the history of every database change. To undo a mistake, open the project in the Neon console, go to **Backup & Restore**, and restore the `main` branch to a time before the problem. How far back you can go depends on your Neon plan, and is shown on that page.

**Photos: restoring the database doesn't restore them.** Neon's restore only rolls back the database, and leaves the bucket as it is. The API deletes a photo when you replace it or delete its project. So if you restore the database to before one of those changes, the project comes back but its old photo doesn't, and the project shows a broken image. Fix it by uploading the photo again with `PUT /api/admin/projects/:id/photo`. Keep the original image files on your computer for this.

For a copy of the content that lasts longer than Neon's restore window, run `pg_dump "$DATABASE_URL" > portfolio.sql` from your own computer. That file contains the Spotify refresh token unencrypted, so keep it private.

`portfolio.env` isn't stored anywhere else, so keep your admin key, the database connection string, the storage credential and the other secrets in your password manager.

## Releasing an update

On your computer:

```sh
go test ./...
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='-s -w' -o server ./cmd/server
scp server deploy@SERVER_IP:/tmp/portfolio-server
```

On the VPS. **Note the time first** (`date -u`), because any new database migrations run when the server starts and can't be undone automatically:

```sh
date -u
sudo cp /opt/portfolio/server /opt/portfolio/server.previous
sudo install -o root -g root -m 755 /tmp/portfolio-server /opt/portfolio/server
rm /tmp/portfolio-server
sudo systemctl restart portfolio
curl localhost:8080/healthz
```

The API is unavailable for a moment during the restart.

**To roll back:** run the commands below. If the release included a database migration, also restore the `main` branch in Neon to the time you noted, because the old version may not work with the newer database. Restoring also removes any content changes made since that time, and doesn't bring back photos replaced or deleted since then (see "Backups and restoring").

```sh
sudo cp /opt/portfolio/server.previous /opt/portfolio/server
sudo systemctl restart portfolio
```

## Day-to-day commands

| Task | Command |
| --- | --- |
| Check the service | `systemctl status portfolio` |
| Follow the logs | `journalctl -u portfolio -f` |
| See the last hour of logs | `journalctl -u portfolio --since "1 hour ago"` |
| Restart after a config change | `sudo systemctl restart portfolio` |
| See Caddy's logs | `journalctl -u caddy -f` |
| Query the database | The Neon console's **SQL Editor**, or `psql "$DATABASE_URL"` |
| Browse the photos | The Neon console's **Object storage** tab |

**Recurring jobs:**

| How often | Task |
| --- | --- |
| About every 6 months | Re-authorize Spotify (step 10) |
| About every year | Replace the Hardcover token, if the widget stops working |
| Occasionally | Run `sudo apt update && sudo apt upgrade` and reboot if asked |
| Occasionally | Check your usage on the Neon console's **Billing** page |

### Neon compute and idle time

Neon suspends the database after a few minutes with no queries, and starts it again on the next one. **The first request after a quiet spell can take up to a second or so longer** while it wakes. The server closes idle connections after four minutes, so it doesn't keep the database awake on its own.

`/healthz` queries the database. An uptime monitor that calls it every few minutes keeps the database awake all the time, which uses compute hours on Neon's free plan. If you use one, check it at a longer interval, or accept the extra usage.

## Troubleshooting

| Problem | Likely cause |
| --- | --- |
| Service won't start, log mentions `ADMIN_API_KEY` | The key is missing or under 32 characters |
| Service won't start, log mentions `DATABASE_URL` | The connection string is missing from `portfolio.env` |
| Log shows `connect to database` with `password authentication failed` | The connection string is wrong, or the password was reset in Neon. Copy it again from **Connect** |
| Log shows `connect to database` with a timeout or `no such host` | The endpoint in the connection string is wrong, or the VPS can't reach the internet on port 5432 |
| Log shows an error about SSL or TLS | `sslmode=require` is missing from the connection string |
| Service won't start, log mentions an `AWS_*` variable or `PHOTO_BUCKET` | One of the storage settings is missing from `portfolio.env` |
| Log shows `photo bucket` with `StatusCode: 404` | The bucket name is wrong, or `AWS_ENDPOINT_URL_S3` is for a different branch than the bucket |
| Log shows `InvalidAccessKeyId` or `SignatureDoesNotMatch` | The storage access key ID or secret is wrong, revoked or expired. Create or reveal it again in Neon |
| Log shows `AccessDenied` | The credential is missing the `storage:read` or `storage:write` scope, or belongs to a different branch |
| Photos return `404` but the project exists | The photo was deleted, possibly before a database restore. Upload it again |
| `502` from the domain | The Go server is down. Check `systemctl status portfolio` |
| Caddy can't get a certificate | DNS doesn't point to the server yet, or ports 80 and 443 are blocked, possibly by the provider's firewall |
| Browser reports a CORS error | The front end's address isn't an exact match in `CORS_ALLOWED_ORIGINS`, including `https://` and `www` |
| `401` on admin routes | The key is wrong, or the `Bearer ` prefix is missing |
| `/api/now/listening` shows `available: false` | Spotify isn't connected, or the token expired. Check `/api/admin/spotify/status` and the logs |
| Only `/api/now/recently-played` shows `available: false` | The token lacks the `user-read-recently-played` scope. If `/api/admin/spotify/status` lists it under `missing_scopes`, authorize again (step 10) |
| Upload rejected with `413` | The photo is over `MAX_UPLOAD_MB`, or the markdown file is over 2 MB |
| Requests are slow after a quiet period | Neon is waking up the database. See "Neon compute and idle time" |

## Front end notes

- `photo_url` is a relative path such as `/uploads/abc.png`, so the front end must add `https://api.example.com` to it. The API fetches photos from the bucket and marks them cacheable for a year, because a photo's name changes whenever it is replaced.
- A project's `post.path` is `/blog/<slug>`, so the front end needs a matching route.
- The API only allows `GET` and `HEAD` from browsers. Admin requests are meant for `curl` or Postman, so never put `ADMIN_API_KEY` in front end code.
