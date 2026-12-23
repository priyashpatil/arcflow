# Web app

A single-page app that shows the live map and manages ArcFlow's settings. The
Go server embeds the built files and serves them.

```diagram
╭──────────────────────╮  REST (generated client)  ╭──────────────────╮
│ TanStack Query cache │◀─────────────────────────▶│ ArcFlow REST API │
╰──────────┬───────────╯                           ╰──────────────────╯
           ▲ patch on each delta                   ╭──────────────────╮
           ╰───────────────────────────────────────│ SSE stream       │
           │                                       ╰──────────────────╯
           ▼
╭──────────────────────╮  ╭──────────────────────╮  ╭──────────────────╮
│ shell: top bar,      │─▶│ live map canvas      │─▶│ detail panel;    │
│ TanStack Router      │  │ React Flow nodes,    │  │ pages as sheets  │
│                      │  │ groups, edges        │  │ over the map     │
╰──────────────────────╯  ╰──────────────────────╯  ╰──────────────────╯
```

## Parts

- **Shell and routes** (`web/src/routes`): the root route keeps the map
  mounted under a top bar with the breadcrumb, and holds the view in its
  search params; new nodes, audit log, datasources, and settings are routes
  that open as sheets over it; guarded in `beforeLoad`.
- **Sign-in** (`web/src/auth`): OIDC with PKCE against the user's identity
  provider; attaches the access token to API and SSE requests.
- **API client** (`web/src/api`): SDK, query options, and query keys
  generated from the server's OpenAPI document by `@hey-api/openapi-ts` with
  its TanStack Query plugin.
- **Live updates** (`web/src/live`): one SSE subscription through
  `eventsource-client` over `fetch`, carrying the bearer token; it writes
  snapshots and patches into the query cache.
- **Canvas** (`web/src/map`): React Flow nodes, group frames, animated edges,
  lens, depth, opening nodes in place, and selection dimming; maps
  `/topology` responses to React Flow nodes and edges by their view IDs.
- **Layout** (`web/src/map/layout`): `elkjs` in a web worker computes
  positions for each view, one frame's level at a time.
- **Panels** (`web/src/panels`): node and link details with sparklines, and
  the override editor, whose form follows the override schema in OpenAPI.
- **Forms and tables** (`web/src/components`): TanStack Form and Table for
  settings and lists.

## Rules every change keeps

- Uses only the public REST API and the SSE stream.
- Live data arrives only over SSE: live queries use `staleTime: Infinity`,
  never `refetchInterval`, and no refetch on focus or reconnect; events update
  the cache with `setQueryData` under the generated query keys.
- Paginated lists are invalidated by events, not patched.
- Tokens never go in URLs, including the SSE request.
- The only edits are override fields on nodes and edges; the app never moves,
  adds, or redirects nodes or links, and holds no state of its own beyond
  view preferences.
- Positions are never stored: a view is laid out with nodes fed to ELK in
  key order, so the same topology lands in the same place; opening or
  closing a node lays out from the map on screen, so other cards keep their
  order and are only pushed aside.
- Layout direction comes from the view; a user's own direction switch and
  view depth are view preferences kept in the browser and the URL, so links
  reproduce the same view.
- Icons load from `icon_url` only through `<img>`, under a CSP that allows
  the icon CDN and image URLs only; generic shapes from `lucide-react`, by
  node type or workload category, stand in when none is set or it fails to
  load.
- A patch whose `previous_revision` does not match the last revision seen
  triggers a snapshot reload; the stream reconnects with a fresh token when
  it closes at expiry.
- Motion means traffic and color means health: nodes show healthy green,
  degraded amber, down red, or stale grey; links are blue, or grey when
  stale; an idle link does not move.
- Changing the view never blanks the map: the last map stays until the next
  view's layout lands, and cards move to their new places.
- Link speed follows traffic volume; every link has the same width.
- Stale data is shown as stale, never as healthy.
- Large levels show groups, not hundreds of cards; problems surface on the
  group header.
- Secret fields are write-only inputs that show only "set" and when they
  changed.
