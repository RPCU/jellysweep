# RPCU fork of jellysweep

Fork of [jon4hz/jellysweep](https://github.com/jon4hz/jellysweep), deployed in
the atlas production cluster (`clusters/production/jellysweep/`) as
`zot.rpcu.io/public/jellysweep`.

## What the fork adds

**Deletion requests**: any user can browse the libraries (dashboard tab
"Request deletion") and ask for a movie or series to be deleted, even if
jellysweep has not picked it up. The browser shows posters (from Jellyfin,
through the image cache), the date added, the last stream (stats backend) and
the size of movies, filtered by library, searchable, and sorted by date added,
title, year or size on disk (largest first; sizes from Radarr/Sonarr, so
series have one too, cached 5 min).

- Requests wait for an admin in the admin panel (Approval Queue tab, "Deletion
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

Code: `internal/engine/deletion_requests.go`,
`internal/database/deletion_request.go`,
`internal/api/handler/deletion_requests.go`,
`internal/engine/jellyfin/search.go`,
`web/templates/components/deletion-requests.templ`.

API (session auth): `GET /api/library/items?library=&q=&sort=oldest|newest|title|year|size&page=`,
`GET /api/library/:jellyfinId/image`,
`POST /api/library/:jellyfinId/request-delete`, `GET /api/deletion-requests`;
admin: `GET /admin/api/deletion-requests`,
`POST /admin/api/deletion-requests/:id/{accept,decline}`.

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
