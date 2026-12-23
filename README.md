<p align="center">
  <img src=".github/assets/banner.svg" alt="brickstock - a worker downloads the set catalog and the building instructions, the web process manages sets, locations, counted parts and orders, both use a PostgreSQL 19 database" width="100%">
</p>

<p align="center">
  <a href="https://github.com/benascode/brickstock/actions/workflows/ci.yml"><img src="https://github.com/benascode/brickstock/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="https://github.com/benascode/brickstock/pkgs/container/brickstock"><img src="https://img.shields.io/github/v/tag/benascode/brickstock?sort=semver&label=release" alt="Latest release"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-blue" alt="License: MIT"></a>
  <a href="https://go.dev/"><img src="https://img.shields.io/badge/go-1.27.5-00ADD8?logo=go&logoColor=white" alt="Go 1.27.5"></a>
  <a href="https://www.postgresql.org/"><img src="https://img.shields.io/badge/postgresql-19.0-4169E1?logo=postgresql&logoColor=white" alt="PostgreSQL 19.0"></a>
  <a href="https://docs.docker.com/compose/"><img src="https://img.shields.io/badge/docker%20compose-2.24.4%2B-2496ED?logo=docker&logoColor=white" alt="Docker Compose 2.24.4 or newer"></a>
  <a href="#requirements"><img src="https://img.shields.io/badge/platform-amd64%20%7C%20arm64-475569" alt="amd64 and arm64"></a>
</p>

<p align="center">
  <a href="https://github.com/GoogleContainerTools/distroless"><img src="https://img.shields.io/badge/distroless-debian%2013-4285F4?logo=google&logoColor=white" alt="distroless Debian 13"></a>
  <a href="#proxmox-ve"><img src="https://img.shields.io/badge/proxmox%20VE-VM-E57000?logo=proxmox&logoColor=white" alt="Proxmox VE"></a>
  <a href="#automatic-setup"><img src="https://img.shields.io/badge/opentofu-VM-FFDA18?logo=opentofu&logoColor=black" alt="OpenTofu creates the VM"></a>
  <a href="#automatic-setup"><img src="https://img.shields.io/badge/ansible-setup-EE0000?logo=ansible&logoColor=white" alt="Ansible sets it up"></a>
  <a href="https://caddyserver.com/"><img src="https://img.shields.io/badge/caddy-HTTPS-1F88C0?logo=caddy&logoColor=white" alt="Caddy for HTTPS"></a>
  <a href="https://www.w3.org/TR/WCAG22/"><img src="https://img.shields.io/badge/WCAG-2.2%20AA-005A9C" alt="Checked against WCAG 2.2 AA"></a>
  <a href="https://github.com/GoogleChrome/lighthouse-ci"><img src="https://img.shields.io/badge/lighthouse-checked-F44B21?logo=lighthouse&logoColor=white" alt="Checked with Lighthouse"></a>
  <a href="https://playwright.dev/"><img src="https://img.shields.io/badge/playwright-browser%20tests-2EAD33" alt="Browser tests with Playwright"></a>
  <a href="#telemetry"><img src="https://img.shields.io/badge/opentelemetry-optional-425CC7?logo=opentelemetry&logoColor=white" alt="OpenTelemetry, optional"></a>
  <a href="#features"><img src="https://img.shields.io/badge/languages-DE%20%7C%20EN-475569" alt="German and English"></a>
  <a href="https://github.com/features/actions"><img src="https://img.shields.io/badge/github%20actions-CI%2FCD-2088FF?logo=githubactions&logoColor=white" alt="GitHub Actions"></a>
</p>

# brickstock

An inventory of a family's LEGO® sets: which sets there are, in which condition
and where they are kept. Brickstock is a small web app for home or the cloud.
The user interface is in English and German.

## Contents

- [Features](#features)
- [How it works](#how-it-works)
- [Requirements](#requirements)
- [Quick start](#quick-start)
- [Configuration](#configuration)
- [Running it elsewhere](#running-it-elsewhere)
- [Operations](#operations)
- [Security](#security)
- [Design notes](#design-notes)
- [Limitations](#limitations)
- [Development](#development)
- [License](#license)

## Features

**Sets**

- Add a set by the number on its box. Name, year, theme, number of parts and
  picture come from a local copy of the public catalog.
- Every set can be added only once: the search shows which ones are there already.
  Copies from before version 1.2 stay. Each set has a location, a condition and
  notes. Create, rename and delete locations freely.
- Building instructions are downloaded from LEGO once and then stay on your disk,
  even if they disappear from the internet. Scans of old ones can be uploaded as PDF.
- Search and filter by text, location, condition, missing instructions and
  missing parts.

**Parts**

- Count the parts of a set, minifigures included, by picture and color.
- Count together: everybody takes a color on their own phone and sees the counts of
  the others within seconds. If two people count the same part, the app asks which
  number is right.
- Whatever is missing ends up in one list for all sets. Order it with a list for
  LEGO Pick a Brick and a BrickLink wanted list for what LEGO does not sell.
- Parts on their way are not ordered twice. A delivery is booked on the sets.

**For the family**

- An account for everybody: children look and count parts, adults edit, admins
  manage accounts.
- English or German, chosen in each account. Until then the browser decides.
- Made for phone and desktop, light and dark. With HTTPS it can be installed as an app.
- Works offline. Only catalog updates, new pictures and new instructions need
  internet access.

## How it works

```mermaid
flowchart LR
    U[Family] --> W[web]
    W <--> D[(database: PostgreSQL 19)]
    K[worker] <--> D
    R[Rebrickable] -->|catalog, pictures| K
    L[lego.com] -->|instructions as PDF| K
    K --> F[(files)]
    F --> W
    W -->|order lists| P[LEGO Pick a Brick, BrickLink]
```

| Component | Task |
| --- | --- |
| `web` | pages, accounts, counting, orders. Keeps nothing in memory that another instance would need |
| `worker` | downloads the catalog, pictures and instructions. `web` wakes it through the database |
| `database` | PostgreSQL 19, everything except files |

`web` and `worker` are the same image with another command. `migrate` creates or
updates the tables before they start.

| What | Source | When |
| --- | --- | --- |
| Sets, part lists, colors | [Rebrickable downloads](https://rebrickable.com/downloads/) | first start, then once a week |
| Pictures | Rebrickable | when they are needed, then kept |
| Building instructions | `https://www.lego.com/de-ch/service/building-instructions/<number>` | once for every set you add, then kept |

The order lists are files that you upload in the shop yourself.

## Requirements

- Docker Engine or Docker Desktop with Compose 2.24.4 or newer, on amd64 or arm64
- Disk space for the instructions: up to several hundred megabytes for a large set
- For access from other devices: a domain name for HTTPS

## Quick start

```sh
git clone https://github.com/benascode/brickstock.git
cd brickstock/docker-compose
(umask 077; echo "DATABASE_PASSWORD=$(openssl rand -hex 24)" > .env)
docker compose up --detach
docker compose logs web
```

Open <http://localhost:8080> and create the first account with the setup code
from the log. The first start downloads the catalog.

## Configuration

Settings are environment variables. Compose reads them from
`docker-compose/.env`, see `.env.example`:

| Variable | Default | Purpose |
| --- | --- | --- |
| `DATABASE_PASSWORD` | required | Password of the database, set at the first start |
| `BRICKSTOCK_VERSION` | `latest` | Version of the image, for example `1.0.0` |
| `BRICKSTOCK_LISTEN` | `127.0.0.1:8080` | Address and port of plain HTTP, for this computer only |
| `BRICKSTOCK_DOMAIN` | | Domain name for HTTPS |
| `BRICKSTOCK_CERTIFICATES` | `/etc/letsencrypt` | Folder of certbot, for `compose.certificate.yml` |
| `BRICKSTOCK_BACKUP` | | Folder for `compose.backup.yml` |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | | Collector for telemetry, off if empty |
| `BRICKSTOCK_HTTPS` | `false` | `true` behind an HTTPS proxy: cookies are sent over HTTPS only |

Without Compose, `DATABASE_URL` or the standard `PG*` variables name the
database. `brickstock` without a command lists all commands and variables.

## Running it elsewhere

Brickstock runs wherever Docker does. Run all commands in `docker-compose/`.

- **Mac:** the [quick start](#quick-start) with Docker Desktop or a similar app.
- **Proxmox VE or another computer at home:** a small [VM with Docker](#proxmox-ve)
  and [HTTPS at home](#https-at-home).
- **A server on the internet:** Docker, a domain name that points to it and open
  ports 80 and 443. Caddy gets the certificate. Create `.env` as in the quick
  start, then:

  ```sh
  echo "BRICKSTOCK_DOMAIN=bricks.example.org" >> .env
  echo "COMPOSE_FILE=compose.yml:compose.https.yml" >> .env
  docker compose up --detach
  ```

With `COMPOSE_FILE` in `.env`, all other commands on this page stay the same.

To move, make a backup on the old computer and restore it on the new one.

### Proxmox VE

A VM is the recommended place for Docker on Proxmox VE, a container (LXC) is not.
1 CPU, 1 GB of memory and 16 GB of disk are enough for a start.

1. Create a VM from the
   [Debian 13 cloud image](https://cloud.debian.org/images/cloud/trixie/latest/)
   (`genericcloud`) with a cloud-init drive that has your SSH key and the network.
2. Install Docker from Debian. Use `sudo` for all `docker` commands:

   ```sh
   sudo apt update
   sudo apt install --no-install-recommends docker.io docker-cli docker-compose git
   ```

3. Clone the repository and create `.env` as in the [quick start](#quick-start),
   then set up [HTTPS](#https-at-home).

Steps 1 to 3, HTTPS, firewall, backups and self-healing also work [with two
commands](#automatic-setup).

### Automatic setup

OpenTofu creates the VM, Ansible does everything else. It uses a domain at Cloudflare,
see [HTTPS at home](#https-at-home).

1. Upload the Debian image to a storage with the content type *import*. Copy
   `tofu/example.tfvars` to `tofu/brickstock.tfvars` and
   `ansible/inventory/example.yml` to `ansible/inventory/hosts.yml`, and fill them in.
   More settings are in `ansible/group_vars/all.yml`.
2. Create the VM. The API token needs rights on its pool, the storages
   and the network bridge (`SDN.Use`) only:

   ```sh
   cd tofu
   export PROXMOX_VE_ENDPOINT=https://pve.example.org:8006/
   read -rs PROXMOX_VE_API_TOKEN # user@pve!name=secret
   export PROXMOX_VE_API_TOKEN
   tofu init
   tofu apply -var-file=brickstock.tfvars
   ```

3. Set it up. Run the same command again for repairs and other settings:

   ```sh
   cd ../ansible
   pip install -r requirements.txt # in a virtual environment
   ansible-playbook -i inventory/hosts.yml site.yml
   ```

If the backup folder has data and the machine has no database yet, Ansible restores it. So
after a loss the same two commands bring everything back, if the folder is on another
device (`brickstock_backup_mount`). The state file of OpenTofu stays on your computer.

### HTTPS at home

With a domain name of your own, the app gets a valid certificate without being
reachable from the internet: Let's Encrypt checks a DNS record, not the app. This
example uses Debian and a domain at Cloudflare. Certbot has plugins for other
providers.

1. In the DNS of your router, point `bricks.example.org` to the computer.
2. Create a Cloudflare API token that may edit the DNS of this zone only, and store it as
   `dns_cloudflare_api_token = <token>` in `/root/cloudflare.ini`, mode 0600.
3. Get the certificate. Certbot renews it by itself and restarts Caddy afterwards:

   ```sh
   sudo apt install --no-install-recommends certbot python3-certbot-dns-cloudflare
   sudo certbot certonly --dns-cloudflare \
     --dns-cloudflare-credentials /root/cloudflare.ini --domain bricks.example.org \
     --deploy-hook "docker ps --quiet --filter label=com.docker.compose.project=brickstock --filter label=com.docker.compose.service=caddy | xargs --no-run-if-empty docker restart"
   ```

4. Start the app. Only port 443 is open, there is no plain HTTP:

   ```sh
   echo "BRICKSTOCK_DOMAIN=bricks.example.org" >> .env
   echo "COMPOSE_FILE=compose.yml:compose.certificate.yml" >> .env
   sudo docker compose up --detach
   ```

## Operations

The volume `database` has the data, the volume `files` the pictures, the
instructions and the catalog files.

Instructions are fetched one file at a time and only for sets in the
inventory. They are copyrighted and meant for private use: do not make them
public. Removing a set keeps its instructions, delete them on its page first if
you do not need them.

### Backup

An admin can download a backup of everything in the app. On the server:

```sh
umask 077 # the file is for you only
docker compose exec -T web /brickstock backup > ~/brickstock.new &&
  mv ~/brickstock.new ~/brickstock-$(date +%F).tar
```

Restore it in the app too: an admin under *Administration*, or in a new installation on
the setup page instead of creating an account. It replaces everything; the state from
before stays on the server until the next restore and can be downloaded there.

On the server it works with a new, empty installation before the first start:

```sh
docker compose run --rm -T worker restore < ~/brickstock-2026-12-31.tar &&
  docker compose up --detach
```

A backup does not depend on where the app runs or on the version of PostgreSQL,
and a newer brickstock can read it, so it also moves an installation. It contains
the accounts and the instructions: keep it private.

### Continuous backup

A backup by hand is only as new as the last one. With `compose.backup.yml` every change
of the database arrives in a folder within seconds, so almost nothing is lost if the
computer breaks. The folder belongs on another device, for example a mounted NAS.
Set `BRICKSTOCK_BACKUP=/srv/brickstock-backup` and add `:compose.backup.yml` to
`COMPOSE_FILE` in `.env`:

```sh
sudo mkdir -p /srv/brickstock-backup/{series,files}
sudo chown 70:70 /srv/brickstock-backup /srv/brickstock-backup/series
sudo chmod 700 /srv/brickstock-backup
sudo docker compose up --detach
```

The timers in `docker-compose/systemd/` do the rest on a Debian host with the
repository in `/opt/brickstock` and the package `rsync`. Install them and make the
first backup at once:

```sh
sudo cp systemd/* /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now brickstock-{backup,files,restore-test,heal}.timer
sudo systemctl start brickstock-files brickstock-backup brickstock-restore-test
```

| Timer | Task |
| --- | --- |
| `brickstock-backup` | every night a full copy of the database, kept for 14 days |
| `brickstock-files` | every hour a copy of the instructions and pictures |
| `brickstock-restore-test` | every week a restore into a throwaway database, which must have the newest change |
| `brickstock-heal` | every minute a restart of `web` or `caddy` if they hang |
| `brickstock-update` | every night the newest release, see [Update](#update) |

After a loss, on a new computer with the same files and `.env`:

```sh
sudo docker volume create brickstock_files
sudo rsync --archive /srv/brickstock-backup/files/ /var/lib/docker/volumes/brickstock_files/_data/
COMPOSE_FILE=compose.yml:compose.restore.yml sudo --preserve-env=COMPOSE_FILE docker compose up --detach --wait database &&
  sudo docker compose up --detach --remove-orphans
```

The restore fails if a change is missing. After it, a new series of backups starts: run
`sudo systemctl start brickstock-backup`.

The folder contains everything in readable form: protect it like the app. `.env` is
not in it, keep its password somewhere safe.

### Telemetry

With `OTEL_EXPORTER_OTLP_ENDPOINT` the app sends traces, metrics and logs to an
OpenTelemetry collector (OTLP over HTTP). It is off by default. Names, notes, search
texts and passwords are not sent, but IP addresses and browser versions are. To try it with
Grafana on your computer:

```sh
docker compose -f compose.yml -f compose.telemetry.yml up --detach # http://localhost:3000
```

### Update

```sh
git pull
docker compose pull
docker compose up --detach
```

Make a backup first. `migrate` updates the tables, there is no way back.

A machine from the [automatic setup](#automatic-setup) does this by itself every night,
`brickstock_auto_update: false` turns it off. It

1. looks for the newest release with the same first number, such as 1.4.0 after 1.3.2,
2. checks with `cosign` that the release workflow of this repository has built the image
   from that tag,
3. makes a backup,
4. starts the new version with the Compose files and timers that belong to it.

If the new version does not start or the machine is interrupted, the old one comes back and
that release is skipped.
`journalctl -u brickstock-update` shows what happened, `sudo systemctl start
brickstock-update` looks for an update at once. A new first number needs something by
hand, which this page then explains.

### Catalog

The catalog is updated once a week. An admin can do it earlier, but not more
than once a day.

## Security

- Plain HTTP is for the browser on the same computer only. For everything else use
  HTTPS, with `compose.https.yml` or `compose.certificate.yml`. For another proxy,
  set `BRICKSTOCK_HTTPS=true`, keep the default `BRICKSTOCK_LISTEN` and pass on the
  original `Host` header.
- Passwords are hashed with Argon2id. Five wrong passwords lock a name for a
  minute. Logins and changes to accounts are in the log, without the typed names.
- The pages load nothing from other servers and follow a strict content security
  policy. With HTTPS, HSTS and a host-bound session cookie are added.
- Orders happen in the shops: the app only prepares lists and never sees payment
  data.
- The app uses a database account that is no superuser. The database is in a
  network of its own, without access to the internet.
- The app containers run without root, without capabilities and with a read-only
  file system.

## Design notes

- **Two processes, one image:** pages stay fast while the worker downloads, and
  only the worker needs the internet. More services would cost more than they
  help a family.
- **PostgreSQL does it all:** it also wakes the worker (`LISTEN/NOTIFY`) and
  makes sure that there is only one, so there is no message broker.
- **Twelve-factor:** settings from the environment, logs to standard output,
  migrations and backups as commands of the same image.
- **Local copies:** part lists are copied once per set and instructions are
  kept as files, so the inventory survives changes at the sources.
- **Only sets you own:** instructions are never downloaded in bulk.
- **Lists instead of orders:** the shops have no public ordering interface for
  this. You check the cart and pay there.
- **One source for two languages:** the pages are written in English, German comes
  from the dictionary in `language.go`. The app does not start if a text of a page
  is missing there.

## Limitations

- Names of parts are in English in both languages, as in the shops. Sets that you own get
  their German name from LEGO, if there is one.
- Common names of locations are translated, such as "Keller" (basement). Others stay as
  you entered them.
- Printed parts and variants can have other numbers at BrickLink. The app lists
  them for a manual search.

## Development

```sh
cd go
docker run --detach --name pg --publish 127.0.0.1:5432:5432 --env POSTGRES_PASSWORD=test postgres:19.0-alpine3.25
export DATABASE_URL=postgres://postgres:test@localhost:5432/postgres
export TEST_DATABASE_URL=$DATABASE_URL
go test -race -timeout 90s ./...
go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.16.0 run ./...
go run ./cmd/brickstock migrate
go run ./cmd/brickstock web    # http://127.0.0.1:8080, files in go/data
go run ./cmd/brickstock worker # in a second terminal, with the same DATABASE_URL
```

To run your own build in Docker, use `docker compose -f compose.yml -f
compose.build.yml up --build --detach`.

The web pages have checks of their own in `lint/`:

```sh
cd lint
npm ci --ignore-scripts
npm run lint       # stylelint and eslint
npm test           # Playwright: axe (WCAG 2.2 AA), htmlhint, several people counting
npm run lighthouse # needs the session of the browser tests
```

The browser tests need Chrome, a fresh installation with `lint/demo.sql` and its
code in `SETUP_CODE`. The CI workflow shows the steps.

| Path | Content |
| --- | --- |
| `go/cmd/brickstock/` | command line |
| `go/internal/app/` | the app: catalog, instructions, parts, orders, languages, worker, backup, telemetry |
| `go/internal/update/` | automatic update of a machine |
| `go/internal/app/web/` | HTML templates, CSS and JavaScript |
| `dockerfiles/Dockerfile` | image for amd64 and arm64, build context is the root |
| `tofu/`, `ansible/` | VM on Proxmox VE and its setup |
| `lint/` | checks for the web pages, not part of the image |
| `docker-compose/` | `compose.yml`, `compose.https.yml`, `compose.certificate.yml`, `compose.build.yml`, `compose.backup.yml`, `compose.restore.yml`, `compose.telemetry.yml`, `systemd/`, `Caddyfile`, `database.sql`, `.env.example` |
| `.github/workflows/ci.yml` | lint, tests, container start, browser tests, Lighthouse, scans for vulnerabilities (also weekly) |
| `.github/workflows/release.yml` | a tag like `v1.0.0` publishes the image on `ghcr.io` |

## License

[MIT](LICENSE). The font Rubik is under the
[SIL Open Font License](go/internal/app/web/rubik-LICENSE.txt).

Catalog data: [Rebrickable](https://rebrickable.com/). BrickLink is a trademark of
its owner. LEGO® is a trademark of the LEGO Group, which does not sponsor, authorize or endorse this project.
