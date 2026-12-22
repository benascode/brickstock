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
- [Roadmap](#roadmap)
- [Quick start](#quick-start)
- [Configuration](#configuration)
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
- Create, rename and delete locations freely. The sets of a deleted location
  move to another one.
- Search and filter by text, location, condition and missing instructions.
- Accounts for the family: children look, adults edit, admins manage accounts.
- Works offline. Only catalog updates, new pictures and new instructions
  need internet access.

## Roadmap

1. Parts and minifigures per set, list of missing parts
2. One order for the missing parts of several sets
3. Backup and restore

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
| `BRICKSTOCK_HTTPS`  | `false`          | `true` behind an HTTPS proxy: cookies are sent over HTTPS only |

## Operations

All data is in the volume `data`: the SQLite database, the pictures and the
instructions. Large sets have several hundred megabytes of them. Use a local
disk, SQLite does not work reliably on network shares.

Instructions are fetched one file at a time and only for sets in the
inventory. They are copyrighted and meant for private use: do not make them
public. Removing a set keeps its instructions, delete them on its page first if
you do not need them.

The catalog is updated once a week. An admin can do it earlier, but not more
than once a day.

## Security

- Without HTTPS, passwords cross the network unencrypted. Use plain HTTP only
  on this computer or in a home network you trust. On the internet, put an
  HTTPS proxy in front, set `BRICKSTOCK_HTTPS=true` and keep the default
  `BRICKSTOCK_LISTEN`. The proxy must pass on the original `Host` header.
- Passwords are hashed with Argon2id. Five wrong passwords lock a name for a
  minute.
- The container runs without root, without capabilities and with a read-only
  file system.

## Development

```sh
go test -race -timeout 60s ./...
go run .
```

## License

[MIT](LICENSE)

Catalog data: [Rebrickable](https://rebrickable.com/). LEGO® is a trademark of
the LEGO Group, which does not sponsor, authorize or endorse this project.
