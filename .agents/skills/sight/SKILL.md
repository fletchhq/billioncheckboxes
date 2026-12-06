---
name: sight
description: "Use when building or changing a Sight back-office panel or plugin: resources, sections, fields, rich text, widgets, uploads, actions, dashboards, trash, impersonation, quiversight."
---
<!-- fletch:managed skill=sight source=github.com/fletchhq/sight@v0.3.0 (fletch ax sync rewrites this file; delete this line to keep your own edits) -->

# Sight

Read when a change touches `github.com/fletchhq/sight`, `sight/richtext`, `sight/quiversight`, a resource, a panel, or a plugin.

## Rules

- Build a panel with `sight.New(id, sight.WithPolicy(policy), sight.WithSubject(fn), ...)`; both options are required. `panel.Register(resources...)`, then `fletch.MountAdmin(app, panel)` serves it under `/<id>` (`sight.WithPath("/partners")` for another prefix).
- A panel on a host of its own: `sight.WithPath("/")` plus `fletch.MountAdminHost(app, "admin.example.com", panel)`. `MountAdmin` refuses a root panel; infrastructure paths (`/healthz`, `/assets`, `/_fletch`) still reach the host.
- Generate instead of hand-writing: `fletch make resource <Name> --module m [--table t]` and `fletch make admin-page <Name> [--record <resource>]`.
- Resources read and write through `sight.NockRepo[T](table, idCol, ...)`. Give every repo `sight.Scope(fn)` for tenant data, or `sight.Unscoped()` on purpose (W0708). `sight.Version(col)` adds optimistic locking.
- Group form and detail fields with `res.Sections(sight.Section[T](title, fields...)...)` (explicit `[T]` required). Sections default to 2 columns; use `.Columns(1|2)`, `.Help(text)` (forms only), and `.Aside()` for a sticky right rail (omitted on `/new` when it only holds read-only fields). Flat `Fields(...)` still works and renders first in a default `"Details"` section.
- Control field layout and behavior with `.Span(1|2)` (`Textarea`, `Markdown`, `JSON`, `KeyValue`, `Files`, and `Images` default to `Span(2)`), `.HideWhenEmpty()`, and `.WriteOnly()` (allows a `nil` getter for form-only inputs instead of fake zero-value getters). Attach one row action beside a field on edit and detail pages with `field.Action(act)` (auto-registers the action, rejects bulk-only actions, falls back to the page header when the field is hidden).
- Use `sight.Files` and `sight.Images` (with `sight.Upload{MaxFiles: ...}`, default 10) for multi-file `[]string` fields alongside single-file `sight.File` and `sight.Image`. `Markdown` fields preview out of the box with Sight's built-in pure-Go sanitizing renderer; pass `sight.WithMarkdown(fn)` only to override it.
- Rich text: define one shared `*richtext.Renderer` (`github.com/fletchhq/sight/richtext`, zero JS, does not import `sight`) in `richtext.Markdown` or `richtext.HTML` mode with `WithClasses`, `WithAlign`, `WithLinks`, `WithImages`, and `WithFeatures`, then attach `editor.New(r, ...)` (`github.com/fletchhq/sight/richtext/editor`) to any string field with `.Widget(...)`. Reuse `r.Render(ctx, src)` in public Crest views so classes and markup match. Inline uploads use `editor.InlineImages(u, mediaBase)` (JPEG/PNG/WebP/GIF only, never SVG; removed images are kept unless `editor.DeleteRemovedImages()` is set).
- Custom widgets: implement `sight.Widget` (`WidgetKind`, `Assets`, `Input`, `Clean`, `Display`, `Text`) and attach with `field.Widget(w)` on string fields. Add `sight.WidgetEvents`, `sight.WidgetUploads`, and `sight.WidgetCSP` as needed; values stay plain strings and assets are served content-hashed under strict CSP.
- Access is RBAC: `<id>:access`, `<kind>:list|view|create|update|delete`, row checks, field `Can`/`CanEdit`, and `<kind>:<action>`. Mark private fields `.Sensitive()` and give them a `Can` (W0704).
- Audit writes in the same transaction with `sight.WithTxAudit(sight.SQLAudit)`; `RequireTxAudit` without it is W0707.
- Trash: `sight.SoftDelete(col)` on the `NockRepo` and `sight.WithSoftDeletes()` on the resource add the Trashed filter and the Restore and Force delete actions, which need `<kind>:restore` and `<kind>:force_delete`.
- Impersonation: `sight.WithImpersonation(im)` adds the exit button to the banner; start one from your own action with `im.Start`.
- Include `sight.Tables` in the Nock schema so `fletch db generate` creates the panel's state tables; Sight never runs DDL.
- Package a feature as a `sight.Plugin`: `PluginID()` matching `[a-z][a-z0-9-]*` and `Install(in *sight.Installer) error`, which declares resources, pages, widgets, nav, and a same-origin stylesheet and does no I/O. Install with `sight.WithPlugins(...)` or `panel.Use(...)` before serving. A failed install leaves nothing behind. Plugins get no extra privileges and the installer exposes no panel services.
- Styling uses the `--admin-*` CSS tokens with `light-dark()`; plugin CSS is a same-origin file, never inline.
- Quiver jobs: install `quiversight.Plugin(m, ...)` (`github.com/fletchhq/sight/quiversight`, ID `"quiver"`) and mount `quiversight.StylesheetHandler()` at `quiversight.StylesheetPath` (or `WithStylesheetPath`). Defaults: `"Jobs"` group, `quiver:view` / `quiver:manage`, limit `100`, panel path `"/admin"`. Options: `WithGroup`, `WithViewPermission`, `WithManagePermission`, `WithLimit`, `WithStylesheetPath`, `WithPanelPath`, `WithoutDashboard`, `WithAudit`. Handles `nil` or `quiver.ErrNotManaged` drivers with a notice instead of 500s; every mutation is CSRF-checked and audited.

## Tools

- `fletch ax inspect admin --json` lists panels, resources, and installed plugins.
- `fletch check --json` runs the W0700 to W0709 diagnostics.

## Docs

- `docs/sight.md`, `docs/richtext.md`, `docs/plugins.md`, and `docs/quiversight.md` in the Sight repo.

## Done when

- [ ] `fletch check --json` reports no W0700 to W0709.
- [ ] Every resource is scoped or deliberately `Unscoped`, and `sighttest.LeakScan` passes for each subject.
- [ ] Writes are audited, inside the transaction when the panel has `WithTxAudit`.
- [ ] A plugin's permissions appear in `panel.Permissions()` and its roles are seeded.
