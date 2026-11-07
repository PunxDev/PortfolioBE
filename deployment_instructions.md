# Deployment instructions

How to run the portfolio back end on a VPS, using systemd to keep it running and Caddy for HTTPS.

```
Visitor ──HTTPS──> Caddy (ports 80, 443) ──> Go server (127.0.0.1:8080) ──> /var/lib/portfolio
```

These steps assume Ubuntu 24.04 or Debian 12 or later. The API gets its own subdomain, so it works wherever the front end is hosted.

Replace these placeholders throughout:

| Placeholder | Meaning |
| --- | --- |
| `SERVER_IP` | Your VPS's public IP address |
| `api.example.com` | The domain for this API |
| `https://example.com` | The address of your front end |

**What you need:** a VPS with SSH access as root, a domain you can add DNS records to, and this repository on your own computer with Go installed. The smallest VPS plan is enough. The server needs a real disk, because the database and photos live on it.

## 1. Point the domain at the server

At your DNS provider, add an `A` record for `api.example.com` pointing to `SERVER_IP`. If your VPS has an IPv6 address, add an `AAAA` record too.

Do this first, because Caddy can't get an HTTPS certificate until the record works. Check it from your computer:

```sh
dig +short api.example.com
```

## 2. Secure the server

Log in as root:

```sh
ssh root@SERVER_IP
```

Install updates, turn on automatic security updates, and create a `deploy` user for day-to-day logins:

```sh
apt update && apt upgrade -y
apt install -y ufw sqlite3 rsync unattended-upgrades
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

**The firewall is required, not optional.** The Go server listens on every network interface, so without it port 8080 would be open to the internet over plain HTTP. If your VPS provider has its own firewall, allow ports 22, 80 and 443 there too.

Log out, then do everything else as `deploy`.

## 3. Create the service account and directories

```sh
ssh deploy@SERVER_IP

sudo useradd --system --home-dir /var/lib/portfolio --shell /usr/sbin/nologin portfolio
sudo install -d -o portfolio -g portfolio -m 750 /var/lib/portfolio
sudo install -d -m 755 /opt/portfolio
sudo install -d -m 700 /etc/portfolio
```

| Path | Holds |
| --- | --- |
| `/opt/portfolio/server` | The program |
| `/etc/portfolio/portfolio.env` | Configuration and secrets |
| `/var/lib/portfolio/` | The database and photos |

The `portfolio` account can't log in, and can only write to `/var/lib/portfolio`.

## 4. Build and upload the server

Run these **on your own computer**, from the repository root. The result is a single file with no dependencies, so the VPS doesn't need Go. Run `uname -m` on the VPS first: if it prints `aarch64`, use `GOARCH=arm64`.

```sh
go test ./...
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='-s -w' -o server ./cmd/server
scp server deploy@SERVER_IP:/tmp/portfolio-server
```

Then install it **on the VPS**:

```sh
sudo install -o root -g root -m 755 /tmp/portfolio-server /opt/portfolio/server
rm /tmp/portfolio-server
```

## 5. Configure the server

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

PORT=8080
DATABASE_PATH=/var/lib/portfolio/portfolio.db
UPLOAD_DIR=/var/lib/portfolio/uploads
MAX_UPLOAD_MB=10

# Comma-separated, with no trailing slashes
CORS_ALLOWED_ORIGINS=https://example.com,https://www.example.com

# Optional. See step 9.
SPOTIFY_CLIENT_ID=
SPOTIFY_CLIENT_SECRET=
SPOTIFY_REDIRECT_URI=https://api.example.com/api/spotify/callback
HARDCOVER_API_TOKEN=
```

## 6. Run it as a service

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
WorkingDirectory=/var/lib/portfolio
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
ReadWritePaths=/var/lib/portfolio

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

The last command should print `{"status":"ok"}`.

## 7. Add HTTPS with Caddy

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

## 8. Check the deployment

Run these **from your own computer**:

```sh
curl https://api.example.com/healthz
curl https://api.example.com/api/posts
curl --connect-timeout 5 http://SERVER_IP:8080/healthz
```

The first two should return JSON. **The third must fail with a timeout or refused connection.** If it returns `{"status":"ok"}`, the firewall isn't working, so go back to step 2.

Confirm the admin key works. This should return an empty post list, not a `401`:

```sh
export ADMIN_API_KEY=your-production-key
curl https://api.example.com/api/admin/posts -H "Authorization: Bearer $ADMIN_API_KEY"
```

To publish real content, use the requests in `README.md` with `https://api.example.com` in place of `localhost:8080`.

**Don't run the full Postman collection against production.** It publishes test records while it runs, and leaves them there if it stops early. Single requests are fine.

## 9. Connect Spotify and Hardcover (optional)

**Spotify:**

1. In the [Spotify developer dashboard](https://developer.spotify.com/dashboard), add `https://api.example.com/api/spotify/callback` as a redirect URI. It must exactly match `SPOTIFY_REDIRECT_URI`.
2. Set the three `SPOTIFY_*` values in `/etc/portfolio/portfolio.env`, then run `sudo systemctl restart portfolio`.
3. Request a link and open the returned `authorize_url` in your browser:

   ```sh
   curl -X POST https://api.example.com/api/admin/spotify/authorize -H "Authorization: Bearer $ADMIN_API_KEY"
   ```

4. Check that it worked. `connected` should be `true`, and `reauthorize_by` is when you need to repeat step 3:

   ```sh
   curl https://api.example.com/api/admin/spotify/status -H "Authorization: Bearer $ADMIN_API_KEY"
   ```

**Hardcover:** set `HARDCOVER_API_TOKEN` in the same file, restart the service, then check `https://api.example.com/api/now/reading`.

## 10. Set up daily backups

The database runs in WAL mode, so recent changes may not be in the `.db` file yet. **Copying `portfolio.db` directly can give you a broken or out-of-date backup.** This script uses SQLite's own backup command instead.

Create the backup directory and the script. Mode `2750` gives new backups the `deploy` group, so `deploy` can copy them off the server.

```sh
sudo install -d -o root -g deploy -m 2750 /var/backups/portfolio
sudo nano /usr/local/bin/portfolio-backup
```

```sh
#!/bin/sh
# Writes a dated archive of the database and photos, keeping 14 days.
set -eu
umask 027

data=/var/lib/portfolio
dest=/var/backups/portfolio
archive="$dest/portfolio-$(date +%F-%H%M%S).tar.gz"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

sqlite3 "$data/portfolio.db" ".backup '$work/portfolio.db'"
[ "$(sqlite3 "$work/portfolio.db" 'PRAGMA integrity_check;')" = ok ]
if [ -d "$data/uploads" ]; then
	cp -a "$data/uploads" "$work/uploads"
fi

tar -czf "$archive.tmp" -C "$work" .
mv "$archive.tmp" "$archive"
find "$dest" -name 'portfolio-*.tar.gz' -mtime +14 -delete
```

```sh
sudo chmod 755 /usr/local/bin/portfolio-backup
sudo nano /etc/systemd/system/portfolio-backup.service
```

```ini
[Unit]
Description=Back up the portfolio database and photos

[Service]
Type=oneshot
ExecStart=/usr/local/bin/portfolio-backup
```

```sh
sudo nano /etc/systemd/system/portfolio-backup.timer
```

```ini
[Unit]
Description=Daily portfolio backup

[Timer]
OnCalendar=*-*-* 03:30:00
Persistent=true

[Install]
WantedBy=timers.target
```

Turn on the timer and run one backup now to prove it works:

```sh
sudo systemctl daemon-reload
sudo systemctl enable --now portfolio-backup.timer
sudo systemctl start portfolio-backup.service
ls -la /var/backups/portfolio
```

**Backups on the VPS don't protect you from losing the VPS.** Copy them somewhere else regularly. From your own computer:

```sh
rsync -av deploy@SERVER_IP:/var/backups/portfolio/ ~/portfolio-backups/
```

Keep these copies private, because they contain the Spotify refresh token unencrypted. `portfolio.env` isn't backed up, so keep your admin key and other secrets in your password manager.

### Restoring a backup

`BACKUP` is the archive's path. Removing the `-wal` and `-shm` files matters, because old ones could corrupt the restored database.

```sh
BACKUP=/var/backups/portfolio/portfolio-YYYY-MM-DD-HHMMSS.tar.gz

sudo systemctl stop portfolio
sudo rm -rf /var/lib/portfolio/portfolio.db /var/lib/portfolio/portfolio.db-wal /var/lib/portfolio/portfolio.db-shm /var/lib/portfolio/uploads
sudo tar -xzf "$BACKUP" -C /var/lib/portfolio
sudo chown -R portfolio:portfolio /var/lib/portfolio
sudo chmod 750 /var/lib/portfolio
sudo systemctl start portfolio
curl localhost:8080/healthz
```

## Releasing an update

On your computer:

```sh
go test ./...
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='-s -w' -o server ./cmd/server
scp server deploy@SERVER_IP:/tmp/portfolio-server
```

On the VPS. Back up first, because any new database migrations run when the server starts and can't be undone automatically:

```sh
sudo systemctl start portfolio-backup.service
sudo cp /opt/portfolio/server /opt/portfolio/server.previous
sudo install -o root -g root -m 755 /tmp/portfolio-server /opt/portfolio/server
rm /tmp/portfolio-server
sudo systemctl restart portfolio
curl localhost:8080/healthz
```

The API is unavailable for a moment during the restart.

**To roll back:** run the commands below. If the release included a database migration, also restore the backup you just took, because the old version may not work with the newer database.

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
| Check the next backup time | `systemctl list-timers portfolio-backup.timer` |
| Check disk space | `df -h /var/lib/portfolio` |

**Recurring jobs:**

| How often | Task |
| --- | --- |
| Regularly | Copy backups off the server |
| About every 6 months | Re-authorize Spotify (step 9) |
| About every year | Replace the Hardcover token, if the widget stops working |
| Occasionally | Run `sudo apt update && sudo apt upgrade` and reboot if asked |

## Troubleshooting

| Problem | Likely cause |
| --- | --- |
| Service won't start, log mentions `ADMIN_API_KEY` | The key is missing or under 32 characters |
| `permission denied` on the database | Run `sudo chown -R portfolio:portfolio /var/lib/portfolio` |
| `502` from the domain | The Go server is down. Check `systemctl status portfolio` |
| Caddy can't get a certificate | DNS doesn't point to the server yet, or ports 80 and 443 are blocked, possibly by the provider's firewall |
| Browser reports a CORS error | The front end's address isn't an exact match in `CORS_ALLOWED_ORIGINS`, including `https://` and `www` |
| `401` on admin routes | The key is wrong, or the `Bearer ` prefix is missing |
| `/api/now/listening` shows `available: false` | Spotify isn't connected, or the token expired. Check `/api/admin/spotify/status` and the logs |
| Upload rejected with `413` | The photo is over `MAX_UPLOAD_MB`, or the markdown file is over 2 MB |

## Front end notes

- `photo_url` is a relative path such as `/uploads/abc.png`, so the front end must add `https://api.example.com` to it.
- A project's `post.path` is `/blog/<slug>`, so the front end needs a matching route.
- The API only allows `GET` and `HEAD` from browsers. Admin requests are meant for `curl` or Postman, so never put `ADMIN_API_KEY` in front end code.
