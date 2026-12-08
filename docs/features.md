# Features

Everything here is in the Go server and its web console at `/ui/`, unless a
heading says otherwise. For routes and settings see
[api-reference.md](api-reference.md).

## Game library and installs

Browse Xbox 360, original Xbox, XBLA, digital, DLC, Xbox Live Indie Games, game
archive and retro ROM libraries. Pick a source, a game and a destination drive,
and the server handles the rest.

- **Sources.** Your local Transfer folder comes first, then Minerva Archive
  (BitTorrent through `aria2c`, no account), then Internet Archive (chunked
  parallel downloads, optional login), then dlxbgame.com for ISO and Jtag/RGH
  releases.
- **Install layouts.** GOD (Games on Demand), XEX folder, content (DLC), raw
  packages and ROMs. ISO conversion is done in Go with no external tools.
- **Multi-disc games.** The server checks each disc against a compatibility
  table and recommends GOD or content for Disc 2 and later.
- **Names.** Title names come from XboxUnity, then XboxDB, then an embedded
  list, so Aurora shows the right title.
- **Resilience.** If the console goes away mid-transfer, the job is kept and
  retried without downloading again.

## Talking to the console

- **xbdm** (TCP 730) works on any dashboard once DashLaunch loads `xbdm.xex`.
- **Aurora FTP** works when Aurora is running.
- **Automatic mode** (the default) installs over xbdm and reads over whichever
  connection is idle, so browsing stays quick during a large install. Failed
  connections are skipped for a short time before retrying.
- Pin a transport in Configuration, or with `GODSEND_XBOX_TRANSPORT`. The
  environment variable wins and locks the setting in the console.

## Console management

- **Library.** Installed games with artwork, search and drive information.
- **File manager.** Browse, upload, download, copy, move, rename and delete on
  the console, with progress for long jobs.
- **Move game to drive.** Move an installed game between drives.
- **launch.ini manager.** Keep several launch.ini profiles (Kids, Blades, NXE,
  Proto, Stock, whatever you like) in `Hdd:\launch_ini\`, switch with one click,
  edit, upload and delete them. A `; godsend-relive-theme: NAME` line also sets
  the ReLive theme. Changes take effect after a full power off and on.
- **Job queue.** Downloads, conversions and transfers in one list with speed and
  progress. Remove finished or stuck jobs.

## DLC and title updates

Type a game name and pick it from the suggestions. The server lists what is
installed on the console and what is available from Minerva, Internet Archive
and XboxUnity, including the Internet Archive title update collection. Install,
delete, move, or switch the active title update (the others are disabled by
renaming).

## Save games

Pick a game by name, then back up saves from every profile, copy them between
profiles or drives, or delete them. Profile gamertags are read from the profile
packages. Backups are kept under `Saves/<gamertag> (<XUID>)/<game> - <titleID>/`.

## Downloads

- **Debrid.** Real-Debrid or TorBox can speed up torrent downloads, and TorBox
  Internet Archive downloads for public items. The server falls back to the
  normal source if debrid fails.
- **Cloudflare and rate limits.** dlxbgame.com links can go through a
  FlareSolverr-compatible solver, proxies or Tor. See the environment variables
  in [api-reference.md](api-reference.md).
- **Link health.** dlxbgame.com links are checked and dead ones are hidden.

## Web console

- Works on a phone or desktop browser. Settings are stored on the server.
- Accent colour: Xbox green, cyan, magenta, yellow, red, blue, violet or orange.
- Server logs and the cache status page at `/debug`.

## Tools

- **ISO to GOD** and **ISO to XEX** conversion for ISOs you already have.
- **Aurora script.** Browse and start installs from the dashboard.
- **MCP server** at `/mcp` on by default, so AI assistants running on the same
  machine can drive the server. Turn it off with `GODSEND_MCP_ENABLED=0`.

## Desktop app (optional)

The Electron app in `src/electron-app/` adds tools the web console does not
have yet: an Aurora asset editor for covers and banners, an Aurora library
sync, and a BadUpdate USB builder. It has no published builds. See
[building.md](building.md).
