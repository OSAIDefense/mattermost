#!/usr/bin/env python3
"""Bench only: synthetic channels for checking the public reader:

    OSAI_SSO_DIR=<bench dir used by provision.py> osai/deploy/seed_bench.py

Creates (once) reader-test-public (posts, a thread, an image, a PDF), reader-test-private,
reader-test-archived and a direct message, as the bench admin. Prints ids and URLs only.
"""
import base64, json, os, secrets, sys, urllib.error, urllib.request

B = "http://127.0.0.1:18872"
CHAT = "https://osai-defense-chat.zapto.org:18443"
ENVDIR = os.environ["OSAI_SSO_DIR"]


def env(name):
    with open(f"{ENVDIR}/{name}") as f:
        return dict(l.rstrip("\n").split("=", 1) for l in f if "=" in l)


def call(method, path, body=None, token=None, raw=None, ctype="application/json"):
    data = raw if raw is not None else (json.dumps(body).encode() if body is not None else None)
    req = urllib.request.Request(B + path, data=data, method=method, headers={"Content-Type": ctype, "X-Requested-With": "XMLHttpRequest"})
    if token:
        req.add_header("Authorization", "Bearer " + token)
    try:
        with urllib.request.urlopen(req) as r:
            return r.status, r.headers, json.loads(r.read() or b"null")
    except urllib.error.HTTPError as e:
        return e.code, e.headers, json.loads(e.read() or b"null")


A, T = env("admin.env"), env("test-account.env")
s, h, _ = call("POST", "/api/v4/users/login", {"login_id": A["OSAI_USERNAME"], "password": A["OSAI_PASSWORD"]})
assert s == 200, s
tok = h["Token"]
s, _, team = call("GET", "/api/v4/teams/name/osai", token=tok)
assert s == 200, s


def channel(name, ctype):
    s, _, ch = call("GET", f"/api/v4/teams/{team['id']}/channels/name/{name}?include_deleted=true", token=tok)
    if s == 200:
        return ch, False
    s, _, ch = call("POST", "/api/v4/channels", {"team_id": team["id"], "name": name, "display_name": name.replace("-", " ").title(), "type": ctype}, token=tok)
    assert s == 201, (name, s, ch)
    return ch, True


def post(ch, msg, root="", files=None):
    s, _, p = call("POST", "/api/v4/posts", {"channel_id": ch["id"], "message": msg, "root_id": root, "file_ids": files or []}, token=tok)
    assert s == 201, s
    return p


def upload(ch, name, ctype, data):
    boundary = secrets.token_hex(12)
    body = (f"--{boundary}\r\nContent-Disposition: form-data; name=\"channel_id\"\r\n\r\n{ch['id']}\r\n"
            f"--{boundary}\r\nContent-Disposition: form-data; name=\"files\"; filename=\"{name}\"\r\nContent-Type: {ctype}\r\n\r\n").encode() + data + f"\r\n--{boundary}--\r\n".encode()
    s, _, r = call("POST", "/api/v4/files", raw=body, token=tok, ctype=f"multipart/form-data; boundary={boundary}")
    assert s == 201, s
    return r["file_infos"][0]["id"]


here = os.path.dirname(os.path.abspath(__file__))
pub, new = channel("reader-test-public", "O")
if new:
    root = post(pub, "Public reader test: **markdown**, a [link](https://osai-defense.zapto.org/) and `code`.")
    post(pub, "A reply in the thread.", root=root["id"])
    with open(os.path.join(here, "brand.png"), "rb") as f:
        img = upload(pub, "osai-logo.png", "image/png", f.read())
    pdf = b"%PDF-1.1\n1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj 2 0 obj<</Type/Pages/Kids[3 0 R]/Count 1>>endobj 3 0 obj<</Type/Page/Parent 2 0 R/MediaBox[0 0 200 100]>>endobj\ntrailer<</Root 1 0 R>>\n%%EOF\n"
    post(pub, "An image and a PDF.", files=[img, upload(pub, "note.pdf", "application/pdf", pdf)])
priv, new = channel("reader-test-private", "P")
if new:
    post(priv, "PRIVATE-CANARY: this must never appear on the public reader.")
arch, new = channel("reader-test-archived", "O")
if new:
    post(arch, "ARCHIVED-CANARY: posted before archiving.")
    call("DELETE", f"/api/v4/channels/{arch['id']}", token=tok)
s, _, dm = call("POST", "/api/v4/channels/direct", [A["OSAI_MM_USER_ID"], T["OSAI_MM_USER_ID"]], token=tok)
assert s in (200, 201), s
s, _, posts = call("GET", f"/api/v4/channels/{dm['id']}/posts?per_page=1", token=tok)
if not posts["order"]:
    post(dm, "DM-CANARY: direct message, never public.")
call("POST", "/api/v4/users/logout", {}, token=tok)
for label, ch in (("public", pub), ("private", priv), ("archived", arch), ("dm", dm)):
    print(f"{label}: {ch['id']} {CHAT}/osai/channels/{ch.get('name')}")
print(f"reader: {CHAT}/public/")
