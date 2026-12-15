# Read-only channel mirror

The optional mirror build uses the Mattermost web app to show the General
(`town-square`) and Web (`web`) channels in the `osai` team. Visitors can read
history, open threads and attachments, and follow live updates without signing
in. The gateway holds the upstream reader's session, verifies the pinned
channels, and serves a limited read-only API and WebSocket to visitors.

**Join the Conversation** opens the current channel or visible post on Rocky
Linux Mattermost in the same tab. Rocky handles sign-in after navigation.
The mirror omits the link when it cannot verify the current channel or post.

## Build

Use the Node and npm versions in [webapp/package.json](../webapp/package.json)
and Go 1.26 or later. From the repository root:

```sh
(cd webapp && npm ci && MM_READ_ONLY_MIRROR=1 npm run build)
(cd mirror/gateway && CGO_ENABLED=0 go build -trimpath -o osai-mirror-gateway .)
```

The mirror web app is built into `webapp/channels/dist`. Run the usual
`npm run build` inside `webapp` with the mirror flag unset to build the standard
web app.

## Configure and check

Use an upstream service and reader session authorized for anonymous
redistribution of these two channels. The reader must already belong to the
team and both channels. The gateway checks eligibility and history access
before admitting them. The upstream must explicitly report attribute-based
access control (ABAC) as disabled in its authenticated client configuration.
The gateway pauses the mirror if the setting is enabled, missing, or invalid.
Upstream access-policy, configuration, or license changes can briefly
disconnect viewers while the gateway clears cached content and checks access
again.

Store the reader's session token as the sole contents of a file readable only
by the gateway account, and keep it outside the repository.

Create a local JSON config with these fields. Replace the bracketed
placeholders with your own values. For HTTPS deployments, use HTTPS and WSS
origins for the upstream URLs. Each URL is a bare origin.

```json
{
  "listen": "127.0.0.1:8065",
  "upstream_url": "<UPSTREAM_URL>",
  "upstream_ws_url": "<UPSTREAM_WS_URL>",
  "team_name": "osai",
  "channel_name": "town-square",
  "team_id": "<TEAM_ID>",
  "channel_id": "<GENERAL_CHANNEL_ID>",
  "web_channel_name": "web",
  "web_channel_id": "<WEB_CHANNEL_ID>",
  "webapp_dir": "<ABSOLUTE_PATH_TO_WEBAPP_CHANNELS_DIST>",
  "token_file": "<TOKEN_FILE>",
  "reconnect_min_ms": 1000,
  "reconnect_max_ms": 30000,
  "revalidate_s": 30,
  "upstream_rps": 10,
  "web_readmit_s": 300
}
```

1. Set the independently verified team and General IDs in the config. Set
   `web_channel_id` to an empty string and run the check below. Verify that
   the returned team and General IDs match your pins, then put the returned
   Web ID in `web_channel_id`.
2. Run the same check with all three pins filled in. Proceed only when the
   result is `ok` and all three returned IDs match the configured pins.

```sh
mirror/gateway/osai-mirror-gateway -check -config /path/to/mirror-config.json
```

Start the gateway by omitting `-check`. For public HTTPS, use a reverse proxy
that accepts the mirror's hostname and preserves it when proxying requests,
including WebSocket upgrades. Route the web app and its fallback routes
through the gateway so the HTML receives its Content Security Policy header.
Keep the gateway listener and its health endpoint internal.

## Test

Run `go test ./...` in `mirror/gateway`. For browser checks, see the
[opt-in fixture suites](testkit/README.md). They run against a local fake
upstream and require no live credentials.

See [LICENSE.txt](../LICENSE.txt) for repository license information.
