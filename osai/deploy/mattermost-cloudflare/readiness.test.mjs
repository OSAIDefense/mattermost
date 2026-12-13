import assert from "node:assert/strict";
import { setTimeout } from "node:timers/promises";
import test from "node:test";
import { waitForReadiness } from "./readiness.mjs";

globalThis.scheduler = { wait: (ms) => setTimeout(ms) };
const origin = new URL("http://mm.test");

test("startup waits for the server and both plugins", async () => {
  const calls = new Map();
  await waitForReadiness({
    fetch(url, { method }) {
      assert.equal(method, url.pathname.endsWith("/ping") ? "GET" : "HEAD");
      const count = (calls.get(url.pathname) ?? 0) + 1;
      calls.set(url.pathname, count);
      return new Response(null, { status: count === 1 ? 503 : 200 });
    },
  }, origin, 2_000);
  assert.deepEqual([...calls.values()], [2, 2, 2]);
});

test("each unavailable check independently blocks startup", async () => {
  for (const [path, name] of [
    ["ping", "Mattermost ping"], ["sso", "SSO plugin"], ["public-reader", "public-reader plugin"],
  ]) {
    await assert.rejects(waitForReadiness({
      fetch(url) {
        return new Response(null, { status: url.pathname.includes(path) ? 503 : 200 });
      },
    }, origin, 30), { message: "Mattermost startup readiness timed out: " + name });
  }
});
