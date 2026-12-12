#!/usr/bin/env python3
"""Provision the OSAI demo chat stack (idempotent), after install.sh, before public traffic is routed.
This is the demo deployment's own automation (osai-defense*.zapto.org origins, local containers),
not a generic operator command: other providers register apps as described in osai/README.md.

    OSAI_SSO_DIR=<private dir> OSAI_ADMIN_USERNAME=<name> OSAI_ADMIN_NICKNAME=<shown name> \
    OSAI_ADMIN_EMAIL=<address> osai/deploy/provision.py bench|prod sso.tar.gz reader.tar.gz
    (add OSAI_WITH_ROCKET=1 for the Rocket.Chat client, OSAI_ROCKET_LIVE=1 to put it in the trip and nav)

Does: plugins installed + enabled + configured; team "osai"; the admin (system admin);
ordinary test account "osai-test"; trusted OAuth clients for forum and website [and Rocket.Chat];
private 0600 env files in OSAI_SSO_DIR. Never prints a secret.
"""
import json, os, secrets, subprocess, sys, urllib.error, urllib.request

ENV = sys.argv[1]
PLUGINS = [os.path.abspath(p) for p in sys.argv[2:]]
assert ENV in ("bench", "prod") and PLUGINS, __doc__
PORT = {"bench": 18872, "prod": 8872}[ENV]
SUFFIX = {"bench": ":18443", "prod": ""}[ENV]
CHAT = "https://osai-defense-chat.zapto.org" + SUFFIX
FORUM = "https://osai-defenders.zapto.org" + SUFFIX
WWW = "https://osai-defense.zapto.org" + SUFFIX
BACKEND = f"http://127.0.0.1:{PORT}"
# Rocket.Chat client only when asked: OSAI_WITH_ROCKET=1 osai/deploy/provision.py ...
ROCKET = "https://osai-defense-rocket.zapto.org" + SUFFIX if os.environ.get("OSAI_WITH_ROCKET") == "1" else None
HERE = os.path.dirname(os.path.abspath(__file__))
OUT = os.environ["OSAI_SSO_DIR"]
ADMIN = [os.environ[k] for k in ("OSAI_ADMIN_USERNAME", "OSAI_ADMIN_NICKNAME", "OSAI_ADMIN_EMAIL")]
CONTAINER = f"osaichat-{ENV}-app"
UID = subprocess.check_output(["id", "-u", "osaichat"], text=True).strip()
os.chdir("/")


def podman(*args, **kw):
    r = subprocess.run(["sudo", "-u", "osaichat", f"XDG_RUNTIME_DIR=/run/user/{UID}", "podman", *args],
                       text=True, capture_output=True, **kw)
    if r.returncode:
        sys.exit(f"podman {args[:4]} failed: {r.stderr.strip()[-500:]}")
    return r.stdout


def plugin_config(plugins):
    patch = json.dumps({"PluginSettings": {"Plugins": plugins}})
    staged = "/var/lib/osaichat/osai-patch.json"  # the image has no shell, so stage on the host
    subprocess.run(["sudo", "install", "-o", "osaichat", "-m", "0644", "/dev/stdin", staged], input=patch, text=True, check=True)
    podman("cp", staged, f"{CONTAINER}:/tmp/osai-patch.json")
    mmctl("config", "patch", "/tmp/osai-patch.json")


def mmctl(*args):
    return podman("exec", CONTAINER, "mmctl", "--local", "--json", *args)


def api(method, path, body=None, token=None):
    req = urllib.request.Request(BACKEND + path, method=method,
                                 data=None if body is None else json.dumps(body).encode(),
                                 headers={"Content-Type": "application/json", "X-Requested-With": "XMLHttpRequest"})
    if token:
        req.add_header("Authorization", "Bearer " + token)
    try:
        with urllib.request.urlopen(req) as r:
            return r.status, r.headers, json.loads(r.read() or b"null")
    except urllib.error.HTTPError as e:
        return e.code, e.headers, json.loads(e.read() or b"null")


def read_env(path):
    try:
        with open(path) as f:
            return dict(l.rstrip("\n").split("=", 1) for l in f if "=" in l)
    except FileNotFoundError:
        return {}


def write_env(path, values):
    os.makedirs(os.path.dirname(path), mode=0o700, exist_ok=True)
    fd = os.open(path + ".tmp", os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    with os.fdopen(fd, "w") as f:
        f.writelines(f"{k}={v}\n" for k, v in values.items())
    os.replace(path + ".tmp", path)


def ensure_user(username, nickname, email, cred_file, system_admin):
    """Create via the public signup API (password never on a command line); keep creds in a 0600 file."""
    creds = read_env(cred_file)
    found = [u for u in json.loads(mmctl("user", "list", "--all") or "null") or [] if u.get("username") == username]
    if not found:
        password = secrets.token_urlsafe(18) + "aA1!"
        status, _, user = api("POST", "/api/v4/users", {"username": username, "email": email,
                                                         "password": password, "nickname": nickname})
        assert status == 201, f"create {username}: HTTP {status} {user and user.get('id')}"
        creds = {"OSAI_USERNAME": username, "OSAI_PASSWORD": password, "OSAI_MM_USER_ID": user["id"]}
        write_env(cred_file, creds)
        uid = user["id"]
    else:
        uid = found[0]["id"]
        assert creds.get("OSAI_MM_USER_ID") == uid, f"{username} exists but {cred_file} does not match it"
    if system_admin:
        mmctl("roles", "system-admin", username)
    mmctl("team", "users", "add", "osai", username)
    return uid, creds


def login(creds):
    status, headers, _ = api("POST", "/api/v4/users/login",
                             {"login_id": creds["OSAI_USERNAME"], "password": creds["OSAI_PASSWORD"]})
    assert status == 200, f"admin login HTTP {status}"
    return headers["Token"]


def upload_brand_image(token):
    with open(os.path.join(HERE, "brand.png"), "rb") as f:
        png = f.read()
    boundary = secrets.token_hex(16)
    body = (f"--{boundary}\r\nContent-Disposition: form-data; name=\"image\"; filename=\"brand.png\"\r\n"
            f"Content-Type: image/png\r\n\r\n").encode() + png + f"\r\n--{boundary}--\r\n".encode()
    req = urllib.request.Request(BACKEND + "/api/v4/brand/image", data=body, method="POST", headers={
        "Content-Type": f"multipart/form-data; boundary={boundary}", "Authorization": "Bearer " + token,
        "X-Requested-With": "XMLHttpRequest"})
    with urllib.request.urlopen(req) as r:
        assert r.status in (200, 201), f"brand image HTTP {r.status}"


def ensure_client(token, name, origin, env_file, admin_id, callback="/auth/osai/callback"):
    have = read_env(env_file)
    status, _, apps = api("GET", "/api/v4/oauth/apps?per_page=200", token=token)
    assert status == 200, f"list oauth apps HTTP {status}"
    app = next((a for a in apps if a["name"] == name), None)
    if app is None or have.get("OSAI_SSO_CLIENT_ID") != app["id"]:
        if app is not None:  # secret lost: replace the app rather than guess
            api("DELETE", f"/api/v4/oauth/apps/{app['id']}", token=token)
        status, _, app = api("POST", "/api/v4/oauth/apps", {
            "name": name, "description": f"{name} sign-in", "homepage": origin + "/",
            "callback_urls": [origin + callback], "is_trusted": True}, token=token)
        assert status == 201 and app.get("is_trusted"), f"create {name} HTTP {status}"
        have = {"OSAI_SSO_CLIENT_ID": app["id"], "OSAI_SSO_CLIENT_SECRET": app["client_secret"]}
    assert app["callback_urls"] == [origin + callback], f"{name}: callback differs; fix it in the System Console first"
    have.update({"OSAI_ADMIN_MM_ID": admin_id, "OSAI_CHAT_URL": CHAT, "OSAI_CHAT_BACKEND_URL": BACKEND,
                 "OSAI_FORUM_URL": FORUM, "OSAI_WWW_URL": WWW})
    write_env(env_file, have)
    return have["OSAI_SSO_CLIENT_ID"]


def main():
    for tarball in PLUGINS:
        dest = "/tmp/" + os.path.basename(tarball)
        subprocess.run(["sudo", "install", "-o", "osaichat", "-m", "0644", tarball, f"/var/lib/osaichat/{os.path.basename(tarball)}"], check=True)
        podman("cp", f"/var/lib/osaichat/{os.path.basename(tarball)}", f"{CONTAINER}:{dest}")
        mmctl("plugin", "add", dest, "--force")
        plugin_id = os.path.basename(tarball).rsplit("-", 1)[0]
        mmctl("plugin", "enable", plugin_id)
        print("plugin enabled:", plugin_id)

    teams = json.loads(mmctl("team", "list") or "null") or []
    if not any(t.get("name") == "osai" for t in teams):
        mmctl("team", "create", "--name", "osai", "--display-name", "OSAI Defense")
    mmctl("team", "modify", "osai", "--public")


    admin_id, admin = ensure_user(*ADMIN, f"{OUT}/admin.env", True)
    test_id, _ = ensure_user("osai-test", "OSAI Test", "osai-test@example.invalid", f"{OUT}/test-account.env", False)

    token = login(admin)
    try:
        upload_brand_image(token)
        ids = [ensure_client(token, "OSAI Forum & Wiki", FORUM, f"{OUT}/forum.env", admin_id),
               ensure_client(token, "OSAI Website", WWW, f"{OUT}/www.env", admin_id)]
        if ROCKET:  # Rocket.Chat 8.x native Custom OAuth, service name "osai"
            ids.append(ensure_client(token, "OSAI Rocket.Chat", ROCKET, f"{OUT}/rocket.env", admin_id, "/_oauth/osai"))
    finally:
        api("POST", "/api/v4/users/logout", {}, token=token)
    # Rocket.Chat joins the sign-in trip and the nav only with OSAI_ROCKET_LIVE=1 (all four sites switch together).
    want_live = os.environ.get("OSAI_ROCKET_LIVE") == "1"
    assert ROCKET or not want_live, "OSAI_ROCKET_LIVE=1 needs OSAI_WITH_ROCKET=1"
    live = ROCKET if want_live else ""
    plugin_config({
        "org.osaidefense.sso": {"forumorigin": FORUM, "wwworigin": WWW, "rocketorigin": live, "teamname": "osai", "profileclientids": ",".join(ids)},
        "org.osaidefense.public-reader": {"teamname": "osai", "rocketorigin": live},
    })
    print("Rocket.Chat in trip and nav:", live or "no")
    print(f"provisioned {ENV}: admin id {admin_id}, test id {test_id}, env files in {OUT}/")


main()
