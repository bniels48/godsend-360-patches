# GODsend 360: Brady's hard fork

A hard fork of [GODsend 360](https://github.com/ghostyshell/GODSend-360) with the
[web console](https://github.com/alanmatiasdev/godsend-web-console) folded in,
built for running headless on Linux.

This started as a patch set kept against both upstreams so each change could be
submitted and retired. As of 2.15.0 it is a hard fork: the full source of both
projects lives here with the changes committed, and development continues here.
The `main` branch keeps the old patch-set history; the notes below describe
what the patch set added and still apply.

Credit for the foundations belongs upstream: **ghostyshell** for GODsend 360 and
**Alan Matias** for the web console. Both are MIT licensed and this repository
keeps their licence texts intact.

## Building and deploying

    sudo scripts/godsend-deploy.sh --home /mnt/storage --god-path Content/0000000000000000

The script builds the web UI into the server's embed folder, runs `go vet` and
the whole test suite, compiles one static binary, installs it as a systemd
service and rolls back if the new binary does not come up. `--build-only`
stops after the build.

## Since the hard fork

- **xbdm transport.** Installs go over the Xbox debug monitor (TCP 730, the
  service Xbox 360 Neighborhood uses, loaded as a DashLaunch plugin), which is
  up on any dashboard. Reads use whichever of xbdm and Aurora FTP is free, so
  browsing keeps working during an install. See `src/server/infrastructure/xboxfs`.
- **Accent colours** on the Configuration page.

---

## What this adds

### 1. GOD installs land where the dashboard can see them

Upstream names GOD install folders `<Game Name> - <TitleID>`. That is right for a
standalone `GOD` folder, which a dashboard scans by path, so the name is only a
label.

`GODSEND_CUSTOM_GOD_PATH` lets you redirect installs into the Xbox Content tree,
and there the folder name is an index, not a label. The console looks for:

    Content\0000000000000000\<TitleID>\00007000\<package>

A descriptive name in that position is never matched, so neither the retail
dashboard nor Aurora lists the title even though the package is intact. This
patch uses the bare Title ID when a custom GOD path is set, and leaves the
default folder behaviour untouched.

Also removes `GodFolderName`, which looked like it did this job but was never
called from anywhere - the naming was inline in `TransferGame`.

→ [ghostyshell/GODSend-360#7](https://github.com/ghostyshell/GODSend-360/issues/7) *·* `godsend-upstream.patch`

### 2. Console settings persist server-side

The web console keeps the Xbox IP, Aurora root and language in `localStorage`, so
every browser and every device starts blank. On iOS it recurs, because Safari
evicts `localStorage` for sites untouched for about a week.

Adds `/webui/settings` (GET/POST) persisted to `webui-settings.json` in the data
folder, following the existing `webui-queue.json` and `webui-artwork.json`
convention. Fields are pointers server-side, so saving one setting does not
clobber the others and an explicit empty string clears a value rather than being
ignored. `localStorage` stays the synchronous value for first paint and the
server settings hydrate over it, so it still works when the endpoint is absent.

`godsend.serverUrl` deliberately stays browser-only: you need the server address
before you can ask that server for anything.

→ [web console #6](https://github.com/alanmatiasdev/godsend-web-console/issues/6) *·* `webui-console.patch`

### 3. One Aurora root, used everywhere

The Aurora install root appeared in three places, each with its own copy and its
own hardcoded `/Hdd1/Aurora` default. The script install destination was worst:
hardcoded and never persisted at all.

Adds a shared module so the library root, the artwork root and the script install
destination all derive from one value, saved server-side. The script destination
follows the root unless you hand-edit it, in which case your override sticks.

This matters for any install whose Aurora folder is not named `Aurora` -
`discoverAuroraRoot` probes a fixed candidate list, so a custom folder name is
never auto-detected and previously had to be typed in every field, in every
browser.

→ *part of* `webui-console.patch`

### 4. Cloudflare solver configurable from the UI

Upstream reads `GODSEND_CF_SOLVER_URL` for the dlxbgame source, and the only
documented way to set it is the Docker compose file. Running natively, there was
nowhere to put it.

Adds a **Cloudflare solver** section to the Configuration page. Saving publishes
the value into the process environment, which is where the dlxb resolver already
reads it, so it takes effect without a restart and needs no changes to upstream's
dlxb code. An explicit environment variable still wins, so operator config is
never overridden by a stored value.

The nav item is renamed Connection → **Configuration**, since the page now holds
more than connection settings.

→ *part of* `webui-console.patch`

### 5. `go test ./...` passes on a patched checkout

Upstream's `TestMCPCoversEveryRoute` asserts every registered route has a matching
MCP tool. The integration registers 17 `/webui/*` routes and declares no tools for
them, so the test fails on any patched checkout - before this patch set, not
because of it.

MCP is a loopback-only interface for the Aurora script; browser endpoints are not
meant to be MCP tools. The integration now excludes the `/webui/` prefix from that
assertion rather than inventing tools. Best effort: if upstream reshuffles the
test, integration warns instead of breaking the build.

→ [godsend-web-console#7](https://github.com/alanmatiasdev/godsend-web-console/issues/7) *·* `webui-console.patch`

### 6. A stalled upload no longer wedges every other FTP operation

FTP to a console is serialised by a per-IP semaphore, because Aurora's FTP
server mishandles concurrent data channels. An upload therefore holds that
semaphore for as long as it runs.

When a console stops reading its data channel it advertises a zero TCP receive
window, and the upload's `Write` blocks. The kernel retransmits with
exponential backoff, reaching intervals of many minutes. The existing stall
watchdog fires correctly after 60s and calls `Quit()` - but that closes the
*control* connection, and the blocked write is on the *data* connection. The
write stays parked, the semaphore stays held, and every other operation to that
console queues behind a transfer that will never finish. Observed in the wild:
eight minutes with `bytes_acked` unchanged and `rwnd_limited` at 100%.

Adds a per-write deadline via a `DialWithDialFunc` wrapper, which goftp applies
to both the control and data connections. Transfers that are merely slow are
unaffected: it bounds a single write call, not the transfer, and a chunk that
cannot move in 60s means roughly half a KB/s.

→ [ghostyshell/GODSend-360#8](https://github.com/ghostyshell/GODSend-360/issues/8) *·* `godsend-upstream.patch`

### 7. Failed content installs retry instead of vanishing

Games route through `SavePendingFTPJob` / `RetryFTPJobForever`: persisted to
disk, retried forever, surviving restarts. Content installs - title updates and
DLC - were a fire-and-forget goroutine that logged the error and dropped the
job. A console that was asleep or briefly unreachable lost the install outright,
while a game queued behind the same outage recovered on its own.

The retry machinery already had a `case "content"`. It was unreachable because
`TransferContent` hardcoded content type `00000002`, so it could only ever
reinstall DLC, never a title update. Adds a content type to the pending job and
a post-transfer hook so a retried title update still ends up the active one.

→ [ghostyshell/GODSend-360#9](https://github.com/ghostyshell/GODSend-360/issues/9) *·* `godsend-upstream.patch`

### 8. A failed RETR shifted every later transfer in the session

On Aurora's FTP server, a RETR that fails (typically `550` for a missing file)
leaves its data connection queued on the server's single passive port. goftp
dials that connection *before* sending RETR, so the server never consumes it.
The next transfer in the same session is handed the stale connection, and the
shift runs down the rest of the session: the next STOR stores zero bytes, the
one after it stores the previous one's payload, and a large upload stalls
writing into a connection nobody reads.

Reproduced on a console in a scratch folder:

```
RETR does-not-exist       -> 550
STOR a.txt  "AAAA"        -> a.txt is 0 bytes
STOR b.txt  "BBBBBBBB"    -> b.txt contains "AAAA"
(fresh session, no failed RETR: both land correctly)
```

GODsend triggers it on every first content install: `writeContentMarker` reads
`.godsend.json` before writing it, and on a first install that file does not
exist. The marker then stored nothing and the package stored the marker's JSON
- a 229-byte "title update" that the scanner reported as **active**, or a
330-byte DLC. Large uploads stalled at the start until the write deadline from
section 6 fired, which is why a retry usually "fixed" it.

An earlier version of this patch added a settle delay after the marker write.
It did not help - the stale connection does not expire - and it has been
removed.

Three changes:

- Every RETR goes through `RetrExisting`, which checks with SIZE (control
  connection only) first, so a missing file never gets a data connection.
- Every upload is verified by SIZE afterwards. A mismatch is a failure, and the
  retry path reconnects - a fresh session is what clears a shifted one.
- A floor in the scanner: anything below `0x400` bytes cannot hold a
  LIVE/PIRS/CON header, so debris is not reported as installed content.

→ [ghostyshell/GODSend-360#10](https://github.com/ghostyshell/GODSend-360/issues/10) *·* `godsend-upstream.patch`

### 9. The library loads while a transfer is running

Loading the Aurora library was entirely client-side: every browser FTP-fetched
`content.db` and `settings.db`, parsed them with sql.js, then ran a probe batch
of `cd`/`pwd` across every scan path and candidate drive. Every tab, every
refresh, from scratch - all of it behind the same semaphore an upload holds. The
page simply timed out mid-transfer.

Upstream had already built the escape hatch: `/ftp/batch` accepts
`lock_wait_ms`, `BatchTry` returns `busy` instead of blocking, and the doc
comment describes serving cached data when the lock is unavailable. Nothing
used it, and there was no cache to serve.

Adds a server-side cache of both databases plus the resolved drive map. One FTP
read is shared by every browser; a warm cache needs no FTP at all. A refresh
that cannot get the lock serves the cached copy flagged stale, with its age,
rather than failing. Parsing stays in sql.js, so no SQLite driver enters the
server and it still builds with `CGO_ENABLED=0`.

→ `webui-console.patch`

### 10. Installed DLC and updates come from an index

Same problem, same shape: the DLC and updates panel scanned the console's
Content tree over FTP on every open, so it timed out during a transfer -
which is exactly when you are most likely to be queueing the next thing.

Adds an index of what is installed, stored per title and drive, re-confirmed
against the console after every upload and on demand. Reads never touch FTP.
Scans run on one background worker that checks whether the console is free and
re-queues on a backoff rather than parking on the lock; duplicate requests
coalesce, so a burst of uploads for one game is a single rescan.

The scan itself is upstream's `ScanInstalledContent`, cached rather than
reimplemented, so there is one implementation of the header, marker and
`.disabled` handling rather than two that can disagree. A **Re-check console**
button on the library and content pages forces a rescan and says plainly when
one is queued behind a transfer.

→ `webui-console.patch`

### 11. Title updates go to `000B0000`, under the name the source gives them

Every XboxUnity title update was hardcoded to content type `00005000` and
renamed to `<titleid>_TU<n>_<mediaid>.bin`. `00005000` is the Original Xbox
game type - the ISO converter in this same codebase uses it for exactly that -
so updates landed in a folder the console does not load them from. Aurora's
file manager labels it "Xbox Title". Moving a file to `000B0000` by hand still
did not apply it, because the name was still wrong.

XboxUnity already serves the right answer:

```
Content-Disposition: attachment; filename=tu00000001_00000000
header: LIVE  contentType=000B0000  mediaID=7CD33B56  titleID=584111F7
```

`tu00000001_00000000` is the name Xbox Live uses, and the name a working
update already had on the console. Every Minecraft update uses it.

The install path now keeps the filename from `Content-Disposition`, takes the
content type from the package header rather than the catalog label, and
`isTUContentType` no longer accepts `00005000` - which also stops real Original
Xbox games being listed as title updates. The download is checked against
`Content-Length` too.

→ [ghostyshell/GODSend-360#11](https://github.com/ghostyshell/GODSend-360/issues/11) *·* `godsend-upstream.patch` *·* likely the main cause of [#5](https://github.com/ghostyshell/GODSend-360/issues/5)

### 12. Content installs no longer leave ghost queue entries

Upload progress for a DLC or title update was posted under the game's name,
while the job itself lives under `"<game> - <item>"`. Every content install
created a second queue entry that never received a finished state - named after
the game, or blank when the game name was empty. Progress now goes to the job's
own entry, and an empty game name falls back to the title ID.

→ [ghostyshell/GODSend-360#12](https://github.com/ghostyshell/GODSend-360/issues/12) *·* `godsend-upstream.patch`

### 13. Internet Archive credentials and dlxbgame on the Configuration page

Parity with the desktop app. The Internet Archive cookie and S3 authorization
are stored on the server, applied without a restart, and never returned to the
browser: the API has no authentication, so `GET /webui/settings` reports only
whether each one is set. Values with control characters are rejected so a
pasted newline cannot inject a header into archive.org requests.

dlxbgame.com is an opt-in catalog source with its two platforms - disc ISOs
(installed as GOD) and Jtag/RGH builds (installed as XEX). The server already
supported both; the console had no way to reach them.

→ `webui-console.patch`

### 14. Installed content is listed by name, not by filename

DLC and avatar items installed by the console or by Aurora have no GODsend
marker, so the panel showed each one as its raw 32-character package filename.
Every package header already carries the English display name and description
the console's own storage screen uses (UTF-16 at `0x411` and `0xD11`). The
scanner now reads them - whole files for small packages, so no transfer is cut
off midway - and caches them by path and size so rescans do not repeat the
work. The filename stays available as a tooltip.

→ `godsend-upstream.patch` *·* `webui-console.patch`

### 15. "Retry upload" on completed jobs

GODsend deleted the converted files as soon as an upload succeeded, so sending
something again - after content went missing on the console, say - meant
downloading and converting it from scratch.

Every success path already had a failure branch that builds a complete retry
record (`PendingFTPJob`) for the pending-upload queue. Success now builds the
same record and *moves* the uploaded files into `Completed/` instead of
deleting them. "Retry upload" re-runs the existing upload code from there.
Because uploads skip files the console already has at the right size, a retry
re-sends only what is missing or wrong.

Kept data is capped by `GODSEND_RETAIN_GB` (default 100); the oldest goes
first, and `0` restores delete-on-success. Releases that bundle several
packages of different types into one job are not kept yet.

→ `godsend-upstream.patch` *·* `webui-console.patch`

---

### 16. Auto-remove finished uploads after a delay

Configuration has a new "Finished uploads" box: minutes to wait after an
upload finishes before GODsend removes the job from the queue and deletes the
files kept for "Retry upload".

- `-1` (the default) never removes anything, which is the old behaviour.
- `0` removes the job the moment the upload is verified, so there is no Retry
  upload for it.
- Any other value (up to a year) removes it that many minutes after it
  finished. A sweep runs every 30 seconds, and it uses the saved finish time,
  so the timer survives a restart.

Only jobs in the finished state are touched; anything queued, running or
failed is left alone.

→ `webui-console.patch`

---

### 17. Every title update Aurora knows about

The title updates panel only showed the one file in `000B0000`, and every
Minecraft update has the same file name (`tu00000001_00000000`), so it was
labelled "Title Update v1" whichever version it was.

Aurora records every update it has seen in its `content.db` (`TitleUpdates`,
with the real version, its size and where its backup lives) and which one is
selected in `settings.db` (`ActiveTitleUpdates`). GODsend already keeps a
shared copy of both for the Xbox Library page, so the panel now reads them
too:

- the installed file is matched to Aurora's entry by name and size and gets
  its real name and version;
- every other update Aurora has is listed below it, tagged "In Aurora cache"
  or "No Aurora backup", with no install, move or delete buttons;
- "Re-check console" re-reads Aurora's databases as well.

It is read only. Switching updates is still done in Aurora.

→ `webui-console.patch`

---

### 18. One place to set the Aurora folder

The Aurora install folder could be typed on the Xbox Library page as well as
in Configuration, and each browser kept its own copy, so the two could
disagree. The library box is gone: the page shows the folder read only, and
Configuration is the one place to change it. Every page now reads the
server's saved value first, so a change made in one browser reaches the
others. If nothing is saved yet, the library still finds the folder on the
console once and saves it.

→ `webui-console.patch`

---

### 19. Game name suggestions on the DLC and updates page

The DLC and updates page needed a title ID; typing "minecraft" into the game
name box did nothing. The box now suggests games from the console's Aurora
library as you type (any part of the name, or the start of a title ID), and
picking one fills in the title ID and drive and loads the panel. Arrow keys
and Enter work. The list comes from the server's shared copy of Aurora's
database, so it costs no FTP.

Also fixes the Catalog sources checkbox sitting flush against the panel edge.

→ `webui-console.patch`

---

### 20. Renew the PIA VPN from the Configuration page

When the container runs its downloads through a Private Internet Access
WireGuard tunnel, the key PIA issued can quietly expire and every download
then times out (the kill switch correctly blocks everything rather than leak).
Fixing it used to mean logging in to PIA and rebuilding `pia.conf` by hand.

`vpn/godsend-vpn` is a small helper for the container that does it for you:
it logs in to PIA, registers a fresh key with the server you pick, writes a new
`/etc/wireguard/pia.conf` (kill switch included, old one kept as a timestamped
backup), checks it parses, restarts the tunnel, and puts the old config back if
the new one will not connect. The Configuration page has a **VPN** panel with
username, password and server location. The username and last server are
remembered; the password never is.

How it is kept safe:
- The web server never touches WireGuard. It talks to the helper over a Unix
  socket (`/run/godsend-vpn.sock`) that only root and the `godsend` group can
  open; the helper runs as root through a socket-activated systemd unit.
- The login is the only step that needs the internet while the tunnel is down.
  It runs as a throwaway system user (`piagen`) that is let past the kill switch
  for those few seconds only; the exception is removed afterwards, even on error.
- The password goes to PIA over HTTPS on curl's stdin. It is not put on a command
  line, in a log, in the saved state or in the browser.
- It refuses to restart the tunnel while a download or upload is running (the
  page offers "Renew anyway").
- The page talks to the server over plain HTTP like the rest of the web UI, so
  use it on a network you trust.

Install on the container, as root, from the `vpn` folder: `sh install.sh`.
The panel stays hidden until the helper is installed. CLI: `godsend-vpn status`,
`godsend-vpn regions`. Tests: `python3 -m unittest vpn/test_godsend_vpn.py`.

→ `webui-console.patch` and the `vpn/` folder

---

### 21. Sign in to the Internet Archive with email and password

The Internet Archive panel asked for a raw Cookie header and an S3
authorization string, which are easy to get wrong. It now takes your
archive.org email and password. The server exchanges them at archive.org's own
login endpoint (the one the official `ia` tool uses) for the cookie and keys
downloads need, saves those exactly where the manual fields saved them, and
forgets the password. The panel shows whether you are signed in, and Clear
signs out.

→ `webui-console.patch`

---

### 22. Archive.org DLC packs as a DLC source

The DLC and updates page now also searches the Archive.org item
`msx360gcdlc` ("Microsoft Xbox 360 - Game Collection [DLC]"), about 870
per-game DLC packs. The item is login-gated, so sign in on the Configuration
page (Internet Archive panel) first; without a sign-in its downloads are
refused.

- Packs are listed by game name ("Alan Wake - DLC pack"), not by their dotted
  release names, and a region tag is shown when it is not region free.
- A pack is a RAR. It is downloaded with your Internet Archive sign-in,
  unpacked (7-Zip is used when the built-in reader cannot open a RAR5 file),
  and every package inside is uploaded to
  `Content/0000000000000000/<TitleID>/<type>/` using the title ID in the
  package's own header.
- Packs can be large (some are several GB). Archives are not kept for
  "Retry upload"; queue the pack again if an upload fails.
- Existing cached catalogs are kept. After an update the server fetches only
  the collections it is missing instead of rebuilding everything.

→ `godsend-upstream.patch`

---

### 23. Keep a copy of the original download

The dialog that sends a catalog game to the Xbox has a new checkbox, **Keep a
copy of the original file in the Downloads folder**. When it is ticked, the
archive that was downloaded (zip, 7z or rar, as the source gave it) is also saved
in a `Downloads` folder next to the `Transfer` folder, before GODsend unpacks
and converts it. It works for Minerva, Internet Archive, dlxbgame and ROM
downloads and is off by default. It is also remembered when a game goes through
the waiting queue or the wish list.

The copy is a hard link where the disk allows it, so it costs no extra space or
time. Set `GODSEND_DOWNLOADS` to put the folder somewhere else. Local-library
games are already files you have, so the option is not shown for them. Nothing
in the Downloads folder is ever cleaned up automatically.

→ `godsend-upstream.patch` and `webui-console.patch`

---

### 24. Source dropdown on the DLC and updates page

When a game's DLC and title updates come from more than one source (Minerva,
Internet Archive, Xbox Unity), a **Source** dropdown appears above the lists.
Pick one to show only the downloads from that source, or leave it on "All
sources". It lists only the sources that actually returned something for the
game, and never hides what is already installed. Source names are now shown as
Minerva, Internet Archive and Xbox Unity instead of their short codes.

→ `webui-console.patch`

---

## Install

```sh
sudo ./godsend-deploy.sh --help
```

The script clones both upstreams, applies both patches, builds the UI, runs the
integration, runs the tests, compiles a static binary, and installs it as a
systemd service - verifying the result and rolling back automatically if the new
binary does not come up.

A typical headless install with data on a NAS mount and GOD titles going into the
Content tree:

```sh
sudo ./godsend-deploy.sh \
     --home /mnt/storage \
     --torrent-temp /opt/godsend/torrent-dl \
     --god-path Content/0000000000000000 \
     --install-solver
```

`--build-only` builds without installing and needs no root.

Notes worth reading before you run it:

- **`--torrent-temp` matters** when `GODSEND_HOME` is a network share. BitTorrent
  writes poorly over SMB and NFS; point staging at local disk.
- **`--god-path` takes forward slashes.** A backslash does not survive the
  environment and you end up with a single folder named `Content0000000000000000`.
- **The script refuses to restart over a running job.** Interrupting a download
  loses it: the partial data survives in the staging directory but the queue entry
  does not, so GODsend will not resume. `--force-restart` overrides if you mean it.
- **The solver URL is not written to the env file** on purpose, because an
  environment variable overrides the UI field.

Requires git, curl, node ≥ 20, npm, go ≥ 1.21. Deploying needs root.

## After installing

In the web UI under **Configuration**:

1. Enter the Xbox IP and save.
2. Set the Aurora root if it is not `/Hdd1/Aurora`. Everything else that needs
   it, including the script install destination, follows from that one value.

On the Xbox, enable FTP: **Aurora → Settings → Network → Enable FTP**.

## Security

The GODsend API has no authentication. Keep it on a trusted network, or put
authentication in front of it with a reverse proxy. The same applies to
FlareSolverr, which `--install-solver` binds to loopback for that reason.

## Licence and attribution

MIT, matching both upstreams. `THIRD-PARTY-NOTICES` carries the licence text of
every dependency linked into the binary or bundled into the web UI, which is
required if you redistribute builds rather than just source. It is generated from
the dependency graph - regenerate it when dependencies change.

Not affiliated with ghostyshell/GODSend-360, alanmatiasdev/godsend-web-console,
Microsoft, or the Aurora dashboard project.
