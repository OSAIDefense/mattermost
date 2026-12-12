#!/usr/bin/env python3
"""Server-side check of the chat half of the sign-in contract, against a stack set up by provision.py:

    OSAI_SSO_DIR=<same dir as provision.py> [OSAI_ROCKET_URL=<rocket origin>] osai/deploy/smoke_test.py bench|prod

Uses the ordinary test account and the forum client; prints no secrets. Leaves the test
account's nickname as it found it.
"""
import base64, hashlib, json, os, secrets, sys, urllib.error, urllib.parse, urllib.request

ENV = sys.argv[1]
OUT = os.environ["OSAI_SSO_DIR"]


def env(path):
    with open(path) as f:
        return dict(l.rstrip("\n").split("=", 1) for l in f if "=" in l)


T, F = env(f"{OUT}/test-account.env"), env(f"{OUT}/forum.env")
B, CHAT, FORUM, WWW = F["OSAI_CHAT_BACKEND_URL"], F["OSAI_CHAT_URL"], F["OSAI_FORUM_URL"], F["OSAI_WWW_URL"]
P = "/plugins/org.osaidefense.sso"
# Set OSAI_ROCKET_URL when Rocket.Chat is switched on (OSAI_ROCKET_LIVE=1 at provisioning).
HOPS = [FORUM, WWW] + ([os.environ["OSAI_ROCKET_URL"]] if os.environ.get("OSAI_ROCKET_URL") else [])


def trip(step, ret):
    for origin in reversed(HOPS):
        ret = origin + f"/auth/osai/{step}?return=" + urllib.parse.quote(ret, safe="")
    return ret


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *a, **k):
        return None


opener = urllib.request.build_opener(NoRedirect)


def call(method, path, body=None, headers=None, form=False):
    data = None
    if body is not None:
        data = urllib.parse.urlencode(body).encode() if form else json.dumps(body).encode()
    req = urllib.request.Request(B + path, data=data, method=method, headers=headers or {})
    if body is not None:
        req.add_header("Content-Type", "application/x-www-form-urlencoded" if form else "application/json")
    try:
        r = opener.open(req)
    except urllib.error.HTTPError as e:
        r = e
    raw = r.read()
    try:
        payload = json.loads(raw) if raw else None
    except ValueError:
        payload = raw.decode(errors="replace")
    return r.status if hasattr(r, "status") else r.code, r.headers, payload


ok = True


def check(name, cond):
    global ok
    ok &= bool(cond)
    print(("PASS " if cond else "FAIL ") + name)


# Browser-like chat session for the test account.
s, h, me = call("POST", "/api/v4/users/login", {"login_id": T["OSAI_USERNAME"], "password": T["OSAI_PASSWORD"]},
                headers={"X-Requested-With": "XMLHttpRequest"})  # makes Mattermost set browser cookies
check("test account logs in", s == 200)
tok = h["Token"]
csrf = [c.split("=", 1)[1].split(";")[0] for c in h.get_all("Set-Cookie") if c.startswith("MMCSRF=")][0]
cookie = {"Cookie": f"MMAUTHTOKEN={tok}; MMUSERID={me['id']}; MMCSRF={csrf}"}
xhr = dict(cookie, **{"X-Requested-With": "XMLHttpRequest"})

# OAuth authorization-code flow exactly as the forum does it.
verifier = secrets.token_urlsafe(48)
challenge = base64.urlsafe_b64encode(hashlib.sha256(verifier.encode()).digest()).rstrip(b"=").decode()
state = secrets.token_urlsafe(32)
cb = FORUM + "/auth/osai/callback"
q = urllib.parse.urlencode({"response_type": "code", "client_id": F["OSAI_SSO_CLIENT_ID"], "redirect_uri": cb,
                            "state": state, "code_challenge": challenge, "code_challenge_method": "S256"})
s, h, _ = call("GET", "/oauth/authorize?" + q, headers=cookie)
loc = h.get("Location", "")
check("trusted client: authorize redirects straight to callback (no consent)", s == 302 and loc.startswith(cb + "?"))
params = urllib.parse.parse_qs(urllib.parse.urlparse(loc).query)
check("state echoed", params.get("state") == [state])
s, _, t = call("POST", "/oauth/access_token", {"grant_type": "authorization_code", "code": params["code"][0],
               "redirect_uri": cb, "client_id": F["OSAI_SSO_CLIENT_ID"], "client_secret": F["OSAI_SSO_CLIENT_SECRET"],
               "code_verifier": verifier}, form=True)
check("code exchanged with PKCE + secret", s == 200 and t.get("access_token"))
bearer = {"Authorization": "Bearer " + t["access_token"]}
s, _, u = call("GET", "/api/v4/users/me", headers=bearer)
check("/users/me gives the test account", s == 200 and u["id"] == T["OSAI_MM_USER_ID"] and u["username"] == T["OSAI_USERNAME"])
s, _, _ = call("POST", "/api/v4/users/logout", {}, headers=bearer)
check("client revokes its token", s == 200)
s, _, _ = call("GET", "/api/v4/users/me", headers=bearer)
check("revoked token is dead", s == 401)
s, _, _ = call("GET", "/api/v4/users/me", headers=xhr)
check("browser chat session survives the client's revoke", s == 200)
s, h, _ = call("GET", "/oauth/authorize?" + q.replace(urllib.parse.quote(cb, safe=""), urllib.parse.quote("https://evil.example/cb", safe="")), headers=cookie)
check("foreign redirect_uri refused", s >= 400 or not h.get("Location", "").startswith("https://evil.example"))

# Plugin: sign-in trip start, return-URL checks.
deep = FORUM + "/posts/abc?x=1"
s, h, _ = call("GET", P + "/signin?return=" + urllib.parse.quote(deep, safe=""), headers=cookie)
check("signed-in signin goes CHAT -> FORUM -> WWW [-> ROCKET] -> deep link", s == 302 and h["Location"] == trip("login", deep))
s, h, _ = call("GET", P + "/signin?return=" + urllib.parse.quote("https://evil.example/", safe=""), headers=cookie)
check("foreign return falls back to chat home", s == 302 and h["Location"] == trip("login", CHAT + "/"))
s, h, _ = call("GET", P + "/signin?return=" + urllib.parse.quote(deep, safe=""))
check("signed-out signin shows native login and remembers return",
      s == 302 and h["Location"] == CHAT + "/login" and any(c.startswith("osai_return=") and "HttpOnly" in c and "Secure" in c for c in h.get_all("Set-Cookie")))
s, _, st = call("GET", P + "/api/v1/status", headers=cookie)
check("session marked as chained after signin", s == 200 and st == {"chain": False})

# Profile sync and nickname edit.
auth = {"Authorization": "Basic " + base64.b64encode(f"{F['OSAI_SSO_CLIENT_ID']}:{F['OSAI_SSO_CLIENT_SECRET']}".encode()).decode()}
s, _, pr = call("GET", P + "/api/v1/profiles?since=0", headers=auth)
mine = [x for x in (pr or {}).get("users", []) if x["mm_user_id"] == T["OSAI_MM_USER_ID"]]
check("profiles lists the test account", s == 200 and mine and mine[0]["active"])
s, _, _ = call("GET", P + "/api/v1/profiles?since=0",
               headers={"Authorization": "Basic " + base64.b64encode(f"{F['OSAI_SSO_CLIENT_ID']}:wrong".encode()).decode()})
check("profiles refuses a wrong secret", s == 401)
old = mine[0]["display_name"] if mine else ""
nick = "Smoke " + secrets.token_hex(3)
s, _, r = call("POST", P + "/api/v1/nickname", {"nickname": nick}, headers=dict(xhr, **{"X-CSRF-Token": csrf}))
check("nickname edit via account API", s == 200 and r == {"display_name": nick})
s, _, _ = call("POST", P + "/api/v1/nickname", {"nickname": "x"}, headers=cookie)
check("nickname edit without CSRF header is refused", s == 401)
s, _, pr2 = call("GET", P + f"/api/v1/profiles?since={pr['cursor']}", headers=auth)
check("profile change appears after the cursor", any(x["display_name"] == nick for x in pr2["users"]))
call("POST", P + "/api/v1/nickname", {"nickname": "" if old == T["OSAI_USERNAME"] else old}, headers=dict(xhr, **{"X-CSRF-Token": csrf}))

# Sign-out trip.
s, h, _ = call("GET", P + "/signout?return=" + urllib.parse.quote(WWW + "/", safe=""), headers=cookie)
check("signout goes CHAT -> FORUM -> WWW [-> ROCKET] -> return", s == 302 and h["Location"] == trip("logout", WWW + "/"))
s, _, _ = call("GET", "/api/v4/users/me", headers=xhr)
check("chat session revoked by signout", s == 401)
s, h, css = call("GET", P + "/theme.css")
check("theme.css served publicly", s == 200 and "osai-navy-900" in css)
sys.exit(0 if ok else 1)
