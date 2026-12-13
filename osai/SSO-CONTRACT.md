# OSAI single sign-on contract (v1)

Origins (one per role; the demo's values shown; setup steps in osai/README.md):
  CHAT=https://osai-defense-chat.zapto.org      Mattermost: the identity provider, the only place to sign up
  FORUM=https://osai-defenders.zapto.org        WWW=https://osai-defense.zapto.org
  ROCKET=https://osai-defense-rocket.zapto.org  (optional fourth site, section 4a)
An origin is exact: scheme https, lowercase host, and the port if not 443 (a bench uses e.g. :18443).
CHAT is Mattermost Team 11.7.16 (stock) with the org.osaidefense.sso plugin. Server-to-server calls go to
CHAT_BACKEND: the public CHAT origin, or a loopback address when the app runs on the same machine.
Identity key everywhere = Mattermost user id (26 chars, immutable). Never key or bind on email.

## 0. Rules for every site
- Anonymous reading never redirects. Sign-in only on an explicit click.
- Return-URL check (each hop, each site): absolute URL whose origin is exactly one of the configured
  origins (CHAT, FORUM, WWW, and ROCKET when it is part of the trip), no userinfo, no control
  chars/backslashes, <= 2048 chars. Otherwise use your own "/".
- All cookies host-only (no Domain attribute), Secure, HttpOnly, SameSite=Lax.
- Never log tokens, codes, secrets or cookies.

## 1. Links every site renders
(CHAT/sso/ is the provider's nginx alias of CHAT/plugins/org.osaidefense.sso/, see deploy/nginx/chat.conf.)
- Sign in:        CHAT/sso/signin?return=<urlencoded current page>
- Create account: CHAT/sso/signup?return=<urlencoded current page>
- Sign out:       CHAT/sso/signout?return=<urlencoded current page>
- Account/profile: CHAT/sso/account   (opens Mattermost profile settings; names change there only)

## 2. Sign-in trip (one top-level trip)
CHAT/sso/signin -> (Mattermost login or signup if no chat session) -> 302
FORUM/auth/osai/login?return=enc(WWW/auth/osai/login?return=enc(<original>)) -> FORUM OAuth -> 302
WWW/auth/osai/login?return=enc(<original>) -> WWW OAuth -> 302 <original>.
Native chat login/signup on CHAT runs the same trip once per chat session (chat plugin triggers it;
skipped in the desktop/mobile apps).

## 3. Endpoints FORUM and WWW implement (server side, confidential client)
GET /auth/osai/login?return=R
  validate R; state=32 random bytes b64url; PKCE verifier (43-128 chars), challenge=S256;
  keep {state, verifier, R} server-side or in an encrypted/signed cookie (host-only, Path=/auth/osai, Max-Age=600);
  302 CHAT/oauth/authorize?response_type=code&client_id=<ID>&redirect_uri=<enc(SITE/auth/osai/callback)>
      &state=<state>&code_challenge=<challenge>&code_challenge_method=S256
  (Trusted client: no consent screen; with a chat session it returns at once.)
GET /auth/osai/callback?code&state
  constant-time state check;
  POST CHAT_BACKEND/oauth/access_token  (application/x-www-form-urlencoded)
      grant_type=authorization_code&code&redirect_uri&client_id&client_secret&code_verifier
  GET  CHAT_BACKEND/api/v4/users/me      Authorization: Bearer <access_token>
  POST CHAT_BACKEND/api/v4/users/logout  Authorization: Bearer <access_token>   (revokes it; then forget both tokens)
  reject if delete_at != 0.
  mm_user_id = id; username = username; display_name = trim(nickname), or username if that is empty (chat hides full names, so it shows the same).
  upsert local user BY mm_user_id; overwrite local username + display name with these.
  admin iff mm_user_id == OSAI_ADMIN_MM_ID (env). No other admin path via SSO.
  set your own session cookie; 302 R. On any error: 302 R signed-out (no loop), log reason without secrets.
GET /auth/osai/logout?return=R
  clear your session; 302 R (validated).

## 4. Sign-out trip
CHAT/sso/signout?return=R -> revoke chat session + clear chat cookies -> 302
FORUM/auth/osai/logout?return=enc(WWW/auth/osai/logout?return=enc(R)) -> WWW -> R.
Native chat "Log out" runs the same trip (chat plugin).

## 4a. Rocket.Chat (fourth site, off until ready)
While the chat plugin setting RocketOrigin is empty, sections 2 and 4 are exactly as written.
Once it is set (https://osai-defense-rocket.zapto.org), ROCKET is a valid return target and the
last hop of both trips: ... -> WWW/auth/osai/<step>?return=enc(ROCKET/auth/osai/<step>?return=enc(R)) -> R.
ROCKET must then serve /auth/osai/login and /auth/osai/logout as in section 3, and must not keep the
Mattermost access token (it is a full chat session): revoke it right after /users/me.
Set RocketOrigin only together with OSAI_ROCKET_URL on the forum and website, and the
"Mattermost" + "Rocket.Chat" nav labels on every site, in one coordinated change.
Trusted client: OSAI_WITH_ROCKET=1 osai/deploy/provision.py ... (callback ROCKET/_oauth/osai, rocket.env).
Switch on: OSAI_WITH_ROCKET=1 OSAI_ROCKET_LIVE=1 osai/deploy/provision.py ... sets RocketOrigin on the
sign-in plugin (trip + account-page nav, reached from chat's main menu) and the public reader (nav).

## 5. Profile sync (pull, every 60 s, plus on every login)
GET CHAT_BACKEND/plugins/org.osaidefense.sso/api/v1/profiles?since=<cursor>   (cursor 0 the first time)
  Authorization: Basic base64(client_id:client_secret)
  200 {"cursor": <int ms>, "users": [{"mm_user_id","username","display_name","active": bool}]}
Apply to users you already know (by mm_user_id); inactive -> end their local sessions; store cursor.

## 6. Credentials and settings per site
Secrets: OSAI_SSO_CLIENT_ID, OSAI_SSO_CLIENT_SECRET (from the provider's operator, out of band only:
a private channel or a 0600 file on a shared host; never in git, issues, chat, URLs or command lines).
Settings: OSAI_CHAT_URL (CHAT), OSAI_CHAT_BACKEND_URL (CHAT_BACKEND), OSAI_FORUM_URL, OSAI_WWW_URL,
OSAI_ROCKET_URL (only once Rocket.Chat is in the trip), OSAI_ADMIN_MM_ID (the one Mattermost user id that
gets admin on the site; omit if the site grants no admin through sign-in).

## 7. Shared authentication on osaid.io (v3)

Sections 0-6 describe the retired legacy hosts. On osaid.io there is no trip:
each site signs itself in only when the browser is on it.

Origins: MM=https://mm.osaid.io (the only provider, the only sign-up),
FORUM=https://forum.osaid.io, WWW=https://osaid.io, ROCKET=https://chat.osaid.io;
the plugin's `V2*Origin` settings, which must all share MM's parent domain.

Links every site renders: `https://auth.osaid.io/sso/{signin,signup,signout,account}?return=<exact URL>`
(auth.osaid.io 302s to `MM/sso/v2/<action>`, query kept). Return check as in section 0 on
the four origins; returns into the form itself fall back to `MM/`.

- Sign in / create account: one form, served by the MM edge Worker at `MM/sso/v2/signin`
  and `/signup` (toggle in place). It posts to Mattermost's own `/api/v4/users/login` and
  `/api/v4/users`, then opens `MM/sso/v2/signin?return=R`, which (with a session) 302s to R.
  The edge takes that step with the login itself: the form's login sends R (encoded) in
  `X-OSAI-Return`; on success the response also carries that step's hint cookie and its
  checked R in `X-OSAI-Continue`, which the form opens (else it opens the step as before).
  Mattermost's own `/login` and `/signup_user_complete` lead to the same form, keeping
  `redirect_to`. MFA is asked when Mattermost requires it; password recovery stays stock.
- Sign out: `MM/sso/v2/signout?return=R` and Mattermost's native "Log out" (the edge sends
  `POST /api/v4/users/logout` to the plugin) record the ended browser session, revoke it,
  clear Mattermost's cookies and the hint, then 302 R / answer `{"status":"OK"}`.
- Hint `osai_s`: random value, `Domain=<parent>`, Secure, Lax, readable by pages; set while
  this browser has a Mattermost session, cleared when the plugin sees none. It authorizes
  nothing. Sites use a new or missing value only as the cue to ask Mattermost, once per value.
- Status: `GET MM/sso/v2/session`, credentialed CORS for the exact site origins, `Vary: Origin`,
  `no-store`: `{"signed_in":true,"mm_user_id","username","display_name"}` or `{"signed_in":false}`.
- Silent sign-in: `MM/oauth/authorize?<standard params>&prompt=none` (or `MM/sso/v2/authorize`).
  With a session: 302 to the standard endpoint without `prompt` (trusted client, code at once);
  on `MM/oauth/authorize` the edge takes that one hop itself, so the browser gets the code 302.
  Without: 302 `<redirect_uri>?error=login_required&state=<state>`, never a page. The
  `redirect_uri` must be one of the client's registered callbacks on a shared origin, else 400.
  A click-started sign-in is `auth.osaid.io/sso/signin?return=<SITE/auth/osai/login?return=R>`:
  after the form, the site's login starts a fresh state and uses the silent form.
- Grant: when a silent authorization passes, Mattermost keeps (client, state) -> grant for
  600 s. `GET MM/plugins/org.osaidefense.sso/api/v1/grant?state=<state>` (Basic client id and
  secret, client in `ProfileClientIDs`) answers `{"grant","mm_user_id","expires_at"}` once; 404
  when unknown, expired, or its Mattermost session has ended. Grant: 22 characters base64url.
  `expires_at`: unix ms when that Mattermost session expires, as of this call. Mattermost may
  later extend it with activity, never shorten it except by ending it (reported below), so a site
  session capped at it never outlasts the browser's Mattermost session.
- Profile feed (section 5) adds `"ended_sessions":[{"grant","mm_user_id","at"}]`, always an
  array, entries kept 30 days: browser sessions ended by shared or native sign-out (recorded
  before the revocation), and, checked at each feed call, every handed-out grant whose session
  has since ended any other way (expiry, administrator revoke, password change; `at` = when
  the feed noticed). The feed answers 503 rather than guess when Mattermost cannot read sessions.
  Sites end exactly the local sessions holding that grant; `active:false` ends all of a user's
  sessions.

### Releases and rollback (current v3)

- Release Website and Forum changes together inside a Mattermost release
  pause; Mattermost itself follows the guarded rollback runbook in
  `osai/deploy/mattermost-cloudflare/README.md` (pause until `stopped`,
  provider stopped, two zero-session counts, operator clearance; the guard
  is never removed).
- Forum keeps its grant verifier and public reads through every release and
  rollback. No rollback restores legacy token validation.
- No rollback revokes or deletes an OAuth registration or allowlist entry
  automatically; any such change is a separate, explicitly authorized step.

### Private client registration and release sequence (legacy provisioning reference only)

The rest of this subsection records how the v2 clients were first
provisioned, including its legacy rollback. It is a reference, not the
current release or rollback procedure; see the subsection above.

- Build the SSO and public reader plugins at the reviewed clean main commit.
  Deploy the auth front door from `osai/deploy/auth-worker` only after private
  browser readiness. Its only backend operation is a fixed browser redirect;
  it needs no credential bindings.
- Run `python3 osai/deploy/provision_v2_oauth.py` to print the three exact
  callback URLs without contacting Mattermost. With authorized provider
  access, use `--apply --operator-json <restricted-file> --output-dir
  <restricted-directory>`. The protected JSON contains `login_id`,
  `password`, and `expected_admin_mm_id` from the existing provider operator
  and current Forum admin configuration. The helper registers the new apps
  only, then emits separate 0600 JSON maps. Run one operator process against
  the dedicated output directory. Review before retry if an app was created
  but its file could not be saved; the helper refuses silent replacement.
- For the forum-first phase, run
  `python3 osai/deploy/provision_v2_oauth.py --incumbent --client forum`
  to preview the existing Zapto provider and the sole callback
  `https://forum.osaid.io/auth/osai/callback`. After authorization, add the
  same apply flags and use the restricted `forum-oauth.json` for direct
  Forum OAuth. This creates the same `OSAI v2 Forum` app the canonical
  provisioner expects. When the same provider database moves to the canonical
  host, retain its app row and credential file for that provisioner to
  verify. Leave existing registrations and provider settings in place.
  Append the new client ID to `ProfileClientIDs` only after reading the
  incumbent settings and confirming existing entries are preserved. For a
  forum-first rollback, disable the new Forum OAuth entry point first, then
  remove only its added allowlist entry and revoke only its dedicated client
  if authorized.
- For a separate Website phase, preview with
  `python3 osai/deploy/provision_v2_oauth.py --incumbent --client www`.
  After authorization, the same apply flags provision only `OSAI v2 Website`
  with `https://osaid.io/auth/osai/callback` and save `www-oauth.json`.
  Keep its registration and credential map for canonical reuse. Preserve the
  incumbent Website registration and its callback. The incumbent mode
  requires an explicit Forum or Website selection.
- Hand the Forum, Website, and Rocket JSON files to their owners through a
  private pipe. Use Worker config for public origins. Append only dedicated
  client IDs required by profile readers to the existing comma-separated
  `ProfileClientIDs` list, preserving existing IDs and plugin settings.
  Registration leaves this list unchanged.
- Verify the signed-in account page and anonymous reader on both hosts.
  After the new auth front door is ready and all v2 hops have passed,
  configure the public reader's `V2ChatOrigin`, `V2AuthOrigin`, `V2WWWOrigin`,
  `V2ForumOrigin`, and `V2RocketOrigin` for the canonical sites; the old
  host keeps the original navigation. The script-free reader can include
  the request path and query in a sign-in link; URL fragments stay in the
  browser until a client starts an explicit continuation.
- For rollback, close the hosted auth front door, clear only the v2 plugin
  and reader origin settings, and route through the known-good legacy
  endpoints. Revoke the three new registrations and remove their allowlist
  entries only if separately authorized. Preserve the old clients, immutable
  admin mapping, store, and accounts. Existing v1 Rocket behavior can be
  restored only if the legacy Rocket app callback origin is restored too.
