# Optional legacy Mattermost edge

`chat-cloudflare.conf` replaces `chat.conf` for the legacy HTTPS vhost only.
Keep the existing legacy certificate, HTTP redirect and shared
`$connection_upgrade` map. Confirm the system CA bundle path and test nginx
configuration before a graceful reload. The upstream must be the approved
`mm.osaid.io` Worker ingress.

Requests keep their original path, query, method, body, Cookie and Origin.
The upstream HTTP Host and TLS name are canonical. Responses retain
Location and Set-Cookie as sent. Relative Location and host-only cookies
work on the legacy URL. Canonical absolute links stay canonical. The
upstream does not see the original HTTP host, so flows that select
behavior by host require separate compatibility validation before use.

Under maintenance, replace only this vhost's location with a 503 response
and `Retry-After` header. Verify both public entry points are closed to
writes before authority changes. Save and syntax-check the prior vhost.
Before the new backend accepts writes, restore that exact vhost and reload
gracefully to roll back. After the new backend accepts writes, keep
maintenance enabled until DB and file changes are reconciled. The proxy
has one upstream and no fallback to the old application.

For cutover, first hold canonical ingress closed and put legacy ingress
in maintenance. Drain pre-existing WebSockets and stop the incumbent
writers before the final capture. Keep both entry points closed during
restore and private acceptance. Switch the legacy vhost only after its
canonical upstream can serve traffic and the owner has approved
admission. A failure before new writes allows restoring the previous
vhost and restarting the incumbent; afterward keep writes stopped on
both sides until reconciliation completes.
