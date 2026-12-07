# Web console guidelines

The React/Vite web console served by the GODsend backend at `/ui/`. Repository
rules, versioning and the changelog live in the root [`AGENTS.md`](../AGENTS.md).

## Layout

`src/App.tsx` composes the UI; feature modules (`queue.tsx`, `management.tsx`,
`artwork.tsx`, `settings-tools.tsx`, `vpn-panel.tsx`) hold the screens. HTTP
calls are in `src/api.ts`, translations in `src/i18n.tsx` (English and
Brazilian Portuguese, both required), accent colours in `src/theme.ts`, and
styling in `src/styles.css`, where accent tints derive from `--lime`.

The Go side of every `/webui/...` route lives in
`src/server/interfaces/http/webui_*.go`. `aurora-scripts-archive-fallback/` at
the repository root is the Aurora script the archive fallback installs.

## Commands

Node.js 20 or newer.

```sh
npm ci                                            # install locked dependencies
GODSEND_DEV_BACKEND=http://host:8080 npm run dev  # Vite dev server at /ui/
npm run build                                     # type-check, then build into the server's embed folder
```

`npm run build` writes to `src/server/interfaces/http/webui/`, which the Go
binary embeds, so build the UI before building the server.
`scripts/godsend-deploy.sh` does both.

## Style

Two-space indentation, single quotes, no semicolons, small functional
components. Put visible text in `i18n.tsx` rather than hard-coding it.
