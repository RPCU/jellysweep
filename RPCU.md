# RPCU fork of jellysweep

Fork of [jon4hz/jellysweep](https://github.com/jon4hz/jellysweep), deployed in
the atlas production cluster (`clusters/production/jellysweep/`) as
`zot.rpcu.io/public/jellysweep`.

## What the fork adds

**Deletion requests**: any user can browse the libraries (dashboard tab
"Library") and ask for a movie or series to be deleted, even if
jellysweep has not picked it up. The browser shows posters (from Jellyfin,
through the image cache), the date added, the last stream (stats backend) and
the size of movies, filtered by library, searchable, and sorted by date added,
title, year or size on disk (largest first; sizes from Radarr/Sonarr, so
series have one too, cached 5 min).

- Requests wait for an admin in the admin panel (Requests tab, "Deletion
  requests"). Requests from admins are approved right away.
- At the next cleanup run, each approved request is added to the deletion
  queue, skipping the filters. Its delete date comes from the regular
  policies, so it waits the library's `cleanup_delay` (and disk usage
  thresholds still apply), like any other marked item.
- Queued items carry `media.user_requested = true`. Streaming the item or
  adding an exclude tag (including `jellysweep-ignore`) does not dequeue them.
  A keep request can still protect one.
- Items Jellyfin shows but Sonarr/Radarr do not manage end up as
  `unavailable`: jellysweep deletes through the arrs.
- New table `deletion_requests` (auto-migrated). History event
  `deletion_requested`. ntfy notifies admins of new requests if ntfy is set up.
- **Discord**: with `discord.enabled` and `discord.webhook_url` (env
  `JELLYSWEEP_DISCORD_ENABLED` / `JELLYSWEEP_DISCORD_WEBHOOK_URL`), every new
  deletion request is posted to the webhook (requester, library, link to the
  admin panel; admin requests are marked as auto-approved).
  Code: `internal/notify/discord/`.

**Buttons in Jellyfin**: `jellyfin-plugin/` (C#, image
`zot.rpcu.io/public/jellysweep-jellyfin:<sha8>`) puts "Keep or delete" on
the page of films and shows in Jellyfin's web page, and says when a title leaves,
how long it is kept and, for 14 days, how one's own request was decided. The
plugin calls, with the API key, `GET /plugin/library/:jellyfinId?username=` and `POST` `…/request-delete` or `…/request-keep`
with the name of the signed-in Jellyfin user; the rest is a normal request.
Requests of Jellyfin administrators are approved right away, as they may delete
the title in Jellyfin anyway. Set `JELLYSWEEP_URL` and `JELLYSWEEP_API_KEY` for
Jellyfin, the same key for Jellysweep. It is built for one Jellyfin version:
rebuild it before each upgrade.

**Other servers' titles** (Jellyfin federation plugins, path `msfp://…`) are
ignored everywhere: not listed, not counted, never deleted.

**Keep forever**: an admin protects any title without an end, from the library,
a keep request or the deletion queue ("Forever"), and ends it from the library
("End"). It is a keep request with `protected_until` in the year 9999; upstream
sets a `jellysweep-ignore` tag in Sonarr/Radarr instead, which still works.
Users can ask for it (`request-keep?forever=1`, column `wants_forever`); an
admin always decides, even for users with auto-approval, and may grant the
usual period instead.

**RPCU branding**: homepage palette in `input.css` (`@theme`; chart colours in
`stats.templ`), RPCU logo and icons in `internal/static/static/`. Keep them when
merging upstream; rebuild with `npm run build-css`.

**Lighter pages**: static files have a content hash in their address
(`static.URL`) and are kept by browsers for good; Inter is served by us; the
chart code, library and requests are fetched when their tab opens, and the
library continues while scrolling. The library's sizes are renewed in the
background after 5 minutes (one hour at most) and last streams reused for 10.

**Simpler pages**: plain names ("Leaving soon", "Library", "My requests"), one
card layout for phones and desktops, the tab kept in the address, and a grid
that loads every title in the chosen order (upstream's could skip some).

**Keep requests from the library**: the same tab ("Library") lets any user ask
to keep a title that is not in the deletion queue (for a queued one, the button
makes upstream's regular keep request).

- An admin approves it; requests from admins and users with auto-approval are
  approved right away. The title is then never queued, and deletion requests
  for it are refused, for the library's `protection_period`. Admins can end the
  protection early.
- Matched by Jellyfin ID or TMDB/TVDB ID, because Jellyfin gives a title a new
  ID when its file is replaced.
- Approving a keep declines the deletion request for the same title and the
  other way round. An admin's deletion request is not auto-approved while
  someone's keep request is pending.
- Users can cancel their own pending requests, of both kinds.
- New table `library_keeps`. Keep requests, for queued titles too, are posted to
  Discord. Code: `internal/engine/library_keeps.go`,
  `internal/database/library_keep.go`, `internal/api/handler/library_keeps.go`.

Code of the deletion requests: `internal/engine/deletion_requests.go`,
`internal/database/deletion_request.go`,
`internal/api/handler/deletion_requests.go`,
`internal/engine/jellyfin/search.go`,
`web/templates/components/deletion-requests.templ`.

API (session auth): `GET /api/library/items?library=&q=&sort=oldest|newest|title|year|size&page=`,
`GET /api/library/:jellyfinId/image`,
`POST /api/library/:jellyfinId/request-{delete,keep}`, `GET /api/deletion-requests`,
`GET /api/library-keeps`, `POST /api/{deletion-requests,library-keeps}/:id/cancel`;
admin: `GET /admin/api/deletion-requests`,
`POST /admin/api/deletion-requests/:id/{accept,decline}`,
`GET /admin/api/library-keeps`, `POST /admin/api/library-keeps/:id/{accept,decline,end}`.

## Image

`.github/workflows/rpcu-image.yaml` builds `rpcu.Dockerfile` on every push to
`main` and pushes `zot.rpcu.io/public/jellysweep:<sha8>` and
`:<upstream tag>-rpcu.<sha8>` (org secrets `REGISTRY_USER` /
`REGISTRY_PASSWORD`). Upstream's `ci.yml` runs lint and tests.

## Development

```sh
nix shell nixpkgs#go -c sh -c 'CGO_ENABLED=0 go test ./...'
nix shell nixpkgs#go -c go tool templ generate   # after editing *.templ
npm ci && npm run build-css                       # after adding Tailwind classes
```

Generated `*_templ.go` and `internal/static/static/dist/style.css` are
committed, as upstream does.

## Following upstream

Do not push `v*` git tags here: upstream's `release.yml` would run goreleaser.

```sh
git fetch upstream --tags
git rebase <new upstream tag>     # or merge
go tool templ generate && npm run build-css   # regenerate on conflicts
git push --force-with-lease origin main
```

Then bump the tag in atlas `clusters/production/jellysweep/deploy.yaml`. Also
re-check the `media` columns read by the atlas deletions-feed sidecar.
