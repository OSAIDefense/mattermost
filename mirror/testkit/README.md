# Mirror testkit

Black-box tests for the read-only Town Square mirror. Everything runs on 127.0.0.1 against a fake
Rocky; nothing authenticates to, reads from or writes to any real server.

## fake-upstream/

`node fake-upstream/server.js --token-file <file> [--collapsed-threads disabled] [--gap 400 --gap-type system_join_channel]` prints `{"api":N,"ws":N,"control":N}` when ready.

- **api**: Mattermost v11 REST under `/api/v4`, the way Rocky's main host serves it.
  - The reader must send `Authorization: Bearer <token>`.
  - Membership reads: `GET teams/{id}`, `teams/{id}/members/{uid|me}` and `channels/{id}/members/{uid|me}`.
  - Websocket upgrades on this port get a 404, because Rocky serves its websocket from a separate host. `config/client` points `WebsocketURL` at the ws port.
- **ws**: `/api/v4/websocket` only. Bearer auth on the upgrade, then a `hello` at seq 0.
  - The client can resume with `?connection_id=&sequence_number=` and gets the missed events replayed.
- **control**: test control, never proxied.

| route | effect |
|---|---|
| `POST /reset` | restore the seed world |
| `GET /world` | name→id maps (`named.threadT`, `users.alice`, `channels['private-x']`, ...) |
| `GET /post?id=<name or id>` | current state of a post |
| `GET /requests?since=N` | every request the fake received: method, path, query, port, whether auth was present (never the value) |
| `GET /ws` | `{connected, inbound}`: open upstream sockets and the frames received on them |
| `POST /mutate` | change the world and emit the matching event, as Rocky would. `{op: post\|edit\|delete\|react\|unreact\|hostile, ...}`. `emit:false` changes silently. Ops: `post {channel?, root?, user, message, type?, props?, name?}`, `edit {post, message}`, `delete {post}`, `react/unreact {post, user, emoji}`, `hostile {name}`, `burst {channel, n}`, `purge {post}`, `file_remove {file}`, `channel_rename {channel, display?, name?}`, `channel_convert`/`channel_archive`/`channel_restore {channel}`, `channel_set {channel, fields}` (silent), `membership {channel, user?, member}`, `channel_member_updated {channel}` |
| `POST /ws/drop {keep_id, refuse_ms}` | close upstream sockets. With `keep_id: false` the replay queue is forgotten. `refuse_ms` refuses reconnects for that long |
| `POST /hold {ms, match: since\|posts\|thread, min_per_page, channel?, status?}` | the next matching read (with at least `min_per_page`, in `channel` if given) takes its snapshot on arrival but answers `ms` later, or answers `status` as an error; `GET /hold` → `{armed, holding}` |
| `POST /revoke {mode}` | access changes as Rocky would show them. `channel-private`: Town Square becomes type P but the reader stays a member and can still read. `team-restricted`: the team stays type O with `allow_open_invite` false, and reads still work. `reader-removed`: the reader loses team and channel membership, and Rocky refuses the reads. `token`: everything returns 401. `restore` undoes the change |
| `POST /config {CollapsedThreads?, EnableAttributeBasedAccessControl?}` | change the authenticated `config/client`: the thread mode (default `always_on`) and the attribute-based access control flag (default the string `"false"`; `null` omits the key, any other value is sent as given), then emit `config_changed` |

**The fake is Rocky, not the filter.** It serves every channel, user and file to the reader, and it *accepts* writes, recording them. A gateway leak therefore shows up in `/requests` instead of being masked by a refusal.

**Seed conventions:**
- A value a viewer must never receive contains `CANARY_`.
- The id of an object a viewer must never receive starts with `zzleak`.
- The reader's id and username contain `canaryreader`.
- Hostile items inside Town Square:
  - burn-on-read root and reply
  - permalink preview of a private post
  - action cookies and integration secrets
  - a private-network link preview
  - user emails, auth data and notify props
  - Rocky's admin-only `post_deleted` copy with `delete_by` (sent on every delete)
- `hostile` emits ephemeral, typing, status, preferences, personal thread, other channel, private channel, DM, other team, burn, preview and action events.

## integration/ (opt-in)

From the repository root, with Node 24 and a Chromium that `playwright-core` can launch:

```
export MIRROR_IT=1
export MIRROR_WEBAPP_DIR=$PWD/webapp/channels/dist             # the built mirror webapp
export MIRROR_GATEWAY_BIN=$PWD/mirror/gateway/osai-mirror-gateway
export MIRROR_PLAYWRIGHT_DIR=<dir whose node_modules has playwright-core>
# optional: export MIRROR_LEGACY_GATEWAY_BIN=<a previous single-channel gateway binary>
node --test --test-concurrency=1 mirror/testkit/integration/mirror.it.mjs
node --test --test-concurrency=1 mirror/testkit/integration/navigation.it.mjs
```

`MIRROR_PLAYWRIGHT_DIR` may be omitted when `playwright-core` resolves from `mirror/testkit`. Each file runs in about one to two and a half minutes.

`mirror.it.mjs` starts the fake, then the real gateway binary on it, then the real production webapp in Chromium. Without `MIRROR_IT=1` the suite is skipped.

The tests cover:
- cold load
- live edits, deletes, reactions and reply counts
- fan-out to several viewers
- hostile events
- browser reconnect with no gap (the catch-up read is held while a live edit lands)
- gateway reconnect to Rocky
- refused foreign reads
- refused HTTP and websocket writes
- revocation that clears the open page
- the attribute-based access control flag: `"true"`, missing or `"False"` closes everything with only `config/client` read; `"false"` recovers without reload
- final token rejection
- a final scan for leaks and non-GET requests to Rocky

`navigation.it.mjs` (same env; the rollback test runs only with `MIRROR_LEGACY_GATEWAY_BIN=<a previous single-channel gateway binary you supply>`, else it is skipped) covers the two pinned channels, General and Web, through the real gateway with no browser-side routing:
- the catalog is exactly General and Web; other, unjoined, private and policy channels and unseen permalinks are unavailable without asking Rocky
- switching with per-channel history and cursors, simultaneous live updates, inactive-channel edits and deletes
- the native sidebar, Channels category, drag and Find channel (pair only, no search), the phone drawer at 370 px
- socket loss and a hello without a channel list; optional rollback to a previous single-channel gateway with General and Web tabs open
- unrelated membership events, a missing item, one failed history read and a live `channel_updated` never withhold Web
- each Web revocation (converted, archived, unjoined, policy-enforced, renamed): purge from page, storage and Redux, held reads and late permalink replies restore nothing, General stays live, re-admission without reload
- `-check` for the pair

`harness.mjs` holds the shared harness.
