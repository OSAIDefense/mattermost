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
