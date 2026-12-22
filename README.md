<p align="center">
  <img src=".github/assets/banner.svg" alt="Brickstock - which sets do we own, and where are they?" width="100%">
</p>

<p align="center">
  <a href="https://github.com/benascode/brickstock/actions/workflows/ci.yml"><img src="https://github.com/benascode/brickstock/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-blue" alt="License: MIT"></a>
  <a href="https://go.dev/"><img src="https://img.shields.io/badge/go-1.27-00ADD8?logo=go&logoColor=white" alt="Go 1.27"></a>
</p>

# Brickstock

An inventory of a family's LEGO® sets: which sets there are, in which condition
and where they are kept. Brickstock is a small web app in a single container.
The user interface is in German.

## Contents

- [Features](#features)
- [Quick start](#quick-start)
- [Configuration](#configuration)
- [Running it elsewhere](#running-it-elsewhere)
- [Operations](#operations)
- [Security](#security)
- [Development](#development)
- [License](#license)

## Features

- Add a set by the number on its box. Name, year, theme, number of parts and
  picture come from a local copy of the public catalog.
- Own the same set more than once, each with its own location, condition and
  notes.
- Building instructions are downloaded from the manufacturer once and then stay
  on your disk, even if they disappear from the internet. Scans of old ones can
  be uploaded as PDF.
- Count the parts of a set, minifigures included, by picture and color. Whatever
  is missing ends up in one list for all sets.
- Order the missing parts of several sets together: lists for LEGO Pick a Brick,
  and a BrickLink wanted list for what LEGO does not sell. Parts on their way are
  not ordered twice, and a delivery is booked on the sets.
- Create, rename and delete locations freely. The sets of a deleted location
  move to another one.
- Search and filter by text, location, condition, missing instructions and missing parts.
- Accounts for the family: children look and count parts, adults edit, admins manage accounts.
- Works offline. Only catalog updates, new pictures and new instructions
  need internet access.

## Quick start

Requires Docker with Compose.

```sh
docker compose up --build --detach
docker compose logs brickstock
```

Open <http://localhost:8080> and create the first account with the setup code
from the log. The first start downloads the catalog.

## Configuration

Settings for `compose.yml`, for example in a file named `.env`:

| Variable            | Default          | Purpose                                                    |
| ------------------- | ---------------- | ---------------------------------------------------------- |
| `BRICKSTOCK_LISTEN` | `127.0.0.1:8080` | Address and port. `0.0.0.0:8080` opens it to the network   |
| `BRICKSTOCK_DOMAIN` |                  | Domain name for `compose.https.yml`                        |
| `BRICKSTOCK_HTTPS`  | `false`          | `true` behind an HTTPS proxy: cookies are sent over HTTPS only |

## Running it elsewhere

Brickstock runs wherever Docker does, on amd64 and arm64.

- **Mac:** the [quick start](#quick-start) with Docker Desktop or a similar app.
- **Proxmox VE or another computer at home:** a small VM with Docker. Set
  `BRICKSTOCK_LISTEN=0.0.0.0:8080` to reach it from the home network.
- **Azure or another cloud:** a small VM with Docker, a domain name that points
  to it and open ports 80 and 443. Caddy gets the certificate:

  ```sh
  echo "BRICKSTOCK_DOMAIN=bricks.example.org" >> .env
  docker compose -f compose.yml -f compose.https.yml up --build --detach
  ```

To move, make a backup on the old computer and restore it on the new one.

## Operations

All data is in the volume `data`: the SQLite database, the catalog files, the
pictures and the instructions. Large sets have several hundred megabytes of them. Use a local
disk, SQLite does not work reliably on network shares.

Instructions are fetched one file at a time and only for sets in the
inventory. They are copyrighted and meant for private use: do not make them
public. Removing a set keeps its instructions, delete them on its page first if
you do not need them.

### Backup

An admin can download a backup of everything in the app. On the server:

```sh
umask 077 # the file is for you only
docker compose exec -T brickstock /brickstock -backup > ~/brickstock.new &&
  mv ~/brickstock.new ~/brickstock-$(date +%F).tar
```

Restore it into a new, empty installation before the first start:

```sh
docker compose build
docker compose run --rm -T brickstock -restore < ~/brickstock-2026-12-31.tar
docker compose up --detach
```

On a server with `compose.https.yml`, add `-f compose.yml -f compose.https.yml`
to each of these commands.

The backup contains the accounts and the instructions. Keep it private.

### Catalog

The catalog is updated once a week. An admin can do it earlier, but not more
than once a day.

## Security

- Without HTTPS, passwords cross the network unencrypted. Use plain HTTP only
  on this computer or in a home network you trust. On the internet, put an
  HTTPS proxy in front, as `compose.https.yml` does. For another proxy, set
  `BRICKSTOCK_HTTPS=true`, keep the default `BRICKSTOCK_LISTEN` and pass on the
  original `Host` header.
- Passwords are hashed with Argon2id. Five wrong passwords lock a name for a
  minute.
- Orders happen in the shops: the app only prepares lists and never sees payment
  data.
- The container runs without root, without capabilities and with a read-only
  file system.

## Development

```sh
go test -race -timeout 60s ./...
go run .
```

## License

[MIT](LICENSE)

Catalog data: [Rebrickable](https://rebrickable.com/). BrickLink is a trademark of
its owner. LEGO® is a trademark of
the LEGO Group, which does not sponsor, authorize or endorse this project.
