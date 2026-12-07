# GODsend 360

A game manager for RGH and JTAG Xbox 360 consoles. Pick a game in a browser or
on the console, and the server fetches it, converts it to Games on Demand
format, and installs it on the console's drive over your home network.

It runs as one Go binary with a React web console built in, so it fits a small
Linux box or container that stays on all the time. A desktop app and an Aurora
script are included for people who prefer those.

## What it does

- **Game library.** Browse and install from Internet Archive, Minerva Archive,
  dlxbgame.com, or your own Transfer folder. ISOs are converted to GOD, XEX
  and DLC are placed where the dashboard looks for them, and multi-disc sets
  are handled.
- **Two ways to talk to the console.** Installs go over the Xbox debug monitor
  (xbdm, TCP 730), which is up on any dashboard once DashLaunch loads it, so
  Aurora does not need to be open. Aurora FTP still works. In automatic mode
  reads use whichever connection is free, so browsing stays responsive while a
  big install is running.
- **Console management.** Library view with artwork, moving games between
  drives, a file manager, DLC and title update install, delete, move and
  activate, with game name autocomplete.
- **Save games.** Pick a game by name, back up saves from every profile,
  copy them between profiles or drives, or delete them. Gamertags are read
  from the profile packages.
- **Web console.** Works from a phone or desktop browser. Queue, transfer
  progress, settings and the console connection are saved on the server, and
  the accent colour is selectable.
- **Aurora script.** The original in-dashboard browser still ships for people
  who want to start installs from the couch.

## Running it

Build, test and install as a systemd service in one step:

    sudo scripts/godsend-deploy.sh --home /mnt/storage --god-path Content/0000000000000000

The script builds the web UI into the server, runs `go vet` and the test
suite, compiles one static binary, installs the service, and rolls back if the
new binary does not come up. Use `--build-only` to stop after the build.

Docker is also supported through `docker-compose.yml`. For headless setup see
[docs/headless-setup.md](docs/headless-setup.md).

On the console you need an RGH or JTAG machine with DashLaunch, and either
`xbdm.xex` loaded as a plugin or Aurora running with its FTP server on.

## Settings worth knowing

| Variable | Purpose |
| --- | --- |
| `GODSEND_XBOX_TRANSPORT` | `auto`, `xbdm` or `ftp`. Overrides the setting in the web console. |
| `GODSEND_CUSTOM_GOD_PATH` | Install GOD packages into the console's Content tree. |

The full list of routes, folders and environment variables is in
[docs/api-reference.md](docs/api-reference.md). Features are described in
[docs/features.md](docs/features.md).

## Repository layout

- `src/server/` Go backend: services, console filesystem layer, HTTP API.
- `web/` React web console, embedded into the server at build time.
- `src/electron-app/` optional desktop wrapper.
- `aurora-scripts/` the Lua script that runs inside Aurora.
- `scripts/` build and deploy tooling.

Contributor and agent notes are in [AGENTS.md](AGENTS.md). Release history is in
[CHANGELOG.md](CHANGELOG.md). How this project diverged from its starting point
is in [FORK.md](FORK.md).

## Credits and license

This project would not exist without two others:

- **[GODsend 360](https://github.com/ghostyshell/GODSend-360)** by ghostyshell.
  The Go backend, the Aurora script, the ISO to GOD conversion, the Internet
  Archive, Minerva and dlxbgame.com sources and the desktop app all come from
  this project.
- **[GODsend web console](https://github.com/alanmatiasdev/godsend-web-console)**
  by Alan Matias. The React web console is built on this project.

Thank you to both authors. This repository started as a fork of their work and
has been developed independently since; [FORK.md](FORK.md) describes what has
changed. Both projects are MIT licensed, and their license notices are kept in
[LICENSE](LICENSE) and [THIRD-PARTY-NOTICES](THIRD-PARTY-NOTICES).

This project is not affiliated with dlxbgame.com, Minerva Archive or Internet
Archive. Only download content you have the right to use.
