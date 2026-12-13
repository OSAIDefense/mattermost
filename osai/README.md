# OSAI Defense sign-in on Mattermost

Stock Mattermost Team Edition is the one identity provider for the OSAI Defense sites: people sign up
and sign in on Mattermost, and the website, the forum & wiki and (optionally) Rocket.Chat sign them in
through Mattermost's built-in OAuth 2.0 provider. One account, one username and display name, and one
sign-in and sign-out across all sites. Public content stays readable without an account.

Nothing here changes Mattermost itself: it all runs as two server plugins on the stock image.

| Path | What |
|---|---|
| `SSO-CONTRACT.md` | The protocol every site implements: links, sign-in/out trip, endpoints, profile sync |
| `plugins/sso/` | `org.osaidefense.sso`: sign-in trip, sign-out everywhere, account page, profile feed, OSAI look |
| `plugins/public-reader/` | `org.osaidefense.public-reader`: read-only public channels for visitors without an account |
| `deploy/` | Reference deployment of the demo provider: Podman install, provisioning, settings, nginx, checks |

## Deploy shared sign-in on osaid.io

[Mattermost at mm.osaid.io](https://mm.osaid.io) owns the account and session.
The [auth Worker](deploy/auth-worker/) at `auth.osaid.io` redirects browser
entry points to Mattermost and keeps the return URL. Deploy the provider
using the [Cloudflare runbook](deploy/mattermost-cloudflare/README.md) and
follow [the shared sign-in contract](SSO-CONTRACT.md#7-shared-authentication-on-osaidio-v3).

1. Configure the SSO plugin with these exact origins: `V2ChatOrigin=https://mm.osaid.io`,
   `V2WWWOrigin=https://osaid.io`, `V2ForumOrigin=https://forum.osaid.io` and
   `V2RocketOrigin=https://chat.osaid.io`. Set `LegacyChatOrigin` explicitly
   to the separate legacy Mattermost origin. Configure the public reader's
   corresponding origins and its `V2AuthOrigin=https://auth.osaid.io`.
2. Keep Mattermost's OAuth service provider enabled. Register separate trusted
   confidential clients for ForumMagnum at `https://forum.osaid.io/auth/osai/callback`
   and Rocket.Chat at `https://chat.osaid.io/_oauth/osai`. Use the
   [registration helper](deploy/provision_v2_oauth.py) to preview callbacks.
   Its Website registration at `https://osaid.io/auth/osai/callback` is for
   the legacy client. The shared Website Worker reads credentialed
   `GET /sso/v2/session` and returns HTTP 410 on that callback.
3. Append the Forum and Rocket client IDs to the existing `ProfileClientIDs`
   allowlist. Those servers use the client credentials privately to redeem
   a browser-session grant and read ended sessions from the profile feed.
   Registration does not update the allowlist. Keep the ID and secret files
   outside Git and supply them only to the corresponding services.
4. Verify guest access, exact return URLs, sign-in and sign-out at the
   configured origins. The shared hint cookie is scoped to `osaid.io`.
   A host under `osaidefense.org` cannot join this deployment by changing
   its client URL alone. A separate shared deployment needs a Mattermost
   host and app origins under the same parent domain.

## Legacy deployment reference

The remaining sections describe the older Zapto deployment and its
redirect trip. Use the osaid.io procedure above for the shared provider.

## How it fits together

- **Roles.** Each provider knows exactly **one origin per role**: forum, website, Rocket.Chat. An origin
  is exact: `https://host` or `https://host:port`, no path.
- **Sign-in trip.** `CHAT/sso/signin` (or a native Mattermost login) sends the browser once through every
  site: forum, then website, then Rocket.Chat if configured, then back to the page the user started on.
  Each site gets its own OAuth code, keeps its own session cookie and throws Mattermost's token away
  (it is a full Mattermost session).
- **Sign-out trip.** `CHAT/sso/signout` (or a native Mattermost log out) revokes the Mattermost session and
  sends the browser through each site's `/auth/osai/logout`.
- **Names.** The Mattermost user id is the key everywhere (never email). Display name = nickname, or the
  username when the nickname is empty. Sites pull changes from the profile feed.
- **Return checks.** Every hop only returns to the configured origins: the Mattermost Site URL and the
  forum, website and Rocket.Chat origins set in the sso plugin. Everything else falls back to the site's `/`.

### One origin per role: replace in coordination, or run an isolated copy

Pointing a role at a new origin moves the sign-in and sign-out trip of **every** user of that provider to
the new site. So connecting a new forum, website or Rocket.Chat to a provider that already has one is
either a **coordinated replacement** agreed with that provider's operator (old and new site owners know
the switch time; rollback is ready), or an **isolated copy**: your own provider (part B) with your own
origins. Never point a role of an existing provider, including the demo, at a new site silently.

## A. Connect a site to an existing provider

### App owner (the site being connected)

1. Implement `SSO-CONTRACT.md` sections 0-5 (your repository's guide covers this for the OSAI website,
   ForumMagnum and Rocket.Chat).
2. Send the provider's operator, over a trusted channel: the role, your exact origin, and your callback:
   - forum or website: `<origin>/auth/osai/callback`, e.g. `https://osai-defenders.zapto.org/auth/osai/callback`
   - Rocket.Chat (native custom OAuth, service name `osai`): `<origin>/_oauth/osai`,
     e.g. `https://osai-defense-rocket.zapto.org/_oauth/osai`
3. Receive the client id and secret out of band (private channel, or a 0600 file on a shared host).
   Never put them in git, issues, pull requests, chat, URLs or command lines.
4. Configure your site:

   | Setting | Value |
   |---|---|
   | `OSAI_SSO_CLIENT_ID`, `OSAI_SSO_CLIENT_SECRET` | from the operator (secret) |
   | `OSAI_CHAT_URL` | the provider's public origin, e.g. `https://osai-defense-chat.zapto.org` |
   | `OSAI_CHAT_BACKEND_URL` | where your server calls the provider: the same public origin, or a loopback address if you run on the provider's machine |
   | `OSAI_FORUM_URL`, `OSAI_WWW_URL` | the provider's forum and website origins |
   | `OSAI_ROCKET_URL` | the Rocket.Chat origin, only once Rocket.Chat is in the trip |
   | `OSAI_ADMIN_MM_ID` | the one Mattermost user id that gets admin on your site; omit if you grant none |

5. Deploy and prove on your own, before the operator routes anyone to you: `/auth/osai/login?return=<your
   page>` completes sign-in, `/auth/osai/logout?return=<your page>` clears your session, and a return to
   any other origin falls back to your `/`.

### Operator (system admin of the Mattermost provider)

1. **Register the app.** System Console > Integrations > Integration Management: *Enable OAuth 2.0
   Service Provider* on. Then Integrations > OAuth 2.0 Applications > Add: a unique name, *Is Trusted* =
   yes (no consent screen; only a system admin can set it), callback URL exactly as sent by the app owner.
   Hand the client id and secret to the app owner out of band. (The REST API `POST /api/v4/oauth/apps`
   does the same.)
2. **Allow the profile feed.** System Console > Plugins > OSAI Defense sign-in: add the client id to
   *OAuth app ids allowed to read profiles* (comma-separated).
3. **Activate**, in this order, only after the app owner's step 5 passed:
   1. every site that comes *before* the new one in the trip accepts the new origin as a return target
      (for Rocket.Chat: forum and website set `OSAI_ROCKET_URL`);
   2. set the role's origin in OSAI Defense sign-in: *Forum origin*, *Website origin* or *Rocket.Chat
      origin*; for Rocket.Chat also *Rocket.Chat origin* in OSAI Defense Public Chat (reader navigation);
   3. test (below). Sites show the four-site navigation (Website, Forum & Wiki, Mattermost, Rocket.Chat)
      in the same change.
4. **Test.** Sign in on Mattermost: the browser passes through every site and lands back where it
   started, signed in everywhere. Native Mattermost log out ends at `/public/` with every site signed out.
   `deploy/smoke_test.py` checks the provider half on the demo deployment.
5. **Roll back** in reverse: clear or restore the role's origin setting first, so nobody is routed to the
   site; then the sites drop the extra return origin; then delete the OAuth app (its tokens stop working).

## B. Run your own provider (reproduces the demo host from a fresh install)

Needs: a Linux host with systemd, Podman 4.4+ (Quadlet), sudo, nginx and a TLS certificate for the chat
host name; DNS for the chat, forum, website (and Rocket.Chat) names. Builds run inside Podman (no local Go).

1. **Service user.** `sudo useradd --system --create-home --home-dir /var/lib/osaichat osaichat`,
   give it a subordinate id range (`sudo usermod --add-subuids 165536-231071 --add-subgids 165536-231071
   osaichat`) and `sudo loginctl enable-linger osaichat`. The admin who builds also needs a subuid range.
2. **Checkout.** A clean checkout of this repository. For your own domain, change the origins in
   `deploy/env/prod.env` (`MM_SERVICESETTINGS_SITEURL`), the `CHAT`/`FORUM`/`WWW`/`ROCKET` constants in
   `deploy/provision.py`, and `server_name` and certificate paths in `deploy/nginx/chat.conf`.
3. **Plugins.** `plugins/sso/build.sh` and `plugins/public-reader/build.sh` run the unit tests and write
   `dist/*.tar.gz` (pass only the current version of each to step 5).
4. **Mattermost.** Copy `deploy/env/mail.example.env` outside the repository, fill in your SMTP account
   (password reset mail only; notifications stay off), `chmod 600`, then
   `OSAI_MAIL_ENV=<that file> deploy/install.sh prod`. This pulls the digest-pinned stock images from
   `deploy/VERSIONS`, generates the database password into `/var/lib/osaichat/secrets/` (0600), and starts
   Postgres and Mattermost on `127.0.0.1:8872` under the service user. Later installs need no mail file.
5. **Provision, before any public traffic.**
   `OSAI_SSO_DIR=<private 0700 dir> OSAI_ADMIN_USERNAME=<admin> OSAI_ADMIN_NICKNAME=<shown name>
   OSAI_ADMIN_EMAIL=<admin email> deploy/provision.py prod <sso.tar.gz> <reader.tar.gz>`
   installs and configures the plugins, creates team `osai`, the admin and an ordinary test account
   (`osai-test`), and trusted OAuth apps for the forum and website. Their credentials land as 0600 env
   files (`forum.env`, `www.env`, `admin.env`, `test-account.env`) in `OSAI_SSO_DIR`, ready to hand over.
   Add `OSAI_WITH_ROCKET=1` for the Rocket.Chat app (`rocket.env`) and, at activation (A.3),
   `OSAI_WITH_ROCKET=1 OSAI_ROCKET_LIVE=1` to put Rocket.Chat into the trip and navigation. This script is
   the demo deployment's own automation: it replaces an app of the same name whose credentials file is
   missing, and refuses one whose callback differs. On a provider you did not set up with it, register
   apps as in part A.
6. **Check.** `OSAI_SSO_DIR=<same dir> deploy/smoke_test.py prod` (add
   `OSAI_ROCKET_URL=<rocket origin>` when Rocket.Chat is in the trip) must pass every check.
7. **Open.** Install `deploy/nginx/chat.conf` (it injects the OSAI stylesheet, sends visitors without a
   session from `/` to the public reader, and maps `/sso/` and `/public/` to the plugins), reload nginx,
   then connect the sites as in part A.

`deploy/install.sh bench` (port 18872, Site URL with `:18443`) and `deploy/seed_bench.py` (synthetic
public, private, archived and direct-message channels) build an isolated test copy next to production.

## Settings that matter

`deploy/env/common.env` holds them all; environment values override and lock the System Console fields.
Highlights: OAuth 2.0 provider on; personal access tokens off; open sign-up without email verification;
display names by nickname (`TEAMMATENAMEDISPLAY=nickname_full_name`, full names and email hidden);
marketplace off; onboarding, tutorial and desktop landing page off; 32 MiB uploads (the reader's limit).

The public reader publishes every open, non-archived channel of team `osai`. Keep internal
discussion in private channels or other teams.
