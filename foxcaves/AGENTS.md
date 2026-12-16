# AGENTS.md

Guidance for AI coding agents working in this repository.

## Overview

foxCaves is a file and link hosting service.

- **Backend**: Lua (LuaJIT) running inside OpenResty/nginx. Lives in `backend/`.
- **Frontend**: React + TypeScript SPA (react-bootstrap, react-router), built with Vite. Lives in `frontend/`.
- **Storage**: MariaDB/MySQL (via `resty.mysql`), Redis, and local or S3 file storage.
- **Packaging**: part of the FoxDen core monorepo. `nix/packages/foxcaves` (from the repo root) builds everything, along with the nginx ACME module the production build needs (`nginx-acme.nix`). `nix run ../nix#foxcaves.dev.stack` (from here) runs the app with MariaDB and Redis (no containers; state goes to `data/stack`). It runs on islandfox as `foxDen.services.foxcaves` (`nix/modules/nixos/services/foxcaves.nix`).

## Layout

```
backend/
  includes/         bootstrap (init.lua sandboxes globals), autoloader, executors
  modules/foxcaves/ core modules (router, auth, csrf, database, permissions, ...)
    models/         user, file, link, news models
    storage/        local and S3 storage backends
  routes/           one file per route; auto-loaded by the router
  migrations/       timestamped .sql migrations, applied by migrator.lua
  nginx_*.lua       OpenResty lifecycle entry points
frontend/
  src/pages/        page components
  src/components/   shared components
  src/models/       API model classes (mirror backend models)
  src/utils/        API accessor, hooks, helpers
  test/             Playwright end-to-end tests
nginx/              nginx config templates (*.tpl)
config/             runtime Lua config (example.lua, testing.lua)
bin/foxCaves        entrypoint (renders the nginx config and starts OpenResty)
nix/stack.sh        foxcaves-stack: the app with MariaDB and Redis
```

## Commands

Backend (run in `backend/`):

- `npm ci` then `npm run lint` — prettier check on `**/*.lua` plus `luacheck .`
- `npm run fmt` — format Lua with prettier
- `npm run new-migration -- <name>` — create a new timestamped migration file

Frontend (run in `frontend/`):

- `npm ci` then `npm run lint` — eslint + prettier check
- `npm run fmt` — eslint --fix + prettier write
- `npm run build` — production build into `frontend/build`
- `npm test` — Playwright tests; requires the full stack running (see below)

Nix (from here):

- `nix build ../nix#foxcaves` — build the production package
- `nix run 'nixpkgs#nixfmt-tree' -- --ci` (in `../nix`) — check Nix formatting

Running tests end-to-end (mirrors `.forgejo/workflows/foxcaves.yml` at the repo root):

```sh
nix build '../nix#foxcaves.dev'
# /etc/hosts must map app.foxcaves and cdn.foxcaves to 127.0.0.1
nix run '../nix#foxcaves.dev.stack' &  # serves on :8080 using config/testing.lua
cd frontend && source ../result/share/foxcaves/env && npm test
```

Always run the relevant linters before finishing. CI runs lint (frontend, luacheck, backend prettier), the Nix build, and the Playwright tests.

The revision both halves report (`GIT_REVISION`, `/api/v1/system/info`'s `release`) is the store hash of the sources the package builds from, not a commit.

## Backend conventions

- **Sandboxed module environment.** Modules capture every global they need as locals at the top of the file (`local ngx = ngx`, `local setmetatable = setmetatable`, ...) and then call `require('foxcaves.module_helper').setmodenv()`. After that line, reading or writing any global raises an error. Add new locals above `setmodenv()` when you need more globals.
- `init.lua` strips dangerous functions (`os.execute`, `os.exit`, most of `jit` and `debug`). Do not rely on them.
- Allowed globals are listed in `backend/.luacheckrc`; keep luacheck clean. Max line length is 200.
- **Routes**: each file in `backend/routes/` calls `R.register_route(path, method, opts, handler, openapi_descriptor)`. Path params use `{name}` and arrive in `route_vars`. Use `R.make_route_opts()` (logged in), `R.make_route_opts_anon()` (anonymous allowed), or `R.make_route_opts_admin()` (admin only). The descriptor is an OpenAPI operation object and is required; it feeds `/api/v1/openapi.json`. Keep it accurate when changing request/response shapes.
- Return errors with `utils.api_error(message, status)`; read request bodies with `utils.get_post_args()`; the current user is `ngx.ctx.user`.
- **Models** expose `get_public()` / `get_private()` (and `get_admin()` where relevant) plus matching `get_*_fields()` schemas that `openapi.lua` publishes as `<model>.public` / `<model>.private` / `<model>.admin`. Update both the serializer and its schema together.
- Use `permissions.check(obj)` for access checks on fetched objects.
- **Database**: schema changes go in a new migration under `backend/migrations/` (never edit an existing migration). SQL is MySQL/MariaDB dialect.

## Frontend conventions

- Strict TypeScript and a strict eslint config (typescript-eslint, unicorn, eslint-react, import-x, cspell). Fix lint rather than disabling it; if a disable is unavoidable, add a `-- reason` comment as existing code does.
- cspell runs via eslint; add legitimate new words to `frontend/words.txt`.
- API calls go through `APIAccessor` (`src/utils/api.ts`), which handles CSRF tokens. Model classes in `src/models/` wrap API responses and should stay in sync with backend model fields.
- Playwright tests live in `frontend/test/` and use the helpers in `fixtures.ts` / `utilities.ts`. Add or update tests for user-facing changes.
- The account page offers ShareX presets (`src/utils/sharex.ts`), generated with the user's username and API key. Keep them in step with the file and link creation routes; `test/sharex.spec.ts` sends what ShareX would.

## Style

- `.editorconfig`: UTF-8, LF, final newline, 4-space indent (2 for YAML).
- Lua uses single quotes and prettier formatting (`backend/.prettierrc`).
- Match the surrounding code; keep comments sparse.

## Git / PRs

- This lives in FoxDen core (`git.foxden.network/FoxDen/core`); see the root `AGENTS.md` for PRs. **Merging a change here deploys it to islandfox.**
- Don't commit `config/` (other than `example.lua` and `testing.lua`), `data/`, `result`, or build output (see `.gitignore`).
