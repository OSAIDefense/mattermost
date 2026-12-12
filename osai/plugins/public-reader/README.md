# OSAI Defense public chat reader

The server-only plugin serves the same read-only HTML to anonymous and signed-in visitors. Configure `TeamName` as `osai` and forward `/public/` to `/plugins/org.osaidefense.public-reader/` on Mattermost, preserving the suffix and query. The sign-in link returns to the current reader path.

The configured team is the publication boundary. Every open channel in that open team is published, including new channels as they are created. Keep internal discussions in private channels or separate teams. Archived, group-constrained, policy-controlled and shared channels are excluded. The renderer exposes ordinary current messages, thread replies, nicknames with username fallback, and validated attachments.

Set Mattermost's maximum upload size to 32 MiB to match the reader's download limit. The plugin checks post ownership and channel eligibility again after reading each attachment. Keep Mattermost's public-link feature disabled.

Run `./build.sh` to test and package the plugin. `OSAI_READER_LOCAL_GO=1 ./build.sh` uses local Go 1.26.10. Install the resulting `dist/org.osaidefense.public-reader-<version>.tar.gz` using Mattermost's plugin management.
