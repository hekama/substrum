# AGENTS.md — Substrum (PostgreSQL / TimescaleDB)

## Project Overview
Substrum is a lightweight, self-hosted MES/ERP web application for beverage manufacturing. It replaces a legacy MySQL/AppSheet setup with a Go + PostgreSQL/TimescaleDB stack designed for both mobile shop-floor use and printable A4 reports.

- **Domain & Business Rules:** See `docs/SPEC.md` for canonical production workflows, user roles (`admin`, `planner`, `qa`, `op1`, `op2`, `wh`, `viewer`), frozen BOM snapshots, print layouts (e.g., KVA-03-01 landscape A4 with 22 mm top margin), and external integrations. Inspect `docs/SPEC.md` before implementing business logic.

## Tech Stack (Strict)
- **Backend:** Go 1.23+, standard library `net/http` (Go 1.22+ routing patterns). No heavy web frameworks (no Gin, Echo, Fiber, etc.).
- **Database:** PostgreSQL + TimescaleDB via `github.com/jackc/pgx/v5/pgxpool`. Prefer explicit SQL over ORMs (no GORM).
- **Templates & UI:** `github.com/a-h/templ`, HTMX 2 (with `htmx-ext-sse` for `LISTEN/NOTIFY` real-time updates), Alpine.js, and Tailwind CSS.
- **Web Components:** Standalone Lit 3 components in `app/web/` (e.g., `<sub-signature-pad>`, `<sub-barcode-scanner>`, OCR inputs) bundled via `esbuild` into `app/static/js/components.js` and embedded directly in `templ` views. No Firebase imports or Vite dev server.
- **Infrastructure:** Docker Compose (`db`, `app`, `nodered`).

## Directory Structure & Scope Rules
- `app/` — Go application (`cmd/server/`, `views/`, `templates/documents/`, `internal/`, `web/`, `static/`). Primary workspace for feature development.
- `app/templates/documents/` — Standalone, human-editable A4 print/paper-mirror HTML templates (`kvalitetskontroll.html`, `tapprapport.html`) and `a4-base.css` rendered via Go's standard `html/template` inside an `<iframe>`. **STRICTLY LAYOUT-LOCKED** (see rule below).
- `app/web/` — Source for standalone Lit Web Components (`npm run build` outputs to `app/static/js/components.js`).
- `docs/SPEC.md` — Reference specification for domain rules and target features. Read-only unless business rules change.
- `db/init/` — Database schema (`01_schema.sql`). **Do not modify** unless explicitly instructed; always inspect it before writing SQL queries to verify exact table and column names.
- `migrate/` — Legacy MySQL-to-Postgres migration scripts. **Read-only / do not modify** unless explicitly asked.
- `docker-compose.yml` — Inspect for environment variables (`DATABASE_URL`, `STORAGE_DIR`, `PORT`), do not change service topology without approval.

## Strict Layout Lock (`templates/documents/`)
- Files inside `app/templates/documents/` (runtime path `templates/documents/`) are **STRICTLY LAYOUT-LOCKED**.
- AI agents must **NEVER** refactor, restyle, convert to `templ`, introduce Tailwind CSS classes, change table column widths, or alter A4 print geometry (`@page`, `.a4-sheet`, margins, borders) in `templates/documents/` unless the user explicitly asks to modify a specific document layout.
- When adding new data fields to an existing paper-mirror document, **ONLY** bind `{{ .Field }}` into the designated cell without touching surrounding HTML structure, table geometry, or CSS.

## Coding Standards
- **Idiomatic, minimal Go:** Keep handlers, queries, and templates small and readable. Avoid premature abstractions, unnecessary interfaces, or boilerplate layers.
- **Thick Database:** Leverage PostgreSQL features (`JSONB`, `LISTEN/NOTIFY`, constraints, views, TimescaleDB hypertables) rather than duplicating logic in Go.
- **Error handling:** Always handle and wrap errors with context (`fmt.Errorf("...: %w", err)`). Never silently ignore errors.
- **Templates & Components:** Run `templ generate` whenever `.templ` files are modified, and rebuild `app/static/js/components.js` (`npm --prefix app/web run build`) when Lit components change. Keep UI text in Swedish (`lang="sv"`) unless specified otherwise.
- **UI Icons:** Use flat SVG icons—no emojis in the UI.
- **Tests:** Write focused Go tests (`*_test.go`) for business logic, parsers, and HTTP handlers where appropriate. Run `go test ./...` before finishing a task.

## PWA & Offline Resilience (Strict Scope)
- **Installable PWA:** Serve `manifest.json` and a minimal Service Worker (`/sw.js`) from `app/static/` that only caches static assets (`components.js`, CSS, icons). Do not turn the app into an offline-first SPA.
- **Short Wi-Fi Drop Protection Only:** Offline queuing is strictly limited to text/SVG operator forms (e.g., `batch_controls`, stops) using a small `localStorage` queue (`substrum_offline_queue`) triggered on `htmx:sendError` and flushed on `online`/page load with a visible pending-sync banner.
- **Idempotency:** Any queued form submission must include a client-generated UUID (`client_id`) handled with `ON CONFLICT (client_id) DO NOTHING` in PostgreSQL to prevent duplicates on retry.
- **No Photos in `localStorage`:** Never queue camera images or OCR uploads in `localStorage`.

## Workflow & Verification
1. Read relevant files (especially `db/init/01_schema.sql`, `docs/SPEC.md`, and existing Go files) before making changes.
2. Keep edits strictly scoped to the current task.
3. Verify changes by building/running via Docker Compose (`docker compose up -d --build app`), checking logs (`docker compose logs app`), and testing endpoints.
4. Keep documentation (`README.md` or relevant `.md` files) updated if routes, env vars, or architecture change.
