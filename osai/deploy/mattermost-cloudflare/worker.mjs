import { DurableObject } from "cloudflare:workers";
import { lifecycleStep } from "./lifecycle.mjs";
import { waitForReadiness } from "./readiness.mjs";
import { edgeCacheable, edgeStorable, routeRequest } from "./route.mjs";
import publicSans from "../../plugins/sso/server/assets/fonts/public-sans-latin-wght-normal.woff2";
import sourceSerif from "../../plugins/sso/server/assets/fonts/source-serif-4-latin-opsz-normal.woff2";

const portNumber = 8065;
const inactivityTimeout = 6 * 60 * 60 * 1000;
// The keep-warm alarm re-arms that idle timeout well before it can run out.
const keepWarmEvery = 60 * 60 * 1000;
// The Durable Object that runs Mattermost. Every object that has ever run it
// is listed: the current one starts a container only when all the others
// report none, so two Mattermost processes never run at once. A location hint
// only places an object on its first use, and only as a best effort.
const primary = "primary-enam";
const locationHints = { "primary-enam": "enam" };
const objectNames = ["primary", "primary-enam"];
const objectStub = (namespace, name) =>
  namespace.getByName(name, locationHints[name] ? { locationHint: locationHints[name] } : undefined);
// Change whenever the image changes (plugins, Mattermost, start.go).
const imageRelease = "sso-1.2.0+reader-1.2.2+live-grants+sites-bar.2+edge-static+splash-ready";

function paused(state, why) {
  return new Response(why, {
    status: 503,
    headers: { "Cache-Control": "no-store", "Retry-After": "30", ...(state ? { "X-OSAI-Container": state } : {}) },
  });
}

export class MattermostContainer extends DurableObject {
  starting;
  stopping;
  signalled = false;
  stopFailed = false;
  inflight = 0;
  ready = false;
  stored;
  pausedFor;
  loaded = false;

  constructor(ctx, env) {
    super(ctx, env);
    // A restarted object (after a deploy, say) has no idle timeout: restore it
    // before anything else runs, but only for this release's running container.
    ctx.blockConcurrencyWhile(() => this.keepWarm().catch((error) => {
      console.error("Mattermost keep-warm could not be restored", String(error));
    }));
  }

  async step() {
    if (!this.loaded) {
      // Only this object writes these keys, so one read per object suffices.
      const saved = await this.ctx.storage.get(["release", "pausedFor"]);
      this.stored = saved.get("release");
      this.pausedFor = saved.get("pausedFor");
      this.loaded = true;
    }
    return lifecycleStep({
      maintenance: this.env.OSAI_MM_MAINTENANCE === "1",
      running: this.ctx.container.running,
      stored: this.stored,
      pausedFor: this.pausedFor,
      release: imageRelease,
    });
  }

  // Keeps the one running container of this release warm: re-arms its idle
  // timeout and checks again within the hour. A pause, another release or a
  // stopped container ends the chain; this never starts or stops a container.
  async keepWarm() {
    if (await this.step() !== "serve") {
      await this.ctx.storage.deleteAlarm();
      return;
    }
    await this.ctx.container.setInactivityTimeout(inactivityTimeout);
    await this.ctx.storage.setAlarm(Date.now() + keepWarmEvery);
  }

  async alarm() {
    await this.keepWarm();
  }

  // Asked by the object about to start a container: is this one running?
  async containerRunning() {
    return this.ctx.container.running;
  }

  async othersStopped() {
    for (const name of objectNames) {
      if (this.env.MATTERMOST.idFromName(name).equals(this.ctx.id)) continue;
      if (await objectStub(this.env.MATTERMOST, name).containerRunning() !== false) return false;
    }
    return true;
  }

  async fetch(request) {
    const container = this.ctx.container;
    const step = await this.step();
    if (step === "stop" || step === "stopped") {
      // The release pause: admit nothing and ask Mattermost to exit. Never
      // start, destroy or kill anything.
      const state = step === "stopped" ? "stopped" : this.stopFailed ? "stop-failed" : "running";
      if (step === "stop") {
        this.stopping ??= this.stop().finally(() => { this.stopping = undefined; });
      } else if (this.pausedFor !== imageRelease) {
        // This release's pause saw no container: it alone may start one.
        await this.ctx.storage.put("pausedFor", imageRelease);
        this.pausedFor = imageRelease;
      }
      return paused(state, "Mattermost is paused for a release");
    }
    if (step === "mismatch") {
      console.error("release mismatch: pause required", { running: container.running, started: this.stored ?? null, worker: imageRelease });
      return paused(null, "Mattermost temporarily unavailable");
    }
    if (step === "start" || !this.ready) {
      this.starting ??= this.startAndCheck().finally(() => { this.starting = undefined; });
      await this.starting;
    }

    const url = new URL(request.url);
    url.protocol = "http:";
    this.inflight++;
    try {
      return await container.getTcpPort(portNumber).fetch(new Request(url, request));
    } finally {
      this.inflight--;
    }
  }

  // One graceful signal per object, shared by every paused request. It waits
  // until this object's forwards have their response headers (it cannot see
  // requests of an earlier deployment); Mattermost's graceful shutdown owns
  // the work still in progress. A failure is logged and reported in
  // X-OSAI-Container, and the next paused request tries again.
  async stop() {
    try {
      this.stopFailed = false;
      while (this.inflight > 0) await scheduler.wait(100);
      const container = this.ctx.container;
      if (this.signalled || !container.running) return;
      const exited = container.monitor();
      container.signal(15);
      this.signalled = true;
      console.log("Mattermost container asked to exit (SIGTERM)");
      exited.then(
        () => console.log("Mattermost container exited"),
        (error) => console.error("Mattermost container exited with an error", String(error)),
      );
    } catch (error) {
      this.stopFailed = true;
      console.error("Mattermost pause could not signal the container", String(error));
    }
  }

  async startAndCheck() {
    this.ready = false;
    const container = this.ctx.container;
    if (!container.running) {
      if (!await this.othersStopped()) {
        console.error("another Mattermost object still runs a container: pause it first");
        throw new Error("another Mattermost object still runs a container");
      }
      await this.ctx.storage.put("release", imageRelease);
      this.stored = imageRelease;
      await this.ctx.storage.delete("pausedFor");
      this.pausedFor = undefined;
      container.start({
        image: container.images.base,
        instance: "basic",
        enableInternet: true,
        env: {
          OSAI_MM_CONFIG_JSON: this.env.OSAI_MM_CONFIG_JSON,
          // The only owner of these settings (environment overrides the
          // config): signing in lands on the page itself, with no "Where would
          // you like to view this?" chooser, welcome checklist or tour.
          MM_SERVICESETTINGS_ENABLEDESKTOPLANDINGPAGE: "false",
          MM_SERVICESETTINGS_ENABLEONBOARDINGFLOW: "false",
          MM_SERVICESETTINGS_ENABLETUTORIAL: "false",
          ...(this.env.OSAI_MM_POSTGRES_CA_PEM
            ? { OSAI_MM_POSTGRES_CA_PEM: this.env.OSAI_MM_POSTGRES_CA_PEM }
            : {}),
        },
      });
    }
    await container.setInactivityTimeout(inactivityTimeout);

    const upstream = new URL(this.env.OSAI_MM_ORIGIN);
    upstream.protocol = "http:";
    const port = container.getTcpPort(portNumber);
    await waitForReadiness(port, upstream);
    this.ready = true;
    await this.ctx.storage.setAlarm(Date.now() + keepWarmEvery);
  }
}

export default {
  async fetch(request, env, ctx) {
    const cacheable = edgeCacheable(request, env);
    if (cacheable) {
      const hit = await caches.default.match(request);
      if (hit) return hit;
    }
    const response = await routeRequest(
      request, env, (upstream) => objectStub(env.MATTERMOST, primary).fetch(upstream),
      { publicSans, sourceSerif }, (promise) => ctx.waitUntil(promise),
    );
    if (cacheable && edgeStorable(response)) ctx.waitUntil(caches.default.put(request, response.clone()));
    return response;
  },
};
