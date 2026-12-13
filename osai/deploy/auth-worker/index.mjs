const provider = "https://mm.osaid.io";
const routes = new Set(["/sso/signin", "/sso/signup", "/sso/signout", "/sso/account"]);
const privacyHeaders = { "Cache-Control": "no-store", "Referrer-Policy": "no-referrer" };

export default {
  fetch(request) {
    const url = new URL(request.url);
    if (url.origin !== "https://auth.osaid.io" || (url.pathname !== "/" && !routes.has(url.pathname))) {
      return new Response(null, { status: 404, headers: privacyHeaders });
    }
    if (request.method !== "GET" && request.method !== "HEAD") {
      return new Response(null, { status: 405, headers: { ...privacyHeaders, Allow: "GET, HEAD" } });
    }
    const destination = url.pathname === "/"
      ? "/sso/account"
      : provider + "/sso/v2/" + url.pathname.slice("/sso/".length);
    return new Response(null, {
      status: 302,
      headers: { ...privacyHeaders, Location: destination + url.search },
    });
  },
};
