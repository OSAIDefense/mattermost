import assert from "node:assert/strict";
import test from "node:test";
import { edgeCacheable, edgeStorable, routeRequest } from "./route.mjs";
import { assetRevision } from "./signin.mjs";

const env = {
  OSAI_MM_ORIGIN: "https://mm.osaid.io",
  OSAI_MM_LEGACY_ORIGIN: "https://legacy.example",
  OSAI_MM_CONFIG_JSON: "{}",
};

async function route(path, { method = "GET", cookie, origin = env.OSAI_MM_ORIGIN } = {}) {
  const seen = [];
  const warmed = [];
  const headers = cookie ? { Cookie: cookie } : {};
  const response = await routeRequest(
    new Request(origin + path, { method, headers, redirect: "manual" }), env,
    async (upstream) => {
      seen.push(new URL(upstream.url).pathname + new URL(upstream.url).search);
      return new Response("upstream", { headers: { "Content-Type": "text/plain" } });
    },
    { publicSans: new Uint8Array([1]), sourceSerif: new Uint8Array([2]) },
    (promise) => warmed.push(promise),
  );
  return { response, seen, warmed };
}

test("Mattermost's login routes go to the shared screen with their deep return", async () => {
  const deep = await route("/login?redirect_to=%2Fosai%2Fchannels%2Ftown-square%3Fx%3D1");
  assert.equal(deep.response.status, 302);
  assert.equal(deep.response.headers.get("Location"),
    "/sso/v2/signin?return=" + encodeURIComponent("https://mm.osaid.io/osai/channels/town-square?x=1"));
  for (const bad of ["//evil.example/x", "/\\evil.example", "https://evil.example/"]) {
    const res = await route("/login?redirect_to=" + encodeURIComponent(bad));
    assert.equal(res.response.headers.get("Location"), "/sso/v2/signin?return=" + encodeURIComponent("https://mm.osaid.io/"));
  }
  const signup = await route("/signup_user_complete");
  assert.equal(signup.response.headers.get("Location"), "/sso/v2/signup?return=" + encodeURIComponent("https://mm.osaid.io/"));
  const legacy = await route("/login", { origin: env.OSAI_MM_LEGACY_ORIGIN });
  assert.deepEqual(legacy.seen, ["/login"], "the retired host keeps stock behavior");
});

test("a guest's chat page navigation goes straight to the form; nothing else does", async () => {
  const open = async (path, { cookie, accept = "text/html", mode, origin } = {}) => {
    const seen = [];
    const response = await routeRequest(new Request((origin ?? env.OSAI_MM_ORIGIN) + path, {
      headers: { Accept: accept, ...(mode ? { "Sec-Fetch-Mode": mode } : {}), ...(cookie ? { Cookie: cookie } : {}) },
    }), env, async (up) => { seen.push(new URL(up.url).pathname); return new Response("app"); });
    return { location: response.headers.get("Location"), seen };
  };
  for (const path of ["/osai/channels/town-square?x=1", "/osai/messages/@ada", "/osai/pl/abc", "/osai/threads"]) {
    assert.equal((await open(path)).location, "/sso/v2/signin?return=" + encodeURIComponent(env.OSAI_MM_ORIGIN + path));
  }
  for (const path of ["/osai", "/osai/integrations", "/plugins/x/channels/y", "/api/v4/channels/x", "/public/channels/x", "/admin_console/channels/x"]) {
    assert.equal((await open(path)).location, null, path);
  }
  assert.deepEqual((await open("/osai/channels/x", { cookie: "MMAUTHTOKEN=t" })).seen, ["/osai/channels/x"]);
  assert.equal((await open("/osai/channels/x", { accept: "application/json" })).location, null);
  assert.ok((await open("/osai/channels/x", { mode: "navigate" })).location);
  assert.equal((await open("/osai/channels/x", { mode: "cors" })).location, null, "a script fetch asking for HTML");
  assert.equal((await open("/osai/channels/x", { origin: env.OSAI_MM_LEGACY_ORIGIN })).location, null);
});

test("the form paints at the edge when signed out and warms Mattermost", async () => {
  const form = await route("/sso/signin?return=%22%3E%3Cscript%3Ealert(1)%3C%2Fscript%3E");
  assert.equal(form.response.status, 200);
  assert.deepEqual(form.seen, ["/api/v4/system/ping"]);
  assert.equal(form.warmed.length, 1);
  assert.match(form.response.headers.get("Content-Security-Policy"), /script-src 'self'/);
  const html = await form.response.text();
  assert.ok(!html.includes("alert(1)"), "the return is never written into the page");
  assert.ok(!html.includes("aria-current"), "the form belongs to all four sites");
  assert.ok(html.includes(`src="/sso/v2/form.js?v=${assetRevision}"`), "the script URL names its release");
  for (const path of [`/sso/v2/form.js?v=${assetRevision}`, `/sso/v2/nav.js?v=${assetRevision}`]) {
    const script = await route(path);
    assert.match(script.response.headers.get("Content-Type"), /^text\/javascript/, path);
    assert.deepEqual(script.seen, [], path);
  }

  const signedIn = await route("/sso/v2/signup?return=x", { cookie: "MMAUTHTOKEN=t" });
  assert.deepEqual(signedIn.seen, ["/plugins/org.osaidefense.sso/v2/signup?return=x"]);
});

test("during a release pause sign-in goes to the paused app, not the form", async () => {
  const paused = { ...env, OSAI_MM_MAINTENANCE: "1" };
  for (const [path, upstream] of [
    ["/sso/v2/signin?return=x", "/plugins/org.osaidefense.sso/v2/signin?return=x"],
    ["/sso/signup", "/plugins/org.osaidefense.sso/signup"],
    ["/login?redirect_to=%2F", "/login?redirect_to=%2F"],
    ["/signup_user_complete", "/signup_user_complete"],
    ["/osai/channels/town-square", "/osai/channels/town-square"],
  ]) {
    const seen = [];
    const warmed = [];
    const response = await routeRequest(new Request(env.OSAI_MM_ORIGIN + path, {
      headers: { Accept: "text/html", "Sec-Fetch-Mode": "navigate" },
    }), paused, async (up) => {
      seen.push(new URL(up.url).pathname + new URL(up.url).search);
      return new Response("paused", { status: 503 });
    }, {}, (p) => warmed.push(p));
    assert.equal(response.status, 503, path);
    assert.deepEqual(seen, [upstream]);
    assert.equal(warmed.length, 0);
  }
  const font = await routeRequest(new Request(env.OSAI_MM_ORIGIN + "/sso/v2/fonts/public-sans.woff2"), paused,
    async () => assert.fail("static files stay at the edge"), { publicSans: new Uint8Array([1]) });
  assert.equal(font.status, 200);
});

test("prompt=none and native logout reach the SSO plugin", async () => {
  const silent = await route("/oauth/authorize?client_id=a&prompt=none");
  assert.deepEqual(silent.seen, ["/plugins/org.osaidefense.sso/v2/authorize?client_id=a&prompt=none"]);
  const standard = await route("/oauth/authorize?client_id=a");
  assert.deepEqual(standard.seen, ["/oauth/authorize?client_id=a"]);
  const logout = await route("/api/v4/users/logout", { method: "POST", cookie: "MMAUTHTOKEN=t" });
  assert.deepEqual(logout.seen, ["/plugins/org.osaidefense.sso/v2/api/v1/logout"]);
});

test("a signed-in prompt=none takes the plugin's one hop to Mattermost's authorize at the edge", async () => {
  const query = "response_type=code&client_id=a&redirect_uri=https%3A%2F%2Fforum.osaid.io%2Fauth%2Fosai%2Fcallback&state=s";
  const native = `https://mm.osaid.io/oauth/authorize?${query}`;
  const callback = "https://forum.osaid.io/auth/osai/callback?code=c&state=s";
  const silent = async (pluginAnswer, { method = "GET", issue } = {}) => {
    const seen = [];
    const response = await routeRequest(new Request(`https://mm.osaid.io/oauth/authorize?${query}&prompt=none`, {
      method, redirect: "manual", headers: { Cookie: "MMAUTHTOKEN=t; osai_s=h", "CF-Connecting-IP": "203.0.113.9" },
    }), env, async (up) => {
      seen.push({ path: new URL(up.url).pathname + new URL(up.url).search, cookie: up.headers.get("Cookie"),
        ip: up.headers.get("X-Real-IP"), redirect: up.redirect });
      if (seen.length === 1) return pluginAnswer();
      if (issue) return issue();
      return new Response("<a>Found</a>", { status: 302, headers: {
        Location: callback, "Content-Type": "text/html", "Set-Cookie": "native=1; Path=/" } });
    });
    return { response, seen };
  };
  const hop = (location = native, extra = {}) => () =>
    new Response(null, { status: 302, headers: { Location: location, ...extra } });

  const ok = await silent(hop(native, { "Set-Cookie": "plugin=1; Path=/" }));
  assert.equal(ok.response.status, 302);
  assert.equal(ok.response.headers.get("Location"), callback);
  assert.equal(ok.response.headers.get("Cache-Control"), "no-store");
  assert.deepEqual(ok.response.headers.getSetCookie(), ["plugin=1; Path=/", "native=1; Path=/"]);
  assert.equal(await ok.response.text(), "<a>Found</a>", "the redirect is passed on untouched");
  assert.deepEqual(ok.seen, [
    { path: `/plugins/org.osaidefense.sso/v2/authorize?${query}&prompt=none`, cookie: "MMAUTHTOKEN=t; osai_s=h", ip: "203.0.113.9", redirect: "manual" },
    { path: `/oauth/authorize?${query}`, cookie: "MMAUTHTOKEN=t; osai_s=h", ip: "203.0.113.9", redirect: "manual" },
  ]);

  for (const other of [
    "https://forum.osaid.io/auth/osai/callback?error=login_required&state=s",
    `https://legacy.example/oauth/authorize?${query}`,
    `https://mm.osaid.io.evil.example/oauth/authorize?${query}`,
    `https://mm.osaid.io/oauth/authorize/x?${query}`,
    `https://mm.osaid.io/oauth/authorize?${query}&prompt=none`,
    `/oauth/authorize?${query}`,
  ]) {
    const res = await silent(hop(other));
    assert.equal(res.response.headers.get("Location"), other, other);
    assert.equal(res.seen.length, 1, other);
  }
  const refused = await silent(() => new Response("unknown client or callback", { status: 400 }));
  assert.equal(refused.response.status, 400);
  assert.equal(refused.seen.length, 1);
  const head = await silent(hop(), { method: "HEAD" });
  assert.equal(head.response.headers.get("Location"), native);
  assert.equal(head.seen.length, 1);

  const lost = await silent(hop(), { issue: () => { throw new Error("connection lost"); } });
  assert.equal(lost.response.status, 503, "an uncertain code issuance is never retried");
  assert.equal(lost.seen.length, 2);
  const declined = await silent(hop(), { issue: () => new Response("nope", { status: 500 }) });
  assert.equal(declined.response.status, 500);
});

test("the shared form's successful login carries the plugin's checked continuation", async () => {
  const exact = "https://forum.osaid.io/auth/osai/login?return=https%3A%2F%2Fforum.osaid.io%2Fw%2Ft%3Fq%3Da%252Fb#section";
  const encoded = encodeURIComponent(exact);
  const loginCookies = ["MMAUTHTOKEN=fresh; Path=/; HttpOnly; Secure", "MMUSERID=u; Path=/; Secure", "MMCSRF=c; Path=/; Secure"];
  const login = async ({ headers = {}, origin = env.OSAI_MM_ORIGIN, status = 200, cookies = loginCookies, plugin } = {}) => {
    const seen = [];
    const response = await routeRequest(new Request(origin + "/api/v4/users/login", {
      method: "POST", body: '{"login_id":"a","password":"p"}', redirect: "manual",
      headers: { Origin: env.OSAI_MM_ORIGIN, "Sec-Fetch-Site": "same-origin", "X-Requested-With": "XMLHttpRequest",
        "X-OSAI-Return": encoded, Cookie: "MMCSRF=stale; other=1; osai_s=keep", "CF-Connecting-IP": "203.0.113.9", ...headers },
    }), env, async (up) => {
      seen.push({ path: new URL(up.url).pathname + new URL(up.url).search, cookie: up.headers.get("Cookie"),
        returnHeader: up.headers.get("X-OSAI-Return"), ip: up.headers.get("X-Real-IP"), redirect: up.redirect,
        body: up.method === "POST" ? await up.text() : null });
      if (seen.length === 1) {
        const h = new Headers({ "Content-Type": "application/json" });
        for (const c of cookies) h.append("Set-Cookie", c);
        return new Response(status === 200 ? '{"id":"u"}' : '{"id":"mfa.validate_token.authenticate.app_error"}', { status, headers: h });
      }
      return plugin ? plugin(up) : new Response(null, { status: 302, headers: {
        Location: new URL(up.url).searchParams.get("return"), "Set-Cookie": "osai_s=h; Domain=osaid.io; Path=/; Secure; SameSite=Lax" } });
    });
    return { response, seen };
  };

  const ok = await login();
  assert.equal(ok.response.status, 200);
  assert.equal(ok.response.headers.get("X-OSAI-Continue"), exact, "exact query and fragment");
  assert.equal(ok.response.headers.get("Cache-Control"), "no-store");
  assert.deepEqual(ok.response.headers.getSetCookie(), [...loginCookies, "osai_s=h; Domain=osaid.io; Path=/; Secure; SameSite=Lax"]);
  assert.equal(await ok.response.text(), '{"id":"u"}');
  assert.deepEqual(ok.seen, [
    { path: "/api/v4/users/login", cookie: "MMCSRF=stale; other=1; osai_s=keep", returnHeader: null, ip: "203.0.113.9",
      redirect: "manual", body: '{"login_id":"a","password":"p"}' },
    { path: "/plugins/org.osaidefense.sso/v2/signin?return=" + encoded, cookie: "MMAUTHTOKEN=fresh; osai_s=keep",
      returnHeader: null, ip: "203.0.113.9", redirect: "manual", body: null },
  ], "the internal step carries only the new session and the hint, never the password");

  const unchanged = (res, why) => {
    assert.equal(res.response.headers.get("X-OSAI-Continue"), null, why);
    assert.deepEqual(res.response.headers.getSetCookie(), loginCookies, why);
  };
  for (const [why, headers] of [
    ["no return", { "X-OSAI-Return": "" }],
    ["another origin", { Origin: "https://evil.example" }],
    ["cross-site", { "Sec-Fetch-Site": "cross-site" }],
    ["not the form's fetch", { "X-Requested-With": "" }],
    ["unencoded", { "X-OSAI-Return": "https://osaid.io/ x" }],
    ["broken encoding", { "X-OSAI-Return": "%E0%A4%A" }],
    ["too long", { "X-OSAI-Return": "a".repeat(6145) }],
  ]) {
    const res = await login({ headers });
    unchanged(res, why);
    assert.equal(res.seen.length, 1, why);
    assert.equal(res.seen[0].returnHeader, null, why);
  }
  const mfa = await login({ status: 401 });
  assert.equal(mfa.response.status, 401);
  assert.equal(mfa.seen.length, 1, "MFA and other refusals answer as before");
  const legacy = await login({ origin: env.OSAI_MM_LEGACY_ORIGIN });
  assert.equal(legacy.seen.length, 1);
  const noSession = await login({ cookies: ["MMUSERID=u; Path=/"] });
  assert.equal(noSession.seen.length, 1);
  assert.equal(noSession.response.headers.get("X-OSAI-Continue"), null);

  for (const [why, plugin] of [
    ["unreachable", () => { throw new Error("lost"); }],
    ["no redirect", () => new Response("form")],
    ["foreign target", () => new Response(null, { status: 302, headers: { Location: "https://evil.example/" } })],
    ["plain http", () => new Response(null, { status: 302, headers: { Location: "http://osaid.io/" } })],
    ["credentials in URL", () => new Response(null, { status: 302, headers: { Location: "https://u:p@osaid.io/" } })],
    ["relative", () => new Response(null, { status: 302, headers: { Location: "/x" } })],
  ]) {
    const res = await login({ plugin });
    assert.equal(res.response.status, 200, why);
    unchanged(res, why);
    assert.equal(res.seen.length, 2, why);
  }
});

test("Mattermost pages get the versioned nav script and loading status on the canonical host only", async () => {
  const added = [];
  globalThis.HTMLRewriter = class {
    on(selector, handler) {
      const element = { prepend: (html) => added.push(["prepend", selector, html]), append: (html) => added.push(["append", selector, html]),
        before: (html) => added.push(["before", selector, html]), remove: () => added.push(["remove", selector]) };
      handler.element(element);
      return this;
    }
    transform(response) { return response; }
  };
  try {
    const page = async (origin) => {
      added.length = 0;
      await routeRequest(new Request(origin + "/osai/channels/town-square", { headers: { Cookie: "MMAUTHTOKEN=t" } }), env,
        async () => new Response("<html><head></head></html>", { headers: { "Content-Type": "text/html" } }));
      return added.map(([how, selector, html]) => [how, selector, html?.slice(0, 60)]);
    };
    const canonical = await page(env.OSAI_MM_ORIGIN);
    assert.ok(canonical.some(([how, , html]) => how === "prepend" && html === `<script src="/sso/v2/nav.js?v=${assetRevision}"></script>`));
    assert.ok(canonical.some(([how, selector]) => how === "before" && selector === "#initialPageLoadingScreen"));
    const legacy = await page(env.OSAI_MM_LEGACY_ORIGIN);
    assert.ok(!legacy.some(([how]) => how === "prepend" || how === "before"), "the retired host gets neither");
    assert.ok(legacy.some(([how, , html]) => how === "append" && html.includes("/sso/theme.css")));
  } finally {
    delete globalThis.HTMLRewriter;
  }
});

test("a guest's status is answered at the edge", async () => {
  const seen = [];
  const response = await routeRequest(new Request("https://mm.osaid.io/sso/v2/session", {
    headers: { Origin: "https://osaid.io", Cookie: "osai_s=stale" },
  }), env, async (r) => { seen.push(r.url); return new Response("{}"); });
  assert.deepEqual(seen, []);
  assert.equal(await response.text(), '{"signed_in":false}');
  assert.equal(response.headers.get("Access-Control-Allow-Origin"), "https://osaid.io");
  assert.match(response.headers.get("Set-Cookie"), /^osai_s=; Domain=osaid.io; Path=\/; Max-Age=0/);
  const evil = await routeRequest(new Request("https://mm.osaid.io/sso/v2/session", {
    headers: { Origin: "https://evil.example" },
  }), env, async () => new Response("{}"));
  assert.equal(evil.headers.get("Access-Control-Allow-Origin"), null);
  for (const [origin, allowed] of [["https://osaid.io", true], ["https://forum.osaid.io", true], ["https://chat.osaid.io", true],
    ["https://www.osaid.io", false], ["https://osaid.test", false], ["https://mm.osaid.io", false]]) {
    const res = await routeRequest(new Request("https://mm.osaid.io/sso/v2/session", { headers: { Origin: origin } }), env,
      async () => assert.fail("answered at the edge"));
    assert.equal(res.headers.get("Access-Control-Allow-Origin"), allowed ? origin : null, origin);
    assert.equal(res.headers.get("Access-Control-Allow-Credentials"), allowed ? "true" : null, origin);
  }
  const member = await route("/sso/v2/session", { cookie: "MMAUTHTOKEN=t" });
  assert.deepEqual(member.seen, ["/plugins/org.osaidefense.sso/v2/session"]);
});

test("edge cache holds only versioned public app files on the canonical host", () => {
  const ok = (path, init = {}, origin = env.OSAI_MM_ORIGIN) => edgeCacheable(new Request(origin + path, init), env);
  assert.equal(ok("/static/main.3f2a9c1e7b5d4a6f8e90.js"), true);
  assert.equal(ok("/static/plugins/org.osaidefense.sso/org.osaidefense.sso_9e1c2b3a4d5f6071_bundle.js"), true);
  assert.equal(ok("/static/images/logo.png"), false, "unversioned");
  assert.equal(ok("/static/main.3f2a9c1e7b5d4a6f8e90.js?x=1"), false);
  assert.equal(ok("/static/main.3f2a9c1e7b5d4a6f8e90.js", {}, env.OSAI_MM_LEGACY_ORIGIN), false);
  assert.equal(ok("/static/main.3f2a9c1e7b5d4a6f8e90.js", { method: "HEAD" }), false);
  assert.equal(ok("/static/main.3f2a9c1e7b5d4a6f8e90.js", { headers: { Range: "bytes=0-1" } }), false);
  assert.equal(ok("/api/v4/users/me"), false);

  const store = (headers, status = 200) => edgeStorable(new Response("x", { status, headers }));
  const js = { "Content-Type": "application/javascript" };
  assert.equal(store({ ...js, "Cache-Control": "max-age=31556926, public" }), true);
  assert.equal(store({ ...js, "Cache-Control": "public, max-age=600" }), false, "short");
  assert.equal(store({ ...js, "Cache-Control": "max-age=31556926" }), false, "not public");
  assert.equal(store({ ...js, "Cache-Control": "public, max-age=31556926, no-cache" }), false);
  assert.equal(store({ ...js, "Cache-Control": "private, max-age=31556926" }), false);
  assert.equal(store({ ...js, "Cache-Control": "public, max-age=31556926", "Set-Cookie": "a=b" }), false);
  assert.equal(store({ "Content-Type": "text/html", "Cache-Control": "public, max-age=31556926" }), false);
  assert.equal(store({ ...js, "Cache-Control": "public, max-age=31556926" }, 206), false);
});
