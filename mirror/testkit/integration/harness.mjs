// Shared harness for the opt-in integration suites: fake Rocky (../fake-upstream) <- real gateway
// binary <- real production webapp <- Chromium. Nothing here touches the network beyond 127.0.0.1.
import assert from 'node:assert/strict';
import {spawn, spawnSync} from 'node:child_process';
import fs from 'node:fs';
import http from 'node:http';
import {createRequire} from 'node:module';
import path from 'node:path';
import readline from 'node:readline';
import {fileURLToPath} from 'node:url';

const HERE = path.dirname(fileURLToPath(import.meta.url));
const REPO = path.resolve(HERE, '../../..');
export const ENABLED = process.env.MIRROR_IT === '1';

export const REVALIDATE_S = 2;
export const FORBIDDEN = ['CANARY_', 'zzleak', 'canaryreader'];

// The current stack and everything any browser received. bootStack replaces fake, gw and world.
export const S = {procs: [], captured: [], pages: [], fake: null, gw: null, world: null, browser: null, token: null};

function required(file, what) {
    if (!fs.existsSync(file)) {
        throw new Error(`${what} not found at ${file}`);
    }
    return file;
}

async function startProcess(cmd, args, readyRe) {
    const p = spawn(cmd, args, {stdio: ['ignore', 'pipe', 'pipe']});
    S.procs.push(p);
    const lines = [];
    const rl = readline.createInterface({input: p.stdout});
    const rlErr = readline.createInterface({input: p.stderr});
    return new Promise((resolve, reject) => {
        const timer = setTimeout(() => reject(new Error(`${cmd} not ready in 20 s:\n${lines.join('\n')}`)), 20000);
        const onLine = (line) => {
            lines.push(line);
            const m = readyRe.exec(line);
            if (m) {
                clearTimeout(timer);
                resolve({p, m, lines});
            }
        };
        rl.on('line', onLine);
        rlErr.on('line', onLine);
        p.on('exit', (code) => reject(new Error(`${cmd} exited ${code}:\n${lines.join('\n')}`)));
        p.on('error', (e) => reject(new Error(`${cmd} did not start: ${e.message}`)));
    });
}

export const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

export async function until(what, fn, ms = 8000) {
    const end = Date.now() + ms;
    let last;
    while (Date.now() < end) {
        try {
            last = await fn();
            if (last) {
                return last;
            }
        } catch (e) {
            last = e;
        }
        await sleep(100);
    }
    throw new Error(`timed out after ${ms} ms waiting for: ${what} (last: ${last})`);
}

export async function ctl(route, body) {
    const r = await fetch(`http://127.0.0.1:${S.fake.control}${route}`, body ? {method: 'POST', body: JSON.stringify(body)} : {});
    const j = await r.json();
    if (!r.ok) {
        throw new Error(`fake control ${route}: ${JSON.stringify(j)}`);
    }
    return j;
}

export const mutate = (b) => ctl('/mutate', b);
export const upstreamLog = (since = 0) => ctl(`/requests?since=${since}`);
export const ID = (name) => S.world.named[name];

// Raw request to the gateway; the path is sent verbatim (no URL normalisation).
export function gwRaw(method, rawPath, body, headers = {}) {
    return new Promise((resolve, reject) => {
        const req = http.request({host: '127.0.0.1', port: S.gw.port, method, path: rawPath,
            headers: {'Content-Type': 'application/json', ...headers}}, (res) => {
            const chunks = [];
            res.on('data', (c) => chunks.push(c));
            res.on('end', () => {
                const text = Buffer.concat(chunks).toString('utf8');
                S.captured.push({where: `raw ${method} ${rawPath}`, text: text + JSON.stringify(res.headers)});
                resolve({status: res.statusCode, text, headers: res.headers});
            });
        });
        req.on('error', reject);
        req.end(body === undefined ? undefined : JSON.stringify(body));
    });
}

export const health = async () => JSON.parse((await gwRaw('GET', '/healthz')).text);

// Plain pass-through of the browser websocket to the gateway.
function passThrough(ws, server) {
    ws.onMessage((m) => server.send(m));
    server.onMessage((m) => ws.send(m));
}

// A browser page on the mirror with every API body, response header and websocket frame captured,
// and a handle to cut its websocket. setup(page) runs before navigation (e.g. test-only routes);
// wire(ws, server) replaces the plain websocket pass-through; ready(page) replaces the Town Square
// landing check.
export async function openMirror({mobile = false, url = '/', setup, wire = passThrough, ready, viewport} = {}) {
    const context = await S.browser.newContext(mobile ?
        {viewport: viewport || {width: 390, height: 844}, deviceScaleFactor: 3, isMobile: true, hasTouch: true,
            userAgent: 'Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Mobile/15E148 Safari/604.1'} :
        {viewport: {width: 1280, height: 1400}});
    const page = await context.newPage();
    const sockets = new Set();
    const consoleErrors = [];
    page.on('console', (m) => m.type() === 'error' && consoleErrors.push(m.text()));
    page.on('response', async (r) => {
        const u = r.url();
        S.captured.push({where: `headers ${u}`, text: JSON.stringify(await r.allHeaders())});
        if (new URL(u).pathname.startsWith('/api/') || r.request().resourceType() === 'document') {
            S.captured.push({where: u, text: await r.text().catch(() => '')});
        }
    });
    await page.routeWebSocket(/\/api\/v4\/websocket/, (ws) => {
        const server = ws.connectToServer();
        sockets.add(ws);
        const capture = {
            onMessage: (fn) => server.onMessage((m) => {
                S.captured.push({where: 'ws frame', text: String(m)});
                fn(m);
            }),
            send: (m) => server.send(m),
        };
        wire(ws, capture);
        ws.onClose((code, reason) => {
            sockets.delete(ws);
            server.close({code, reason});
        });
        server.onClose((code, reason) => {
            sockets.delete(ws);
            ws.close({code, reason});
        });
    });
    await setup?.(page);
    await page.goto(`http://127.0.0.1:${S.gw.port}${url}`);
    await (ready ? ready(page) : (async () => {
        await until('mirror lands on Town Square', () => page.url().includes('/osai/channels/town-square'));
        await page.locator(`#postMessageText_${ID('threadT')}`).waitFor({timeout: 15000});
    })());
    const m = {page, context, consoleErrors,
        dropSocket: async () => {
            for (const ws of [...sockets]) {
                await ws.close({code: 1006, reason: 'test drop'}).catch(() => ws.close());
            }
        }};
    S.pages.push(m);
    return m;
}

// Screenshots for human review, only when MIRROR_SHOT_DIR is set.
export async function shot(page, name) {
    if (process.env.MIRROR_SHOT_DIR) {
        await page.screenshot({path: path.join(process.env.MIRROR_SHOT_DIR, `${name}.png`)});
    }
}

export const msgText = (page, id) => page.locator(`#postMessageText_${id}`).innerText({timeout: 1000}).catch(() => '');
export const count = (page, sel) => page.locator(sel).count();
export const replyButton = (page, id) => page.locator(`[id="post_${id}"] .ReplyButton`);

export async function expectReplies(page, rootName) {
    const root = await ctl(`/post?id=${rootName}`);
    const want = root.reply_count === 1 ? '1 reply' : `${root.reply_count} replies`;
    await until(`${rootName} footer shows "${want}"`, async () =>
        (await replyButton(page, ID(rootName)).innerText({timeout: 500}).catch(() => '')).includes(want));
}

export async function openThread(page, rootName) {
    await replyButton(page, ID(rootName)).click();
    await page.locator('#rhsContainer').waitFor({timeout: 5000});
    await until('thread replies in RHS', async () => (await count(page, '[id^="rhsPostMessageText_"]')) > 0);
}

// Boots a fake Rocky (with extra CLI args) and a gateway on it, and makes them the current stack.
export async function bootStack(fakeArgs = []) {
    const webapp = process.env.MIRROR_WEBAPP_DIR;
    assert.ok(webapp, 'MIRROR_WEBAPP_DIR must point at the mirror production build (channels/dist)');
    required(path.join(webapp, 'root.html'), 'webapp build');
    const bin = required(process.env.MIRROR_GATEWAY_BIN || path.join(REPO, 'mirror/gateway/osai-mirror-gateway'), 'gateway binary');

    const dir = fs.mkdtempSync(path.join(process.env.TMPDIR || '/tmp', 'mirror-it-'));
    fs.writeFileSync(path.join(dir, 'token'), S.token, {mode: 0o600});
    const f = await startProcess('node', [path.join(HERE, '../fake-upstream/server.js'), '--token-file', path.join(dir, 'token'),
        ...fakeArgs], /^\{"api".*\}$/);
    S.fake = JSON.parse(f.m[0]);
    S.world = await ctl('/world');

    const port = await new Promise((r) => {
        const s = http.createServer().listen(0, '127.0.0.1', () => {
            const p = s.address().port;
            s.close(() => r(p));
        });
    });
    const config = {listen: `127.0.0.1:${port}`, upstream_url: `http://127.0.0.1:${S.fake.api}`,
        upstream_ws_url: `ws://127.0.0.1:${S.fake.ws}`, team_name: 'osai', channel_name: 'town-square',
        team_id: S.world.teams.osai, channel_id: S.world.channels['town-square'],
        web_channel_name: 'web', web_channel_id: S.world.channels.web, web_readmit_s: 1,
        webapp_dir: webapp, token_file: path.join(dir, 'token'), reconnect_min_ms: 50, reconnect_max_ms: 200,
        revalidate_s: REVALIDATE_S, upstream_rps: 1000};
    fs.writeFileSync(path.join(dir, 'config.json'), JSON.stringify(config));
    const g = await startProcess(bin, ['-config', path.join(dir, 'config.json')], /listening on/);
    S.gw = {port, bin, config: path.join(dir, 'config.json'), proc: g.p};
    await until('gateway healthy', async () => (await health()).status === 'ok', 15000);
    return {procs: [f.p, g.p]};
}

// Replaces the running gateway on the same port, as a release switch does: a previous single-channel
// gateway build (MIRROR_LEGACY_GATEWAY_BIN, config without the web_* keys it rejects) or, with legacy false,
// the gateway under test again.
export async function swapGateway(legacy) {
    const old = S.gw.proc;
    if (old.pid !== undefined && old.exitCode === null && old.signalCode === null) { // a failed earlier swap leaves it already gone
        await new Promise((r) => {
            old.once('exit', r);
            old.kill('SIGTERM');
        });
    }
    const config = JSON.parse(fs.readFileSync(S.gw.config, 'utf8'));
    let bin = S.gw.bin;
    let file = S.gw.config;
    if (legacy) {
        bin = required(process.env.MIRROR_LEGACY_GATEWAY_BIN || '', 'previous single-channel gateway (MIRROR_LEGACY_GATEWAY_BIN)');
        for (const k of Object.keys(config).filter((k) => k.startsWith('web_'))) {
            delete config[k];
        }
        file = `${S.gw.config}.legacy`;
        fs.writeFileSync(file, JSON.stringify(config));
    }
    const g = await startProcess(bin, ['-config', file], /listening on/);
    S.gw.proc = g.p;
    await until('gateway healthy', async () => (await health()).status === 'ok', 15000);
}

// The gateway's -check against the current fake: {status, out}.
export function gatewayCheck() {
    const r = spawnSync(S.gw.bin, ['-check', '-config', S.gw.config], {encoding: 'utf8', timeout: 20000});
    return {status: r.status, out: `${r.stdout}${r.stderr}`};
}

// Starts Chromium and the default stack; returns the teardown.
export async function startSuite() {
    const pwDir = process.env.MIRROR_PLAYWRIGHT_DIR;
    const req = createRequire(pwDir ? path.join(pwDir, 'node_modules', 'x.js') : import.meta.url);
    const {chromium} = req('playwright-core');
    S.token = `fixturetoken${Date.now()}`;
    FORBIDDEN.push(S.token);
    await bootStack();
    S.browser = await chromium.launch({headless: true});
}

export async function stopSuite() {
    await S.browser?.close();
    for (const p of S.procs) {
        p.kill('SIGTERM');
    }
}

export async function scrollBackTo(page, name, ms = 15000) {
    await until(`${name} loaded by scrolling up`, async () => {
        await page.locator('.post-list__dynamic').evaluate((el) => {
            el.scrollTop = 0;
        }).catch(() => page.mouse.wheel(0, -5000));
        return (await msgText(page, ID(name))).length > 0;
    }, ms);
}

// Nothing forbidden reached any browser, no Mattermost session cookie, and Rocky only saw GETs.
export async function assertNoLeaks() {
    for (const {context, page} of S.pages) {
        if (!page.isClosed()) {
            S.captured.push({where: 'localStorage', text: await page.evaluate(() => JSON.stringify(localStorage)).catch(() => '')});
        }
        const cookies = await context.cookies();
        assert.ok(!cookies.some((c) => /MMAUTHTOKEN|MMCSRF|MMUSERID/.test(c.name)), `no Mattermost session cookies: ${cookies.map((c) => c.name)}`);
    }
    const hits = [];
    for (const c of S.captured) {
        for (const f of FORBIDDEN) {
            if (c.text.includes(f)) {
                hits.push(`${f} in ${c.where}: ...${c.text.slice(Math.max(0, c.text.indexOf(f) - 60), c.text.indexOf(f) + 60)}...`);
            }
        }
        if (/set-cookie[^}]*MMAUTHTOKEN/i.test(c.text)) {
            hits.push(`upstream session cookie in ${c.where}`);
        }
    }
    assert.deepEqual(hits, [], 'forbidden data reached a browser');
    assert.deepEqual((await upstreamLog()).filter((r) => r.method !== 'GET'), [], 'Rocky saw a non-GET request');
}
