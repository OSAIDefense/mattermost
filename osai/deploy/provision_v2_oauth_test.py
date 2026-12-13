"""python3 -m unittest osai/deploy/provision_v2_oauth_test.py (no network)."""
import json
import os
from pathlib import Path
import sys
import tempfile
import unittest
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
import provision_v2_oauth as prov  # noqa: E402

ADMIN = "a" * 26
CALLBACK = "https://chat.osaid.io/_oauth/osai"
LEGACY = {"id": "l" * 26, "name": "OSAI Rocket.Chat", "callback_urls": ["https://osai-defense-rocket.zapto.org/_oauth/osai"], "is_trusted": True}


class Provision(unittest.TestCase):
    def run_rocket(self, apps, logout_status=200):
        calls = []

        def api(provider, method, path, *, body=None, token=None, expected=200):
            calls.append((method, path.split("?")[0]))
            if path == "/api/v4/users/login":
                return {"Token": "t"}, {"id": ADMIN, "roles": "system_user system_admin"}
            if path == "/api/v4/users/logout" and logout_status != 200:
                raise RuntimeError(f"Mattermost POST returned HTTP {logout_status}")
            if method == "GET":
                return {}, apps
            if method == "POST" and path == "/api/v4/oauth/apps":
                return {}, dict(body, id="n" * 26, client_secret="s")
            return {}, {"status": "OK"}

        workspace = tempfile.TemporaryDirectory()
        self.addCleanup(workspace.cleanup)
        root = Path(workspace.name)
        operator = root / "operator.json"
        operator.write_text(json.dumps({"login_id": "u", "password": "p", "expected_admin_mm_id": ADMIN}))
        os.chmod(operator, 0o600)
        out = root / "out"
        with mock.patch.object(prov, "api", api):
            try:
                prov.provision(operator, out, "https://fake.invalid", ("rocket",))
                error = None
            except RuntimeError as err:
                error = str(err)
        return calls, error, out / "rocket-oauth.json"

    def test_creates_beside_other_registrations(self):
        calls, error, target = self.run_rocket([LEGACY])
        self.assertIsNone(error)
        self.assertIn(("POST", "/api/v4/oauth/apps"), calls)
        self.assertEqual(json.loads(target.read_text())["OSAI_SSO_CLIENT_ID"], "n" * 26)
        self.assertEqual(calls[-1], ("POST", "/api/v4/users/logout"))

    def test_other_app_on_target_callback_blocks_creation(self):
        other = dict(LEGACY, id="o" * 26, name="Anything", callback_urls=["https://x.invalid/cb", CALLBACK])
        calls, error, target = self.run_rocket([LEGACY, other])
        self.assertTrue(error)
        self.assertIn("Another app already uses the dedicated rocket callback", error)
        self.assertNotIn(("POST", "/api/v4/oauth/apps"), calls)
        self.assertFalse(target.exists())
        self.assertEqual(calls[-1], ("POST", "/api/v4/users/logout"))

    def test_failed_logout_keeps_stored_client_without_retry(self):
        calls, error, target = self.run_rocket([LEGACY], logout_status=500)
        self.assertIn("HTTP 500", error)
        self.assertTrue(target.exists())
        self.assertEqual(calls.count(("POST", "/api/v4/users/logout")), 1)

    def test_requests_name_the_tool(self):
        sent = []
        opener = mock.Mock()
        opener.open.side_effect = lambda req, timeout: sent.append(req) or mock.MagicMock(
            __enter__=lambda s: mock.Mock(status=200, headers={}, read=lambda: b"null"))
        with mock.patch.object(prov.urllib.request, "build_opener", return_value=opener):
            prov.api("https://fake.invalid", "GET", "/api/v4/system/ping")
        self.assertEqual(sent[0].get_header("User-agent"), "osai-provision-v2-oauth/1")


if __name__ == "__main__":
    unittest.main()
