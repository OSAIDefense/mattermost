import assert from "node:assert/strict";
import test from "node:test";
import { lifecycleStep } from "./lifecycle.mjs";

test("the Worker starts only a release a pause cleared and never replaces a container", () => {
  const step = (maintenance, running, stored, pausedFor) => lifecycleStep({ maintenance, running, stored, pausedFor, release: "r2" });
  assert.equal(step(true, true, "r1"), "stop");
  assert.equal(step(true, false, "r1"), "stopped", "paused: never start");
  assert.equal(step(false, false, "r1"), "mismatch", "old release stopped by itself, no pause: held");
  assert.equal(step(false, false, undefined), "mismatch", "fresh or unrecorded namespace: needs a pause");
  assert.equal(step(false, false, "r1", "r1"), "mismatch", "a pause for another release does not count");
  assert.equal(step(false, false, "r1", "r2"), "start", "this release's pause saw it stopped");
  assert.equal(step(false, false, undefined, "r2"), "start");
  assert.equal(step(false, false, "r2"), "start", "same release after idle");
  assert.equal(step(false, false, "r2", "r3"), "mismatch", "r3's pause stopped it: r2 needs its own pause to come back");
  assert.equal(step(false, true, "r2"), "serve");
  assert.equal(step(false, true, "r1", "r2"), "mismatch");
  assert.equal(step(false, true, undefined), "mismatch", "started before releases were recorded");
});
