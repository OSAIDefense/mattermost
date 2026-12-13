import assert from "node:assert/strict";
import { test } from "node:test";

import worker from "./index.mjs";

test("GET and HEAD enter only the fixed provider operations", async () => {
  const query = "?return=https%3A%2F%2Fforum.osaid.io%2Fposts%2F1%3Fq%3D%252B%23latest";
  for (const method of ["GET", "HEAD"]) {
    for (const action of ["signin", "signup", "signout", "account"]) {
      const response = worker.fetch(new Request("https://auth.osaid.io/sso/" + action + query, { method }));
      assert.equal(response.status, 302);
      assert.equal(response.headers.get("location"), "https://mm.osaid.io/sso/v2/" + action + query);
      assert.equal(response.headers.get("cache-control"), "no-store");
      assert.equal(response.headers.get("referrer-policy"), "no-referrer");
      assert.equal(await response.text(), "");
    }
  }
  assert.equal(worker.fetch(new Request("https://auth.osaid.io/" + query)).headers.get("location"), "/sso/account" + query);
});

test("rejects extra paths, host aliases, and write methods", () => {
  for (const target of ["/oauth/authorize", "/sso/signin/", "/sso/%73ignin", "/sso/v2/signin"]) {
    assert.equal(worker.fetch(new Request("https://auth.osaid.io" + target)).status, 404);
  }
  assert.equal(worker.fetch(new Request("https://unrelated.test/sso/signin")).status, 404);
  const post = worker.fetch(new Request("https://auth.osaid.io/sso/signout", { method: "POST" }));
  assert.equal(post.status, 405);
  assert.equal(post.headers.get("allow"), "GET, HEAD");
});
