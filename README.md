# GODsend 360

A game manager for RGH and JTAG Xbox 360 consoles. Pick a game in a browser or
on the console, and the server fetches it, converts it to Games on Demand
format, and installs it on the console's drive over your home network.

It runs as one Go binary with a React web console built in, so it fits a small
Linux box or container that stays on all the time. An Aurora script and an
Electron desktop app are in the repo too, but the web console is the main way
to use it.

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
- **Aurora script.** Browse and start installs from the dashboard itself.

## Getting started

There are no prebuilt releases yet, so you build it from source. You need Git,
Go 1.24 or newer and Node 20 or newer. The server is one static binary with the
web console embedded in it.

**1. Build and install (Linux).** This builds the web console, runs the tests,
compiles the binary, installs a systemd service and rolls back if the new build
does not come up:

    git clone https://github.com/bniels48/godsend-360-web-extended.git
    cd godsend-360-web-extended
    sudo scripts/godsend-deploy.sh --home /srv/godsend --god-path Content/0000000000000000

`--home` is where games, caches and settings live. `--god-path` makes GOD
installs land in the console's Content tree so the dashboard lists them. Run
the script with `--help` for the rest, or `--build-only` to build without
installing.

**Any other platform, or Docker.** Build by hand, or use Compose. Both are
covered in [docs/headless-setup.md](docs/headless-setup.md).

**2. Open the web console** at `http://<server-ip>:8080/ui/`, go to
Configuration and enter your Xbox's IP address. There is no login, so keep the
server on your home network.

**3. Prepare the console.** An RGH or JTAG Xbox 360 with DashLaunch, plus one of:

- `xbdm.xex` loaded as a DashLaunch plugin (port 730). Works on any dashboard,
  no Aurora needed.
- Aurora running with its FTP server on.

If you use both, leave the transport on `auto` and the server picks whichever
is free.

**4. Optional: the Aurora script.** Copy the `aurora-scripts/` folder to your
Aurora scripts folder on the console and set the server's IP in
`aurora-scripts/state.lua`. It lets you start installs from the couch.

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
