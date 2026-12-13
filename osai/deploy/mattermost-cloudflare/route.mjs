import { nativeLoading, nativeLoadingScript } from "./native-loading.mjs";
import { assetRevision, formPage, formPolicy, formRedirect, formScript, navScript, sites } from "./signin.mjs";

const ssoPlugin = "/plugins/org.osaidefense.sso";
// Change with the SSO plugin's theme.css so browsers drop their hour-long copy.
const themeVersion = "1.2.0-ready";
const readerPlugin = "/plugins/org.osaidefense.public-reader";
// Mattermost's signed-in team pages: /<team>/channels|messages|pl|threads/...
// Team names are 2-64 of a-z, 0-9, - and _; Mattermost reserves the first
// segments it routes itself.
const teamPage = /^\/(?!(?:api|static|plugins|plug|sso|public|oauth|admin_console|login|signup_user_complete|help|landing|_redirect|_popout)\/)[a-z0-9][a-z0-9_-]{1,63}\/(?:channels|messages|pl|threads)(?:\/|$)/;
// A page load: Sec-Fetch-Mode says so when present; older browsers send none,
// so only then does an HTML Accept count.
const navigation = (headers) => headers.has("Sec-Fetch-Mode")
  ? headers.get("Sec-Fetch-Mode") === "navigate" : (headers.get("Accept") ?? "").includes("text/html");
// The shared form's login names its return (percent-encoded, at most the
// plugin's 2048-character limit fully encoded); a successful login answers
// with where to go next.
const returnHeader = "X-OSAI-Return";
const continueHeader = "X-OSAI-Continue";
const maxEncodedReturn = 3 * 2048;
const formModes = {
  "/sso/signin": "signin", "/sso/signup": "signup", "/sso/v2/signin": "signin", "/sso/v2/signup": "signup",
};

function redirect(location) {
  return new Response(null, {
    status: 302,
    headers: { Location: location, "Cache-Control": "no-store" },
  });
}

function unavailable() {
  return new Response("Mattermost temporarily unavailable", {
    status: 503,
    headers: { "Cache-Control": "no-store", "Retry-After": "5" },
  });
}

function hasSession(headers) {
  return (headers.get("Cookie") ?? "").split(/;\s*/)
    .some((part) => part.startsWith("MMAUTHTOKEN=") && part.length > "MMAUTHTOKEN=".length);
}

function staticResponse(body, type, cache, extra = {}) {
  return new Response(body, { headers: { "Content-Type": type, "Cache-Control": cache, ...extra } });
}

// Shared sign-in pieces answered at the edge on the canonical host. Returns
// null when the request goes on to Mattermost.
function edgeResponse(url, request, assets, warm, paused) {
  if (formModes[url.pathname] && request.method === "POST") {
    // The form only posts here if its script never ran; drop the body unread.
    return redirect(url.pathname + url.search);
  }
  if (request.method !== "GET" && request.method !== "HEAD") return null;
  if (paused && (formModes[url.pathname] || url.pathname === "/login" || url.pathname === "/signup_user_complete" ||
      teamPage.test(url.pathname))) {
    // No form while Mattermost is paused for a release: the paused app answers 503.
    return null;
  }
  if (url.pathname === "/login" || url.pathname === "/signup_user_complete") {
    return redirect(formRedirect(url));
  }
  if (request.method === "GET" && !hasSession(request.headers) && teamPage.test(url.pathname) &&
      navigation(request.headers)) {
    // A guest opening a chat page would load the whole app only to be sent to
    // the form; send them there now. The browser keeps the fragment across the
    // redirect and the form adds it to the return.
    return redirect("/sso/v2/signin?return=" + encodeURIComponent(url.href));
  }
  const mode = formModes[url.pathname];
  if (mode && !hasSession(request.headers)) {
    // Start Mattermost while the person types.
    warm();
    return staticResponse(formPage(mode), "text/html; charset=utf-8", "no-store", {
      "Content-Security-Policy": formPolicy, "Referrer-Policy": "no-referrer", "X-Content-Type-Options": "nosniff",
    });
  }
  if (url.pathname === "/sso/v2/session" && !hasSession(request.headers)) {
    // A guest's status needs no Mattermost: answer here so site visits never wake it.
    const headers = { "Content-Type": "application/json", "Cache-Control": "no-store", Vary: "Origin" };
    const origin = request.headers.get("Origin");
    if (sites.some(([href]) => href === origin + "/" && href !== url.origin + "/")) {
      headers["Access-Control-Allow-Origin"] = origin;
      headers["Access-Control-Allow-Credentials"] = "true";
    }
    const response = new Response('{"signed_in":false}', { headers });
    if ((request.headers.get("Cookie") ?? "").split(/;\s*/).some((part) => part.startsWith("osai_s="))) {
      response.headers.append("Set-Cookie",
        `osai_s=; Domain=${url.hostname.slice(url.hostname.indexOf(".") + 1)}; Path=/; Max-Age=0; Secure; SameSite=Lax`);
    }
    return response;
  }
  switch (url.pathname) {
    case "/sso/v2/form.js":
      return staticResponse(formScript, "text/javascript; charset=utf-8", "public, max-age=300");
    case "/sso/v2/nav.js":
      return staticResponse(navScript + nativeLoadingScript, "text/javascript; charset=utf-8", "public, max-age=300");
    case "/sso/v2/fonts/public-sans.woff2":
      return staticResponse(assets.publicSans, "font/woff2", "public, max-age=31536000, immutable");
    case "/sso/v2/fonts/source-serif-4.woff2":
      return staticResponse(assets.sourceSerif, "font/woff2", "public, max-age=31536000, immutable");
  }
  return null;
}

// Edge cache: only Mattermost's versioned public app files (a content hash
// in the file name) on the canonical host, never HTML, private or uncacheable
// responses, or a response that sets a cookie.
export function edgeCacheable(request, env) {
  const url = new URL(request.url);
  return request.method === "GET" && url.origin === env.OSAI_MM_ORIGIN && url.pathname.startsWith("/static/") &&
    url.search === "" && !request.headers.has("Range") &&
    /(^|[._-])[0-9a-f]{8,}([._-]|$)/i.test(url.pathname.slice(url.pathname.lastIndexOf("/") + 1));
}

export function edgeStorable(response) {
  const cache = (response.headers.get("Cache-Control") ?? "").toLowerCase();
  const age = Number(/(?:^|[\s,])max-age=(\d+)/.exec(cache)?.[1] ?? 0);
  return response.status === 200 && /(?:^|[\s,])public(?:$|[\s,])/.test(cache) && age >= 86400 &&
    !/private|no-store|no-cache/.test(cache) && !response.headers.has("Set-Cookie") &&
    !(response.headers.get("Content-Type") ?? "").toLowerCase().startsWith("text/html") &&
    response.headers.get("Vary") !== "*";
}

// The SSO plugin answers a signed-in prompt=none by recording this browser's
// grant and sending it on to Mattermost's own authorize endpoint, which issues
// the code. Take that one hop here with the same request headers, so the
// browser goes straight to the site's callback. Only that exact hop is taken.
async function completeAuthorize(response, origin, headers, forward) {
  const location = response.headers.get("Location") ?? "";
  if (response.status !== 302 || !location.startsWith(origin + "/oauth/authorize?") ||
      new URL(location).pathname !== "/oauth/authorize" || new URL(location).searchParams.has("prompt")) {
    return response;
  }
  await response.body?.cancel();
  let issued;
  try {
    issued = await forward(new Request(location, { headers, redirect: "manual" }));
  } catch {
    // Whether a code was issued is unknown: never ask again; the site starts over.
    return unavailable();
  }
  const out = new Headers(issued.headers);
  out.delete("Set-Cookie");
  for (const cookie of [...response.headers.getSetCookie(), ...issued.headers.getSetCookie()]) {
    out.append("Set-Cookie", cookie);
  }
  out.set("Cache-Control", "no-store");
  return new Response(issued.body, { status: issued.status, statusText: issued.statusText, headers: out });
}

// The return a same-origin script fetch of the login sends, still encoded.
function formReturn(request, env) {
  const raw = request.headers.get(returnHeader);
  if (raw === null || raw.length > maxEncodedReturn || !/^[A-Za-z0-9\-_.!~*'()%]+$/.test(raw) ||
      request.headers.get("Origin") !== env.OSAI_MM_ORIGIN ||
      (request.headers.get("Sec-Fetch-Site") ?? "same-origin") !== "same-origin" ||
      request.headers.get("X-Requested-With") !== "XMLHttpRequest") {
    return null;
  }
  try {
    decodeURIComponent(raw);
  } catch {
    return null;
  }
  return raw;
}

// After the shared form's successful login, take the step the browser would
// take next, the SSO plugin's sign-in with the return, carrying only the
// session this response just set and the browser's shared hint (which
// authorizes nothing; the plugin keeps an existing one). The plugin's checked
// return and hint cookie then ride on the login response. Anything else
// leaves the response as it was, and the form takes that step itself.
async function continueLogin(response, encodedReturn, origin, clientIp, browserCookie, forward) {
  const session = response.headers.getSetCookie().map((cookie) => cookie.split(";")[0].trim())
    .filter((cookie) => /^MMAUTHTOKEN=./.test(cookie));
  if (session.length !== 1) return response;
  const hint = (browserCookie ?? "").split(/;\s*/).filter((part) => /^osai_s=[A-Za-z0-9_-]+$/.test(part)).slice(0, 1);
  const headers = new Headers({
    Cookie: [...session, ...hint].join("; "), "X-Forwarded-Proto": "https", "Accept-Encoding": "identity",
  });
  if (clientIp) {
    headers.set("X-Real-IP", clientIp);
    headers.set("X-Forwarded-For", clientIp);
  }
  let next;
  try {
    next = await forward(new Request(`${origin}${ssoPlugin}/v2/signin?return=${encodedReturn}`, { headers, redirect: "manual" }));
  } catch {
    return response;
  }
  await next.body?.cancel();
  const location = next.headers.get("Location") ?? "";
  const target = next.status === 302 && URL.canParse(location) ? new URL(location) : null;
  if (!target || target.protocol !== "https:" || target.username || target.password ||
      !(target.origin === origin || sites.some(([href]) => href === target.origin + "/"))) {
    return response;
  }
  const out = new Headers(response.headers);
  for (const cookie of next.headers.getSetCookie()) out.append("Set-Cookie", cookie);
  out.set(continueHeader, location);
  out.set("Cache-Control", "no-store");
  return new Response(response.body, { status: response.status, statusText: response.statusText, headers: out });
}

export async function routeRequest(request, env, forward, assets = {}, waitUntil = () => {}) {
  const url = new URL(request.url);
  if (url.origin !== env.OSAI_MM_ORIGIN && url.origin !== env.OSAI_MM_LEGACY_ORIGIN) {
    return new Response(null, { status: 421 });
  }
  if (!env.OSAI_MM_CONFIG_JSON) {
    return unavailable();
  }
  const canonical = url.origin === env.OSAI_MM_ORIGIN;
  let silentAuthorize = false;
  if (canonical) {
    const edge = edgeResponse(url, request, assets, () => waitUntil(
      forward(new Request(new URL("/api/v4/system/ping", url))).then((r) => r.body?.cancel(), () => {}),
    ), env.OSAI_MM_MAINTENANCE === "1");
    if (edge) return edge;
  }
  const headers = new Headers(request.headers);
  const browserRead = request.method === "GET" || request.method === "HEAD";
  if (url.pathname === "/" && browserRead) {
    const cookie = (headers.get("Cookie") ?? "").split(/;\s*/);
    if (!canonical && cookie.includes("osai_signout=1")) {
      return redirect("/sso/signout");
    }
    if (!hasSession(headers)) {
      return redirect("/public/");
    }
  }

  if (canonical && browserRead && url.pathname === "/oauth/authorize" && url.searchParams.get("prompt") === "none") {
    // prompt=none: answered by the SSO plugin, never a login page.
    url.pathname = ssoPlugin + "/v2/authorize";
    silentAuthorize = request.method === "GET";
  } else if (canonical && request.method === "POST" && url.pathname === "/api/v4/users/logout") {
    // Mattermost's own "Log out" is a shared sign-out.
    url.pathname = ssoPlugin + "/v2/api/v1/logout";
  } else if (url.pathname.startsWith("/sso/")) {
    url.pathname = ssoPlugin + url.pathname.slice("/sso".length);
  }
  // The reader's pages are self-contained under their own policy: no injection.
  const reader = url.pathname === "/public" || url.pathname.startsWith("/public/");
  if (reader) {
    url.pathname = readerPlugin + (url.pathname.slice("/public".length) || "/");
  }

  const loginReturn = canonical && request.method === "POST" && url.pathname === "/api/v4/users/login"
    ? formReturn(request, env) : null;
  const clientIp = headers.get("CF-Connecting-IP");
  for (const header of [
    "CF-Connecting-IP", "CF-Container-Target-Port", "Forwarded", "Host", "X-Forwarded-For",
    "X-Forwarded-Host", "X-Forwarded-Port", "X-Forwarded-Proto", "X-Real-IP", returnHeader,
  ]) {
    headers.delete(header);
  }
  if (clientIp) {
    headers.set("X-Real-IP", clientIp);
    headers.set("X-Forwarded-For", clientIp);
  }
  headers.set("X-Forwarded-Proto", "https");
  headers.set("Accept-Encoding", "identity");
  if (headers.get("Upgrade")?.toLowerCase() !== "websocket") {
    headers.delete("Connection");
    headers.delete("Upgrade");
  }

  // A nonstandard response body wrapper would discard a WebSocket upgrade.
  try {
    const forwarded = new Request(url, request);
    const response = await forward(new Request(forwarded, { headers }));
    if (silentAuthorize) return await completeAuthorize(response, url.origin, headers, forward);
    if (loginReturn && response.status === 200) {
      return await continueLogin(response, loginReturn, url.origin, clientIp, request.headers.get("Cookie"), forward);
    }
    if (browserRead && !reader && response.headers.get("Content-Type")?.startsWith("text/html")) {
      return new HTMLRewriter().on("head", {
        element(head) {
          if (canonical) head.prepend(`<script src="/sso/v2/nav.js?v=${assetRevision}"></script>`, { html: true });
          head.append(`<link rel="stylesheet" href="/sso/theme.css?v=${themeVersion}">`, { html: true });
        },
      }).on("#initialPageLoadingScreen", {
        element(splash) {
          if (canonical) splash.before(nativeLoading, { html: true });
        },
      }).on("#initialPageLoadingScreen > .LoadingScreen__background > svg", {
        // The splash's faint texture is ~690 KB of SVG ahead of its logo, so
        // the browser paints a blank textured screen before the logo arrives.
        // Without it the logo paints first; the splash keeps its colour and fade.
        element(texture) { texture.remove(); },
      }).transform(response);
    }
    return response;
  } catch {
    return unavailable();
  }
}
