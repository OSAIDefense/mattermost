# Incumbent Mattermost maintenance and retirement

These are alternate replacements for the exact active
`/etc/nginx/conf.d/nginx-chat.conf` HTTPS vhost. Stage one at a time.
The `.example` files must remain outside active nginx includes. Keep HTTP,
ACME, the incumbent TLS certificate and every other vhost in place.

Before owner-approved maintenance, verify the active file identity and SHA-256,
and back it up byte-for-byte outside active includes in a root-only directory.
Confirm the incumbent app and database units and the app's persistent user
unit directory. Stage `chat-maintenance.conf.example` as root:root 0644 in a
hidden sibling of the active file, atomically rename it over the active file,
run `nginx -t`, and gracefully reload. If validation or reload fails, restore
the verified original atomically and validate before reloading. Confirm HTTPS
503 and Retry-After on the legacy endpoint.

Drain existing connections and mask and stop only the incumbent writer using
`systemctl --user mask --now osaichat-prod-app.service` in the `osaichat` user
manager. Require the persistent unit symlink to `/dev/null`, app inactive and
writer sessions gone. Keep the database and data volumes available for the
authorized capture. Admit the canonical target only after verified restore,
private acceptance and owner approval.

Once retirement is approved, stage and activate
`chat-retired.conf.example` using the same single-file procedure. Confirm the
legacy endpoint gives 410 without Retry-After or an HTTP redirect.

Before target writes, rollback can stop the target, restore the verified
incumbent vhost, validate and reload, then unmask and start the original app
and check its baseline. After target writes, keep both sides closed until
reverse reconciliation is authorized and verified. Keep the original Quadlet
and data intact.
