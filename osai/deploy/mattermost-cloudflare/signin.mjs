// The one OSAI sign-in / create-account screen, served by this Worker so it
// paints at once even while the Mattermost container starts. Its script posts
// to Mattermost's own login and signup APIs, then completes at
// /sso/v2/signin?return=..., where the SSO plugin validates the return.

// Names this release of form.js and nav.js in their URLs (each is cached for
// five minutes): change it whenever either script changes.
export const assetRevision = "shared-20261213-2";

// The four sites; the other three may read Mattermost's sign-in status.
export const sites = [
  ["https://osaid.io/", "Website"],
  ["https://forum.osaid.io/", "Forum &amp; Wiki"],
  ["https://mm.osaid.io/", "Mattermost"],
  ["https://chat.osaid.io/", "Rocket.Chat"],
];

const css = `
@font-face{font-family:'Public Sans Variable';font-style:normal;font-display:swap;font-weight:100 900;src:url(/sso/v2/fonts/public-sans.woff2) format('woff2-variations')}
@font-face{font-family:'Source Serif 4 Variable';font-style:normal;font-display:swap;font-weight:200 900;src:url(/sso/v2/fonts/source-serif-4.woff2) format('woff2-variations')}
:root{--navy:#0a1730;--navy-text:#c4cfe3;--navy-accent:#8fb0ff;--ivory:#fbf8f1;--ink:#1c1f24;--ink3:#636874;--blue:#1f5fff;--blue6:#1749cc;
--sans:'Public Sans Variable','Public Sans',system-ui,-apple-system,'Segoe UI',Roboto,sans-serif;--serif:'Source Serif 4 Variable','Source Serif 4',Georgia,serif}
*{box-sizing:border-box}
html{background:var(--ivory)}
body{margin:0;color:var(--ink);font:16px/1.55 var(--sans);display:flex;flex-direction:column;min-height:100vh}
.community-bar{background:var(--navy);font:14px var(--sans)}
.community-bar__inner{width:100%;max-width:1240px;margin-inline:auto;padding:8px clamp(17.6px,9.6px + 2.4vw,40px)}
.community-bar__inner,.community-bar nav{display:flex;align-items:center;gap:16px}
.community-bar__inner{gap:36px}
.brand{display:inline-flex;align-items:center;gap:10px;min-height:44px;color:#fff;font-size:20px;line-height:1;white-space:nowrap;text-decoration:none}
.brand:hover{opacity:.85}
.brand b{font-weight:850;letter-spacing:.02em}
.brand i{margin-left:6px;font:italic 600 22px var(--serif)}
.community-bar nav a{display:inline-flex;align-items:center;min-height:44px;border-radius:8px;color:var(--navy-text);font-weight:600;white-space:nowrap;text-decoration:none}
.community-bar nav a:hover{color:#fff;text-decoration:underline}
.community-bar nav a:nth-child(1){min-width:64px}
.community-bar nav a:nth-child(2){min-width:107px}
.community-bar nav a:nth-child(3){min-width:93px}
.community-bar nav a:nth-child(4){min-width:96px}
@media (max-width:760px){.community-bar__inner{gap:20px}.brand i{display:none}}
@media (max-width:640px){.community-bar nav{display:grid;grid-template-columns:minmax(93px,max-content) max-content;column-gap:12px;row-gap:0}}
@media (max-width:400px){.community-bar__inner{gap:16px}.brand span{display:none}}
.layout{flex:1;display:flex;align-items:stretch}
.panel{position:relative;overflow:hidden;flex:1 1 52%;display:flex;align-items:center;padding:56px 64px;color:var(--navy-text);
background:radial-gradient(44rem 30rem at 100% 0%,rgba(31,95,255,.5),transparent 70%),var(--navy)}
.network{position:absolute;inset:0;width:100%;height:100%;-webkit-mask-image:linear-gradient(100deg,rgba(0,0,0,.12) 45%,#000 85%);mask-image:linear-gradient(100deg,rgba(0,0,0,.12) 45%,#000 85%)}
.network g{stroke:var(--navy-accent);stroke-width:1;opacity:.22}
.network circle{fill:var(--navy-accent);opacity:.55}
.network circle.bright{fill:#fff;animation:pulse 4s ease-in-out infinite}
@keyframes pulse{0%,100%{opacity:.35}50%{opacity:1}}
@media (prefers-reduced-motion:reduce){.network circle.bright{animation:none}}
.pitch{position:relative;max-width:480px}
.pitch h2{margin:0;font:600 54px/1.04 var(--serif);letter-spacing:-.02em;text-wrap:balance;color:#fff}
.pitch em{color:var(--navy-accent)}
.pitch ul{margin:36px 0 0;padding:0;list-style:none}
.pitch li{position:relative;margin:0 0 20px;padding-left:30px;line-height:1.5}
.pitch li::before{content:"";position:absolute;top:7px;left:2px;width:10px;height:10px;border-radius:50%;background:var(--navy-accent);box-shadow:0 0 0 5px rgba(143,176,255,.18)}
.pitch strong{display:block;font-size:17px;font-weight:700;color:#fff}
main{flex:1 1 48%;display:flex;align-items:center;justify-content:center;padding:40px 24px}
.card{width:100%;max-width:440px;padding:36px;border-radius:18px;border:1px solid rgb(0 0 0/.1);background:#fff;box-shadow:0 24px 60px -28px rgba(10,23,48,.35)}
@media (max-width:960px){
.layout{display:block}
.panel{display:block;padding:28px 24px 84px}
.network{-webkit-mask-image:linear-gradient(90deg,#000,rgba(0,0,0,.12) 25%,rgba(0,0,0,.12) 75%,#000);mask-image:linear-gradient(90deg,#000,rgba(0,0,0,.12) 25%,rgba(0,0,0,.12) 75%,#000)}
.pitch{margin:0 auto}
.pitch h2{font-size:34px;text-align:center}
.pitch ul{display:none}
main{position:relative;margin-top:-56px;padding:0 16px 40px}}
@media (max-width:600px){.card{padding:28px 22px}}
h1{margin:0;font:600 32px/1.2 var(--serif);color:var(--ink)}
.lede{margin:6px 0 20px;color:var(--ink3);font-size:16px;line-height:1.4}
.sr{position:absolute;width:1px;height:1px;margin:-1px;overflow:hidden;clip-path:inset(50%);white-space:nowrap}
input{display:block;width:100%;height:50px;margin:0 0 12px;padding:0 16px;font:16px var(--sans);color:inherit;background:#fff;border:1px solid rgb(0 0 0/.25);border-radius:10px}
input:focus{outline:none;border-color:var(--blue);box-shadow:0 0 0 3px rgba(31,95,255,.2)}
input::placeholder{color:#767b85}
button:focus-visible,a:focus-visible{outline:3px solid #5b8cff;outline-offset:2px}
button{width:100%;height:50px;margin:12px 0 8px;border:0;border-radius:25px;background:var(--blue);color:#fff;font:700 17px var(--sans);cursor:pointer}
button:hover{opacity:.9}
button[disabled]{opacity:.7;cursor:progress}
.error{margin:4px 0 0;color:#a3122a;font-weight:600}
.error:empty{display:none}
.hint{margin:-4px 0 12px;color:var(--ink3);font-size:.9rem}
.links{display:flex;justify-content:space-between;gap:12px;margin-top:12px}
.links a{display:inline-flex;align-items:center;min-height:44px;color:var(--blue6);font-size:15px;font-weight:600;text-decoration:none}
.links a:hover{text-decoration:underline}
[hidden]{display:none!important}
`;

// The open ring from osaidefense.org, for navy backgrounds.
const logo = `<svg width="32" height="32" viewBox="0 0 40 40" aria-hidden="true"><path d="M20 4.5a15.5 15.5 0 1 1-13.4 7.7" fill="none" stroke="currentColor" stroke-width="3.2" stroke-linecap="round"/><circle cx="6.6" cy="12.2" r="3.1" fill="#5b8cff"/><circle cx="20" cy="20" r="4.2" fill="currentColor"/><circle cx="12.3" cy="5.9" r="1.7" fill="#5b8cff"/></svg>`;

const bar = `<header class="community-bar"><div class="community-bar__inner"><a class="brand" href="https://osaid.io/" aria-label="OSAI Defense main site">${logo}<span><b>OSAI</b><i>Defense</i></span></a><nav aria-label="OSAI Defense sites">${
  sites.map(([href, label]) => `<a href="${href}">${label}</a>`).join("")
}</nav></div></header>`;

// The open network from osaidefense.org's front page, as on the forum's sign-in
// page: a fixed, scattered grid of points with a few links between neighbours.
const network = (() => {
  const width = 800, height = 900, columns = 8, rows = 9;
  const nodes = Array.from({ length: columns * rows }, (_, i) => {
    const nudge = (seed) => (((i * seed) % 97) / 97) - 0.5;
    return {
      x: Math.round(((i % columns) + 0.5 + nudge(37) * 0.8) * (width / columns)),
      y: Math.round((Math.floor(i / columns) + 0.5 + nudge(61) * 0.8) * (height / rows)),
      r: 2.5 + (i % 3), bright: i % 11 === 4, delay: (i % 7) * 0.6,
    };
  });
  const links = nodes.flatMap((node, i) => [
    ...((i % columns) < columns - 1 && i % 5 !== 0 ? [[node, nodes[i + 1]]] : []),
    ...(i + columns < nodes.length && i % 3 !== 0 ? [[node, nodes[i + columns]]] : []),
  ]);
  return `<svg class="network" viewBox="0 0 ${width} ${height}" preserveAspectRatio="xMidYMid slice" aria-hidden="true"><g>${
    links.map(([a, b]) => `<line x1="${a.x}" y1="${a.y}" x2="${b.x}" y2="${b.y}"/>`).join("")}</g>${
    nodes.map((n) => `<circle cx="${n.x}" cy="${n.y}" r="${n.r}"${n.bright ? ` class="bright" style="animation-delay:${n.delay}s"` : ""}/>`).join("")}</svg>`;
})();

const pitch = `<section class="panel">${network}<div class="pitch">
<h2>Have your say on <em>open models</em></h2>
<ul>
<li><strong>Join the conversation</strong>Ask questions, share what you know and vote on the best ideas.</li>
<li><strong>Follow the bills</strong>Talk through what Congress and the states are planning, with links to the real text.</li>
<li><strong>Help write the wiki</strong>Turn what we learn into pages anyone can use.</li>
</ul></div></section>`;

const ledes = {
  signin: "One account for the OSAI Defense website, forum and chat.",
  signup: "It's free, and one account works on the website, forum and chat. Your username is public.",
};

export const formPolicy = [
  "default-src 'none'", "script-src 'self'", "style-src 'unsafe-inline'", "font-src 'self'",
  "connect-src 'self'", "img-src 'self' data:", "form-action 'self'", "frame-ancestors 'none'", "base-uri 'none'",
].join("; ");

// mode: "signin" or "signup"; the same document serves both and toggles in place.
export function formPage(mode) {
  const signup = mode === "signup";
  return `<!doctype html>
<html lang="en" data-mode="${signup ? "signup" : "signin"}"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>${signup ? "Create your account" : "Sign in"} · OSAI Defense</title>
<link rel="icon" href="/sso/favicon.svg" type="image/svg+xml">
<link rel="preload" href="/sso/v2/fonts/public-sans.woff2" as="font" type="font/woff2" crossorigin>
<link rel="preload" href="/sso/v2/fonts/source-serif-4.woff2" as="font" type="font/woff2" crossorigin>
<style>${css}</style></head>
<body>${bar}
<div class="layout">${pitch}
<main><div class="card">
<h1 id="title">${signup ? "Create your account" : "Sign in"}</h1>
<p class="lede" id="lede">${ledes[signup ? "signup" : "signin"]}</p>
<form id="form" method="post" action="/sso/v2/${signup ? "signup" : "signin"}" novalidate>
<div data-for="signup"${signup ? "" : " hidden"}><label class="sr" for="email">Email</label>
<input id="email" name="email" type="email" autocomplete="email" inputmode="email" placeholder="Email"></div>
<div data-for="signin"${signup ? " hidden" : ""}><label class="sr" for="login">Email or username</label>
<input id="login" name="login" autocomplete="username" autocapitalize="none" spellcheck="false" placeholder="Email or username"></div>
<div data-for="signup"${signup ? "" : " hidden"}><label class="sr" for="username">Username</label>
<input id="username" name="username" autocomplete="username" autocapitalize="none" spellcheck="false" placeholder="Username"></div>
<label class="sr" for="password">Password</label>
<input id="password" name="password" type="password" autocomplete="${signup ? "new-password" : "current-password"}" placeholder="${signup ? "Create a password" : "Password"}">
<div id="mfa" hidden><label class="sr" for="token">Authentication code</label>
<input id="token" name="token" inputmode="numeric" autocomplete="one-time-code" aria-describedby="token-hint" placeholder="Authentication code">
<p class="hint" id="token-hint">Enter the code from your authenticator app.</p></div>
<button id="submit" type="submit" disabled>${signup ? "Create account" : "Sign in"}</button>
<p class="error" id="error" role="alert" aria-live="assertive"></p>
</form>
<div class="links">
<a href="#" data-mode="signup" data-for="signin"${signup ? " hidden" : ""}>Create an account</a>
<a href="#" data-mode="signin" data-for="signup"${signup ? "" : " hidden"}>Sign in instead</a>
<a href="/reset_password">Forgot password?</a>
</div>
</div></main></div>
<script src="/sso/v2/form.js?v=${assetRevision}" defer></script>
</body></html>`;
}

export const formScript = `(function () {
  var q = new URLSearchParams(location.search);
  var ret = q.get('return') || '/';
  // A fragment on the page that sent the browser here (e.g. /login#x) rides
  // along the redirects but never reaches the server: keep it on the return.
  if (location.hash && ret.indexOf('#') < 0) { ret += location.hash; }
  var form = document.getElementById('form');
  var error = document.getElementById('error');
  var submit = document.getElementById('submit');
  var $ = function (id) { return document.getElementById(id); };
  var mode = document.documentElement.dataset.mode;
  if (q.get('extra') === 'expired') { error.textContent = 'Your session expired. Please sign in again.'; }

  function setMode(next) {
    mode = next;
    document.documentElement.dataset.mode = next;
    var signup = next === 'signup';
    document.querySelectorAll('[data-for]').forEach(function (el) { el.hidden = el.dataset.for !== next; });
    $('mfa').hidden = true;
    $('title').textContent = signup ? 'Create your account' : 'Sign in';
    $('lede').textContent = ${JSON.stringify(ledes)}[next];
    submit.textContent = signup ? 'Create account' : 'Sign in';
    $('password').autocomplete = signup ? 'new-password' : 'current-password';
    $('password').placeholder = signup ? 'Create a password' : 'Password';
    document.title = (signup ? 'Create your account' : 'Sign in') + ' \\u00b7 OSAI Defense';
    error.textContent = '';
    if (signup && !$('email').value && $('login').value.indexOf('@') > 0) { $('email').value = $('login').value; }
    if (!signup && !$('login').value) { $('login').value = $('email').value; }
    history.replaceState(null, '', '/sso/v2/' + next + location.search + location.hash);
    form.action = '/sso/v2/' + next;
    (signup ? $('email') : $('login')).focus();
  }
  document.querySelectorAll('a[data-mode]').forEach(function (a) {
    a.addEventListener('click', function (e) { e.preventDefault(); setMode(a.dataset.mode); });
  });

  function post(path, body, extra) {
    var headers = {'Content-Type': 'application/json', 'X-Requested-With': 'XMLHttpRequest'};
    for (var name in extra) { headers[name] = extra[name]; }
    return fetch(path, {
      method: 'POST', credentials: 'same-origin', headers: headers, body: JSON.stringify(body)
    }).then(function (r) {
      var next = r.headers.get('X-OSAI-Continue');
      return r.json().catch(function () { return {}; }).then(function (d) { return {ok: r.ok, d: d, next: next}; });
    });
  }
  function done() { location.replace('/sso/v2/signin?return=' + encodeURIComponent(ret)); }
  function explain(d) {
    switch (d.id) {
      case 'mfa.validate_token.authenticate.app_error':
        if ($('mfa').hidden) { $('mfa').hidden = false; $('token').focus(); return ''; }
        return 'That code did not work. Try the current one.';
      case 'api.user.login.not_verified.app_error': return 'Please verify your email address first; check your inbox.';
      case 'api.user.login.inactive.app_error': return 'This account is deactivated.';
      case 'api.user.check_user_password.invalid.app_error':
      case 'api.user.login.invalid_credentials_email_username':
      case 'store.sql_user.get_for_login.app_error':
        return 'That email or username and password do not match.';
    }
    return d.message || 'Something went wrong. Please try again.';
  }
  function login(id) {
    var body = {login_id: id, password: $('password').value};
    if (!$('mfa').hidden) { body.token = $('token').value.trim(); }
    // The edge answers a successful login with the checked return, saving a step.
    var encoded = encodeURIComponent(ret);
    return post('/api/v4/users/login', body, encoded.length <= 6144 ? {'X-OSAI-Return': encoded} : {}).then(function (r) {
      if (r.ok) { if (r.next) { location.replace(r.next); } else { done(); } return true; }
      error.textContent = explain(r.d);
      return false;
    });
  }
  form.addEventListener('submit', function (e) {
    e.preventDefault();
    error.textContent = '';
    submit.disabled = true;
    var step;
    if (mode === 'signup') {
      var email = $('email').value.trim();
      step = post('/api/v4/users', {email: email, username: $('username').value.trim(), password: $('password').value})
        .then(function (r) {
          if (!r.ok) { error.textContent = explain(r.d); return false; }
          // The account exists now: any retry is a sign-in, never a second signup.
          $('login').value = email;
          return login(email).catch(function () {
            error.textContent = 'Could not reach the server to sign you in. Please try again.';
            return false;
          }).then(function (ok) {
            if (!ok) {
              var why = error.textContent;
              var mfa = !$('mfa').hidden;
              setMode('signin');
              $('mfa').hidden = !mfa;
              error.textContent = 'Your account was created. ' + (why || 'Enter your authentication code to sign in.');
              (mfa ? $('token') : $('password')).focus();
            }
            return ok;
          });
        });
    } else {
      step = login($('login').value.trim());
    }
    step.catch(function () { error.textContent = 'Could not reach the server. Please try again.'; return false; })
      .then(function (ok) { if (!ok) { submit.disabled = false; } });
  });
  // Handlers are installed: enable submitting and tell tests.
  submit.disabled = false;
  document.documentElement.dataset.ready = '1';
}());
`;

// Runs first on every Mattermost page: the app's in-page moves to its own
// login and signup routes go to the one shared screen, keeping redirect_to.
// (Full page loads of those routes are redirected by formRedirect.) It also
// hands the SSO plugin's webapp the sites for its bar.
export const navScript = `(function () {
  window.osaiSharedAuth = {sites: ${JSON.stringify(sites.map(([href, label]) => [href, label.replace("&amp;", "&")]))}};
  var modes = {'/login': 'signin', '/signup_user_complete': 'signup'};
  function target(raw) {
    var url = new URL(raw, location.href);
    var mode = modes[url.pathname.replace(/\\/$/, '')];
    if (!mode || url.origin !== location.origin) { return null; }
    var to = url.searchParams.get('redirect_to') || '/';
    if (!/^\\/(?![\\/\\\\])/.test(to)) { to = '/'; }
    var extra = url.searchParams.get('extra') === 'expired' ? '&extra=expired' : '';
    // Mattermost's redirect_to drops the page's fragment; the form keeps it.
    return '/sso/v2/' + mode + '?return=' + encodeURIComponent(location.origin + to) + extra + location.hash;
  }
  ['pushState', 'replaceState'].forEach(function (name) {
    var original = history[name];
    history[name] = function (state, title, url) {
      var next = url == null ? null : target(String(url));
      if (next) { location.replace(next); return; }
      return original.apply(this, arguments);
    };
  });
}());
`;

// Mattermost's /login?redirect_to=... and /signup_user_complete as an HTTP redirect.
export function formRedirect(url) {
  const mode = url.pathname === "/signup_user_complete" ? "signup" : "signin";
  let to = url.searchParams.get("redirect_to") || "/";
  if (!/^\/(?![/\\])/.test(to)) to = "/";
  const extra = url.searchParams.get("extra") === "expired" ? "&extra=expired" : "";
  return `/sso/v2/${mode}?return=${encodeURIComponent(url.origin + to)}${extra}`;
}
