"""Plan or register canonical OAuth clients without changing legacy apps."""
import argparse
import hmac
import json
import os
from pathlib import Path
import signal
import sys
import tempfile
import urllib.error
import urllib.request
from functools import partial

PROVIDER = "https://mm.osaid.io"
INCUMBENT_PROVIDER = "https://osai-defense-chat.zapto.org"
SITES = {
    "forum": ("OSAI v2 Forum", "https://forum.osaid.io", "/auth/osai/callback"),
    "www": ("OSAI v2 Website", "https://osaid.io", "/auth/osai/callback"),
    "rocket": ("OSAI v2 Rocket.Chat", "https://chat.osaid.io", "/_oauth/osai"),
}


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        return None


def api(provider, method, path, *, body=None, token=None, expected=200):
    # Names this tool: Cloudflare's browser check refuses Python's default agent (error 1010).
    headers = {"Content-Type": "application/json", "X-Requested-With": "XMLHttpRequest",
               "User-Agent": "osai-provision-v2-oauth/1"}
    if token:
        headers["Authorization"] = "Bearer " + token
    data = None if body is None else json.dumps(body).encode()
    req = urllib.request.Request(provider + path, method=method, data=data, headers=headers)
    try:
        with urllib.request.build_opener(NoRedirect).open(req, timeout=15) as result:
            if result.status != expected:
                raise RuntimeError(f"Mattermost {method} returned HTTP {result.status}")
            return result.headers, json.loads(result.read() or b"null")
    except urllib.error.HTTPError as error:
        raise RuntimeError(f"Mattermost {method} returned HTTP {error.code}") from None


def read_private(path):
    if path.is_symlink() or not path.is_file() or path.stat().st_mode & 0o077:
        raise RuntimeError("Credential source must be a restricted regular file")
    return json.loads(path.read_text())


def store_private(path, data):
    with tempfile.NamedTemporaryFile(mode="w", dir=path.parent, delete=False) as staged:
        try:
            json.dump(data, staged)
            staged.write("\n")
            staged.flush()
            os.fsync(staged.fileno())
            os.link(staged.name, path)
        finally:
            os.unlink(staged.name)


def list_apps(request, token):
    apps = []
    for page in range(100):
        _, batch = request("GET", f"/api/v4/oauth/apps?page={page}&per_page=200", token=token)
        apps.extend(batch)
        if len(batch) < 200:
            return apps
    raise RuntimeError("OAuth app list exceeded pagination cap")


def provision(operator_file, output_dir, provider, clients):
    request = partial(api, provider)
    os.umask(0o077)
    output_dir.mkdir(parents=True, exist_ok=True)
    if output_dir.is_symlink() or output_dir.stat().st_mode & 0o077:
        raise RuntimeError("Credential output directory must be restricted")
    operator = read_private(operator_file)
    headers, identity = request("POST", "/api/v4/users/login", body={
        "login_id": operator["login_id"], "password": operator["password"],
    })
    token = headers.get("Token")
    if not token:
        raise RuntimeError("Mattermost admin login returned no session token")
    try:
        if "system_admin" not in identity["roles"].split() or not hmac.compare_digest(
            identity["id"], operator["expected_admin_mm_id"]
        ):
            raise RuntimeError("Provider operator does not match the existing immutable admin identity")
        apps = list_apps(request, token)
        plans = []
        for role in clients:
            name, origin, suffix = SITES[role]
            callback = origin + suffix
            target = output_dir / (role + "-oauth.json")
            matches = [app for app in apps if app.get("name") == name]
            if any(callback in (app.get("callback_urls") or []) for app in apps if app not in matches):
                raise RuntimeError(f"Another app already uses the dedicated {role} callback")
            if len(matches) > 1:
                raise RuntimeError(f"Multiple dedicated {role} clients exist")
            if matches:
                app = matches[0]
                saved = read_private(target)
                if app.get("callback_urls") != [callback] or not app.get("is_trusted") or not saved.get("OSAI_SSO_CLIENT_SECRET") or (
                    saved.get("OSAI_SSO_CLIENT_ID") != app["id"] or saved.get("OSAI_ADMIN_MM_ID") != identity["id"]
                ):
                    raise RuntimeError(f"Existing dedicated {role} app does not match its saved credentials")
            else:
                if target.exists() or target.is_symlink():
                    raise RuntimeError(f"Dedicated {role} credential file exists without a matching app")
                plans.append((role, name, origin, callback, target))
        for role, name, origin, callback, target in plans:
            _, app = request("POST", "/api/v4/oauth/apps", expected=201, token=token, body={
                "name": name, "description": name + " sign-in", "homepage": origin + "/",
                "callback_urls": [callback], "is_trusted": True,
            })
            if app.get("callback_urls") != [callback] or not app.get("is_trusted") or not app.get("client_secret"):
                raise RuntimeError(f"Dedicated {role} app registration did not match the requested shape")
            store_private(target, {
                "OSAI_SSO_CLIENT_ID": app["id"],
                "OSAI_SSO_CLIENT_SECRET": app["client_secret"],
                "OSAI_ADMIN_MM_ID": identity["id"],
            })
        print("Dedicated credentials verified in the restricted output directory.")
    finally:
        request("POST", "/api/v4/users/logout", body={}, token=token)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--client", choices=SITES, help="Register one canonical client")
    parser.add_argument("--incumbent", action="store_true", help="Use the incumbent Zapto provider for an explicitly selected Forum or Website client")
    parser.add_argument("--operator-json", type=Path)
    parser.add_argument("--output-dir", type=Path)
    parser.add_argument("--apply", action="store_true")
    args = parser.parse_args()
    if args.incumbent and args.client not in ("forum", "www"):
        parser.error("--incumbent requires --client forum or --client www")
    provider = INCUMBENT_PROVIDER if args.incumbent else PROVIDER
    clients = (args.client,) if args.client else tuple(SITES)
    print(f"Provider: {provider}")
    for role in clients:
        _, origin, suffix = SITES[role]
        print(f"{role}: {origin}{suffix}")
    if not args.apply:
        print("Plan only. No provider request was made.")
        return
    if args.operator_json is None or args.output_dir is None:
        parser.error("--apply requires --operator-json and --output-dir")
    # A TERM unwinds like an error, so the session still logs out (SIGKILL cannot).
    signal.signal(signal.SIGTERM, lambda *_: sys.exit("OAuth provisioning stopped by SIGTERM"))
    provision(args.operator_json, args.output_dir, provider, clients)


if __name__ == "__main__":
    try:
        main()
    except RuntimeError as err:
        raise SystemExit(str(err)) from None
    except (OSError, ValueError, KeyError) as err:
        raise SystemExit(f"OAuth provisioning failed ({type(err).__name__})") from None
