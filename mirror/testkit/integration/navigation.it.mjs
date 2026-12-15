// Two pinned channels, General (town-square) and Web, through the real gateway on the fake Rocky.
// OPT-IN: runs only with MIRROR_IT=1 (same env as mirror.it.mjs). No browser-side routing: every
// channel, event and revocation comes from the fake Rocky through the gateway.
import assert from 'node:assert/strict';
import {after, before, describe, test} from 'node:test';

import {ENABLED, ID, REVALIDATE_S, S, assertNoLeaks, count, ctl, gatewayCheck, gwRaw, health, msgText, mutate,
    openMirror, openThread, replyButton, shot, sleep, startSuite, stopSuite, swapGateway, until, upstreamLog} from './harness.mjs';

const SIDEBAR = 'nav#mirror-channel-sidebar';
const TOGGLE = 'button#mirror-channel-toggle';
const UNAVAILABLE = /This (channel or )?message is unavailable\./;
const link = (name) => `#sidebarItem_${name}`;
const C = (key) => S.world.channels[key];

// Join the Conversation: a fixed public Rocky destination. Tests only ever reach it through page.route.
const JOIN = '#mirror-join-discussion';
const ROCKY = 'https://chat.rockylinux.org';
const noJoin = async (page) => (await count(page, JOIN)) === 0;

// Exactly one Join link, on screen, uncovered, below the timeline where the composer sits, as a plain
// same-tab link to ROCKY + path that sends no referrer.
async function expectJoin(page, path) {
    const want = `${ROCKY}${path}`;
    await until(`one Join link to ${path}`, async () => (await count(page, JOIN)) === 1 &&
        (await page.locator(JOIN).getAttribute('href')) === want);
    const j = await page.locator(JOIN).evaluate((e) => {
        const r = e.getBoundingClientRect();
        const hit = document.elementFromPoint(r.x + (r.width / 2), r.y + (r.height / 2));
        // A full-screen thread covers the channel timeline behind it.
        const view = e.closest('.read-only-mirror__thread');
        const overPost = [...document.querySelectorAll('.post')].some((p) => {
            if (p.closest('.read-only-mirror__thread') !== view) {
                return false;
            }
            const q = p.getBoundingClientRect();
            return q.height > 0 && q.left < r.right && q.right > r.left && q.top < r.bottom && q.bottom > r.top;
        });
        return {rel: e.rel, policy: e.referrerPolicy, target: e.target, ping: e.getAttribute('ping'), download: e.hasAttribute('download'),
            primary: e.classList.contains('btn') && e.classList.contains('btn-primary'), text: e.innerText.trim(),
            onScreen: r.width > 0 && r.height > 0 && r.left >= 0 && r.right <= window.innerWidth && r.top >= 0 && r.bottom <= window.innerHeight,
            uncovered: e.contains(hit), overPost, overflow: document.scrollingElement.scrollWidth > window.innerWidth};
    });
    assert.deepEqual(j, {rel: 'noreferrer', policy: 'no-referrer', target: '', ping: null, download: false, primary: true,
        text: 'Join the Conversation', onScreen: true, uncovered: true, overPost: false, overflow: false}, `Join link to ${path}`);
}

const selected = async (page, name) => {
    const l = page.locator(link(name));
    return (await l.getAttribute('aria-current', {timeout: 1000}).catch(() => null)) === 'page' ||
        (await l.evaluate((e) => e.classList.contains('selected') || Boolean(e.closest('.selected')), null, {timeout: 1000}).catch(() => false));
};

const onChannel = (name, postName) => async (page) => {
    await until(`lands on ${name}`, () => page.url().endsWith(`/osai/channels/${name}`), 15000);
    await page.locator(`#postMessageText_${ID(postName)}`).waitFor({timeout: 15000});
};

async function openOn(name, postName, opts = {}) {
    const rocky = []; // requests to Rocky's public site, answered here so none leaves the machine
    const m = await openMirror({url: `/osai/channels/${name}`, ready: onChannel(name, postName), ...opts, setup: async (page) => {
        await page.route(`${ROCKY}/**`, (route) => {
            const r = route.request();
            rocky.push({t: Date.now(), method: r.method(), url: r.url(), referer: r.headers().referer ?? null});
            return route.fulfill({status: 200, contentType: 'text/html', body: '<title>Rocky stand-in</title>'});
        });
        await opts.setup?.(page);
    }});
    m.rocky = rocky;
    m.page.setDefaultTimeout(5000);
    m.writes = [];
    m.page.on('request', (r) => !['GET', 'HEAD'].includes(r.method()) && m.writes.push(`${r.method()} ${r.url()}`));
    return m;
}

async function switchTo(page, name, postName) {
    await page.locator(link(name)).click();
    await onChannel(name, postName)(page);
    await until(`${name} highlighted`, () => selected(page, name));
}

async function scrollBack(page, postName) {
    await until(`${postName} loaded by scrolling up`, async () => {
        await page.locator('.post-list__dynamic').evaluate((el) => {
            el.scrollTop = 0;
        }).catch(() => page.mouse.wheel(0, -5000));
        return (await msgText(page, ID(postName))).length > 0;
    }, 15000);
}

// Every history cursor sent to Rocky for a channel's posts names a post of that channel.
async function cursorsStayInChannel() {
    const byId = {};
    for (const r of await upstreamLog()) {
        const m = /^\/api\/v4\/channels\/([a-z0-9]+)\/posts$/.exec(r.path);
        for (const k of ['before', 'after']) {
            if (m && r.query[k]) {
                const p = await ctl(`/post?id=${r.query[k]}`);
                byId[`${k}=${r.query[k]}`] = p && p.channel_id === m[1];
            }
        }
    }
    assert.ok(Object.keys(byId).length > 0, 'some history cursor was used');
    assert.deepEqual(Object.entries(byId).filter(([, ok]) => !ok), [], 'a cursor from another channel was sent');
}

// Which of these ids the page's Redux store still holds as posts or files (store found through React's root).
const inStore = (page, ids) => page.evaluate((want) => {
    const root = document.getElementById('root');
    const stack = [root[Object.keys(root).find((k) => k.startsWith('__reactContainer$'))]];
    while (stack.length) {
        const f = stack.pop();
        if (f?.memoizedProps?.store?.getState) {
            const e = f.memoizedProps.store.getState().entities;
            const held = JSON.stringify([Object.keys(e.posts.posts), Object.keys(e.files.files || {}), e.files.fileIdsByPostId || {}]);
            return want.filter((id) => held.includes(id));
        }
        if (f) {
            stack.push(f.sibling, f.child);
        }
    }
    throw new Error('Redux store not found');
}, ids);

// On screen, not just rendered: the native phone drawer slides off-screen when closed.
const onScreen = (page, sel) => page.locator(sel).evaluate((e) => {
    const r = e.getBoundingClientRect();
    return r.width > 0 && r.height > 0 && r.right > 0 && r.left < window.innerWidth;
}, null, {timeout: 1000}).catch(() => false);

const webGone = async (page) => !(await page.locator(link('web')).count()) &&
    !(await page.locator('body').innerText({timeout: 1000})).includes('Web message');

// Ways Web stops being mirrorable, each with how to undo it. General and the team are untouched.
const WEB_REVOCATIONS = {
    converted: [{op: 'channel_convert', channel: 'web'}, {op: 'channel_set', channel: 'web', fields: {type: 'O'}}],
    archived: [{op: 'channel_archive', channel: 'web'}, {op: 'channel_restore', channel: 'web'}],
    unjoined: [{op: 'membership', channel: 'web', member: false}, {op: 'membership', channel: 'web', member: true}],
    'policy-enforced': [{op: 'channel_set', channel: 'web', fields: {policy_enforced: true}},
        {op: 'channel_set', channel: 'web', fields: {policy_enforced: false}}],
    renamed: [{op: 'channel_rename', channel: 'web', display: 'Web Stuff'}, {op: 'channel_rename', channel: 'web', display: 'Web'}],
};

describe('read-only mirror: General and Web', {skip: !ENABLED && 'set MIRROR_IT=1 to run'}, () => {
    before(startSuite);
    after(stopSuite);

    test('catalog is exactly General and Web; other routes and unseen permalinks are unavailable without asking Rocky', async () => {
        const boot = JSON.parse((await gwRaw('GET', '/api/v4/mirror/bootstrap')).text);
        assert.deepEqual(boot.channels.map((c) => [c.name, c.display_name]).sort(), [['town-square', 'General'], ['web', 'Web']]);
        assert.equal(boot.channel.id, C('town-square'), 'General stays the anchor');
        for (const c of boot.channels) {
            assert.deepEqual(Object.keys(c).filter((k) => /member|msg_count|mention|last_viewed|roles|scheme|policy|group/.test(k)), [],
                'no membership or account fields');
        }
        const {page} = await openMirror();
        await page.locator(SIDEBAR).waitFor({timeout: 5000});
        assert.equal(await count(page, `${SIDEBAR} [id^="sidebarItem_"]`), 2, 'two sidebar entries');
        assert.ok(await selected(page, 'town-square'), 'General highlighted');
        const catalogs = S.captured.filter((c) => c.where === 'ws frame' && c.text.includes('"mirror_channels"'));
        assert.ok(catalogs.length > 0, 'mirror_channels sent after hello');
        assert.deepEqual(JSON.parse(catalogs.at(-1).text).data.channels.map((c) => c.name).sort(), ['town-square', 'web']);

        const pl = await openMirror({url: `/osai/pl/${ID('root62')}`, ready: (pg) => pg.locator(`#postMessageText_${ID('root62')}`).waitFor({timeout: 15000})});
        assert.ok(await selected(pl.page, 'town-square'), 'General permalink highlights General');

        const mark = (await upstreamLog()).length;
        const seen = S.captured.map((c) => c.text).join('\n');
        const unseenWeb = Array.from({length: 70}, (_, i) => ID(`web${i}`)).find((pid) => !seen.includes(pid));
        assert.ok(unseenWeb, 'some Web post never served yet');
        for (const url of ['/osai/channels/zzleakofftopic', '/osai/channels/zzleakprivate', '/osai/channels/zzleakhelpdesk',
            `/osai/channels/${C('off-topic')}`, `/osai/pl/${unseenWeb}`, `/osai/pl/${ID('offtopic1')}`]) {
            const v = await openMirror({url, ready: (pg) => until(`unavailable at ${url}`, async () =>
                UNAVAILABLE.test(await pg.locator('body').innerText({timeout: 500})), 10000)});
            const back = v.page.getByRole('link', {name: /Back to General/});
            assert.match(await back.getAttribute('href'), /\/osai\/channels\/town-square$/);
            assert.ok(await noJoin(v.page), `no Join link at ${url}`);
        }
        const asked = (await upstreamLog(mark)).filter((r) => [unseenWeb, ID('offtopic1'), C('off-topic'), C('private-x'), C('help-desk'),
            'zzleak'].some((x) => (r.path + JSON.stringify(r.query)).includes(x)));
        assert.deepEqual(asked, [], 'Rocky never asked for an unknown channel or unseen post');
    });

    test('switching: own history and cursors per channel, simultaneous live, inactive changes shown on switching back', async () => {
        const v = await openOn('town-square', 'root63');
        const {page} = v;
        await openThread(page, 'threadT');
        await switchTo(page, 'web', 'web69');
        await shot(page, 'nav-desktop-web');
        assert.ok(!(await selected(page, 'town-square')));
        assert.equal(await msgText(page, ID('root63')), '', 'no General posts in Web');
        assert.ok(!(await page.locator('#rhsContainer').innerText({timeout: 500}).catch(() => '')).includes('Thread root T'),
            'General thread not left open');

        // Live in both at once: only the open channel renders its own.
        const [w, g] = await Promise.all([mutate({op: 'post', channel: 'web', user: 'bob', message: 'web live'}),
            mutate({op: 'post', user: 'carol', message: 'general live while on web'})]);
        await until('Web live post', async () => (await msgText(page, w.id)).includes('web live'), 3000);
        await mutate({op: 'react', post: 'web68', user: 'dave', emoji: 'heart'});
        await until('Web live reaction', async () => (await count(page, `[id="postReaction-${ID('web68')}-heart"]`)) === 1, 3000);
        await sleep(300);
        assert.equal(await count(page, `#postMessageText_${g.id}`), 0, 'General event not rendered in Web');

        // Changes to the inactive General.
        await mutate({op: 'edit', post: 'root62', message: 'edited while away'});
        await mutate({op: 'delete', post: 'root61'});
        await mutate({op: 'react', post: 'root63', user: 'carol', emoji: 'tada'});

        await scrollBack(page, 'web20');
        await switchTo(page, 'town-square', 'root63');
        await until('General post made while away', async () => (await msgText(page, g.id)).includes('general live while on web'));
        await until('inactive edit', async () => (await msgText(page, ID('root62'))).includes('edited while away'));
        await until('inactive delete', async () => !(await page.content()).includes('Town Square message 61'));
        await until('inactive reaction', async () => (await count(page, `[id="postReaction-${ID('root63')}-tada"]`)) === 1);
        assert.ok(!(await page.content()).includes('Town Square message 62<'), 'old text of the edited post gone');
        assert.equal(await count(page, '#rhsContainer, [role="dialog"]'), 0, 'old thread or modal not reopened');
        await scrollBack(page, 'root20');
        await cursorsStayInChannel();

        await page.goBack();
        await onChannel('web', 'web69')(page);
        await until('Web highlighted after back', () => selected(page, 'web'));
        assert.deepEqual(v.writes, [], 'no write request');
    });

    test('direct route and a seen Web permalink load in a fresh browser', async () => {
        const {page} = await openOn('web', 'web69');
        await until('Web highlighted', () => selected(page, 'web'));
        const pl = await openMirror({url: `/osai/pl/${ID('web68')}`, ready: (pg) => pg.locator(`#postMessageText_${ID('web68')}`).waitFor({timeout: 15000})});
        await until('permalink highlights Web', () => selected(pl.page, 'web'));
    });

    test('Join the Conversation: one same-tab link to the matching Rocky channel, thread or post; none while unresolved', async () => {
        // Unresolved: while the bootstrap is held there is no link.
        let release;
        const gate = new Promise((r) => {
            release = r;
        });
        const v = await openOn('town-square', 'root63', {setup: (pg) => pg.route('**/api/v4/mirror/bootstrap', async (route) => {
            await gate;
            await route.continue();
        }), ready: async (pg) => {
            await sleep(1000);
            assert.ok(await noJoin(pg), 'no Join link before the bootstrap resolves');
            release();
            await onChannel('town-square', 'root63')(pg);
        }});
        const {page} = v;
        await expectJoin(page, '/osai/channels/town-square');
        assert.ok(!(await page.evaluate((h) => [...document.querySelectorAll('link, script')].some((e) =>
            `${e.href || ''}${e.src || ''}${e.textContent}`.includes(h)), new URL(ROCKY).host)), 'no prefetch, preconnect or speculation for Rocky');
        await openThread(page, 'threadT');
        await expectJoin(page, `/osai/pl/${ID('threadT')}`);
        assert.equal(await count(page, `.read-only-mirror__thread ${JOIN}`), 1, 'the open thread footer holds the link');
        await switchTo(page, 'web', 'web69');
        await expectJoin(page, '/osai/channels/web');
        await page.goto(page.url().replace(/\/osai\/.*$/, `/osai/pl/${ID('web68')}`));
        await page.locator(`#postMessageText_${ID('web68')}`).waitFor({timeout: 15000});
        await expectJoin(page, `/osai/pl/${ID('web68')}`);

        // A real click: one plain GET of exactly that URL in the same tab, with no Referer; nothing reached Rocky before.
        assert.deepEqual(v.rocky, [], 'nothing sent to Rocky before the click');
        await page.locator(JOIN).click();
        const want = `${ROCKY}/osai/pl/${ID('web68')}`;
        await until('same tab on Rocky', () => page.url() === want);
        assert.deepEqual(v.rocky.map((r) => [r.method, r.url, r.referer]), [['GET', want, null]]);
        assert.equal(v.context.pages().length, 1, 'no new tab');
        assert.deepEqual(v.writes, [], 'no write request');
    });

    test('sidebar offers no actions; modified clicks write nothing; ctrl-click opens a tab', async () => {
        const v = await openOn('web', 'web69');
        const {page} = v;
        const nav = page.locator(SIDEBAR);
        await page.locator(link('town-square')).hover();
        for (const sel of ['[class*="SidebarMenu"]', '[class*="SidebarChannelMenu"]', '[aria-haspopup]', '[id^="SidebarChannelMenu"]',
            '.icon-pencil-outline', '[class*="draft" i]', '[class*="TourTip"]', '.tour-tip', '[class*="AddChannel"]',
            '[class*="multiSelect" i]', 'input', 'textarea']) {
            assert.equal(await nav.locator(sel).count(), 0, `no ${sel} in sidebar`);
        }
        assert.doesNotMatch(await nav.innerText(), /leave|mark as (un)?read|mute|favou?rite|add members|browse|create|new message/i);
        for (const sel of ['[class*="TourTip"]', '.tour-tip', '#tipButton', '[class*="OnboardingTask"]', '#post_textbox']) {
            assert.equal(await count(page, sel), 0, `no ${sel} on the page`);
        }
        const inbound = (await ctl('/ws')).inbound.length;
        await page.locator(link('town-square')).click({button: 'right'});
        await sleep(300);
        assert.equal(await count(page, '[role="menu"], .Menu, .dropdown-menu:visible'), 0, 'no context menu');
        await page.keyboard.press('Escape');
        await page.locator(link('town-square')).click({modifiers: ['Alt']});
        await page.locator(link('town-square')).click({modifiers: ['Shift']});
        await sleep(800);
        assert.ok(page.url().endsWith('/osai/channels/web'), 'modified clicks did not move the tab');
        const opened = v.context.waitForEvent('page', {timeout: 5000});
        await page.locator(link('town-square')).click({modifiers: ['Control']});
        const tab = await opened;
        await until('new tab on General', () => tab.url().endsWith('/osai/channels/town-square'));
        assert.ok(page.url().endsWith('/osai/channels/web') && await selected(page, 'web'), 'original tab still on Web');
        await tab.close();

        // The native Channels category collapses locally (the open channel stays listed) and expands again.
        const category = nav.locator('button[aria-expanded]').filter({hasText: /channels/i}).first();
        await category.click();
        await until('category collapsed', async () => (await category.getAttribute('aria-expanded')) === 'false' &&
            !(await page.locator(link('town-square')).isVisible()) && page.locator(link('web')).isVisible());
        await category.click();
        await until('category expanded', async () => (await category.getAttribute('aria-expanded')) === 'true' &&
            page.locator(link('town-square')).isVisible());
        // Dragging a channel does not reorder it.
        const from = await page.locator(link('town-square')).boundingBox();
        await page.mouse.move(from.x + 20, from.y + (from.height / 2));
        await page.mouse.down();
        await page.mouse.move(from.x + 20, from.y + 120, {steps: 12});
        await page.mouse.up();
        await sleep(300);
        assert.deepEqual(await nav.locator('[id^="sidebarItem_"]').evaluateAll((es) => es.map((e) => e.id)),
            ['sidebarItem_town-square', 'sidebarItem_web'], 'order unchanged after a drag');

        // Find channel: the native switcher, local results for the pair only, no server search.
        await shot(page, 'nav-desktop-sidebar');
        const sent = [];
        page.on('request', (r) => sent.push(r.url()));
        const mark = (await upstreamLog()).length;
        await page.locator('#SidebarChannelNavigatorButton').click();
        const input = page.locator('#quickSwitchInput');
        await input.waitFor({timeout: 5000});
        const modal = page.locator('#quickSwitchModal');
        for (const q of ['', 'e', 'gen', 'web', 'off', 'zz', 'help', 'canary', 'alice', 'priv', 'dm']) {
            await input.fill(q);
            await sleep(400);
            const names = await modal.locator('.suggestion-list__item').evaluateAll((es) => es.map((e) => e.innerText.split('\n')[0].trim()));
            assert.deepEqual(names.filter((n) => !['General', 'Web'].includes(n)), [], `only General and Web offered for "${q}"`);
        }
        assert.doesNotMatch(await modal.innerText(), /CANARY_|zzleak|alice|bob|carol|dave|mallory|browse channels|create|join|invite|direct message|profile|log ?in|sign ?in/i,
            'no people, other channels or account actions in the switcher');
        await shot(page, 'nav-desktop-find');
        await page.mouse.click(5, 5); // outside the dialog
        await until('outside click dismisses the switcher', async () => !(await count(page, '#quickSwitchInput')));
        await page.locator('#SidebarChannelNavigatorButton').click();
        await input.fill('gen');
        await until('General offered', async () => (await modal.locator('.suggestion-list__item').count()) === 1);
        await page.keyboard.press('Enter');
        await onChannel('town-square', 'root63')(page);
        assert.deepEqual(sent.filter((u) => /search|autocomplete|\/users\/|\/members|\/teams\/[^/]+\/channels/.test(new URL(u).pathname) &&
            !/\/users\/[a-z0-9]+\/image/.test(u)), [], 'the switcher asked the gateway for nothing remote');
        assert.deepEqual((await upstreamLog(mark)).filter((r) => /search|autocomplete|\/teams\/[^/]+\/channels$/.test(r.path)), [],
            'Rocky saw no search or channel listing');

        assert.deepEqual(v.writes, [], 'no write request from sidebar clicks, drags or the switcher');
        assert.equal((await ctl('/ws')).inbound.length, inbound, 'nothing forwarded to Rocky\'s websocket');
    });

    test('phone: drawer opens, a link, a same-channel tap, an outside tap or Escape closes it, focus returns', async () => {
        // 370 x 660 CSS px: the user's reference phone screenshots.
        const {page} = await openOn('town-square', 'root63', {mobile: true, viewport: {width: 370, height: 660}});
        const toggle = page.locator(TOGGLE);
        const expanded = async () => (await toggle.getAttribute('aria-expanded')) === 'true';
        assert.ok(!(await expanded()) && !(await onScreen(page, link('web'))), 'drawer starts closed');
        await shot(page, 'nav-phone-370-closed');
        await toggle.click();
        await until('drawer open', async () => (await expanded()) && onScreen(page, link('web')));
        await sleep(400); // let the slide-in finish for the screenshot
        await shot(page, 'nav-phone-370-open');
        await page.mouse.click(360, 330); // the dimmed timeline beside the drawer
        await until('outside tap closes the drawer', async () => !(await expanded()));
        await toggle.click();
        await until('drawer open again', expanded);
        await page.locator(link('web')).click();
        await onChannel('web', 'web69')(page);
        await until('drawer closed after navigating', async () => !(await expanded()));
        await shot(page, 'nav-mobile-web');
        await toggle.click();
        await until('drawer open again', expanded);
        await page.locator(link('web')).click();
        await until('same-channel tap closes the drawer', async () => !(await expanded()));
        assert.ok(page.url().endsWith('/osai/channels/web'));
        await toggle.click();
        await until('drawer open for Escape', expanded);
        await page.keyboard.press('Escape');
        await until('Escape closes the drawer', async () => !(await expanded()));
        await until('focus back on the toggle', () => toggle.evaluate((e) => e === document.activeElement));

        // In each channel, a full-screen thread closed by a real tap on its close button (no force) returns to
        // the same timeline position, and the hamburger and drawer work again.
        const list = page.locator('.post-list__dynamic');
        for (const [name, root, latest, other] of [['town-square', 'threadT', 'root63', 'web'], ['web', 'web69', 'web69', 'town-square']]) {
            await toggle.tap();
            await until(`drawer open for ${name}`, expanded);
            await page.locator(link(name)).tap();
            await onChannel(name, latest)(page);
            await until(`drawer closed on ${name}`, async () => !(await expanded()));
            await replyButton(page, ID(root)).scrollIntoViewIfNeeded();
            let top = -1;
            await until(`${name} timeline settled`, async () => {
                const was = top;
                await sleep(300);
                top = await list.evaluate((el) => Math.round(el.scrollTop));
                return top === was;
            });
            await replyButton(page, ID(root)).tap();
            await until(`${name} thread open`, async () => (await count(page, '[id^="rhsPostMessageText_"]')) > 0);
            await expectJoin(page, `/osai/pl/${ID(root)}`);
            await shot(page, `nav-phone-370-thread-${name}`);
            await page.locator('#rhsCloseButton').tap();
            await until(`${name} thread closed`, async () => !(await onScreen(page, '#rhsContainer')));
            let after;
            await until(`${name} timeline position kept`, async () => {
                after = await list.evaluate((el) => Math.round(el.scrollTop));
                return Math.abs(after - top) <= 40;
            }, 3000).catch((e) => {
                throw new Error(`${e.message}: scrollTop ${top} before the thread, ${after} after closing it`);
            });
            await toggle.tap();
            await until(`drawer opens after the ${name} thread`, async () => (await expanded()) && onScreen(page, link(other)));
            await page.locator(link(other)).tap();
            await until(`left ${name} through the drawer`, () => page.url().endsWith(`/osai/channels/${other}`));
            await until('drawer closed again', async () => !(await expanded()));
        }

        // The unavailable notice's Back to General link takes a real tap.
        await page.goto(page.url().replace(/\/osai\/.*$/, '/osai/channels/zzleakofftopic'));
        await until('unavailable notice', async () => UNAVAILABLE.test(await page.locator('body').innerText({timeout: 500})), 10000);
        await page.getByRole('link', {name: /Back to General/}).tap();
        await onChannel('town-square', 'root63')(page);
        await expectJoin(page, '/osai/channels/town-square');
        await page.setViewportSize({width: 320, height: 568}); // the smallest supported phone
        await expectJoin(page, '/osai/channels/town-square');
        await shot(page, 'nav-phone-320-join');
    });

    test('socket loss, and a hello with no channel list, stay hidden until a fresh reconnect restores Web', async () => {
        // The proxy can swallow the next mirror_channels frame, as a rolled-back or faulty gateway would.
        const sock = {opened: 0, swallow: 0, catalogs: []};
        const v = await openOn('web', 'web69', {wire: (ws, server) => {
            const n = ++sock.opened;
            ws.onMessage((m) => server.send(m));
            server.onMessage((m) => {
                if (String(m).includes('"mirror_channels"')) {
                    if (sock.swallow > 0) {
                        sock.swallow--;
                        return;
                    }
                    sock.catalogs.push(n);
                }
                ws.send(m);
            });
        }});
        const {page} = v;
        const hidden = async () => !(await page.locator(SIDEBAR).isVisible()) &&
            !(await page.locator(`#postMessageText_${ID('web69')}`).isVisible()) && await noJoin(page) &&
            /Connecting to the General mirror/.test(await page.locator('body').innerText({timeout: 500}));
        sock.swallow = 1;
        const before = sock.opened;
        await v.dropSocket();
        await until('hidden behind the connecting notice', hidden, 3000);
        const missed = await mutate({op: 'post', channel: 'web', user: 'dave', message: 'web while disconnected'});
        // The reconnect gets hello but no list: nothing may show until the client reconnects on its own.
        const deadline = Date.now() + 30000;
        while (!sock.catalogs.some((n) => n > before)) {
            assert.ok(Date.now() < deadline, 'client never reconnected after a hello without a channel list');
            assert.ok(await hidden(), 'content shown before a valid channel list arrived');
            await sleep(250);
        }
        assert.equal(sock.swallow, 0, 'the list after the first reconnect was swallowed');
        assert.ok(sock.opened >= before + 2 && sock.catalogs.at(-1) >= before + 2, 'recovered on a fresh socket, not the listless one');
        await until('restored after resync', async () => (await page.locator(SIDEBAR).isVisible()) &&
            (await msgText(page, missed.id)).includes('web while disconnected'), 15000);
        assert.ok(page.url().endsWith('/osai/channels/web') && await selected(page, 'web'));
        assert.equal(await count(page, `${SIDEBAR} [id^="sidebarItem_"]`), 2, 'fresh list has General and Web');
        await expectJoin(page, '/osai/channels/web');
    });

    // Opt-in: needs a previous single-channel gateway binary supplied by the caller.
    test('rollback to a previous single-channel gateway: open General recovers, open Web shows unavailable',
        {skip: !process.env.MIRROR_LEGACY_GATEWAY_BIN && 'set MIRROR_LEGACY_GATEWAY_BIN to a previous single-channel gateway binary'}, async () => {
        const onGeneral = await openOn('town-square', 'root63');
        const onWeb = await openOn('web', 'web69');
        try {
            await swapGateway(true);
            const legacyBoot = JSON.parse((await gwRaw('GET', '/api/v4/mirror/bootstrap')).text);
            assert.ok(!('channels' in legacyBoot) && !('channels_generation' in legacyBoot),
                'MIRROR_LEGACY_GATEWAY_BIN must be a previous single-channel gateway (its bootstrap has no channel list)');
            await until('General tab recovered on the old gateway', async () =>
                (await onGeneral.page.locator(`#postMessageText_${ID('root63')}`).isVisible()) && !(await count(onGeneral.page, link('web'))), 30000);
            await until('Web tab shows unavailable', async () =>
                UNAVAILABLE.test(await onWeb.page.locator('body').innerText({timeout: 500})), 30000);
            for (const {page} of [onGeneral, onWeb]) {
                assert.ok(!(await page.content()).includes('Web message'), 'no stale Web timeline');
                assert.equal(await count(page, link('web')), 0, 'no stale Web entry');
            }
            const g = await mutate({op: 'post', user: 'alice', message: 'general live after rollback'});
            await until('General live on the old gateway', async () => (await msgText(onGeneral.page, g.id)).includes('general live after rollback'), 5000);
        } finally {
            await swapGateway(false);
        }
        await until('General tab back on the new gateway', async () =>
            (await onGeneral.page.locator(`#postMessageText_${ID('root63')}`).isVisible()), 30000);
        assert.deepEqual([...onGeneral.writes, ...onWeb.writes], [], 'no write request');
    });

    test('unrelated membership events and a missing Web item never withhold Web', async () => {
        const {page} = await openOn('web', 'web69');
        await mutate({op: 'membership', channel: 'web', user: 'dave', member: false}); // someone else leaves
        await mutate({op: 'channel_member_updated', channel: 'web'}); // the reader's notify settings change
        const gone = await mutate({op: 'purge', post: 'web60'});
        assert.equal((await gwRaw('GET', `/api/v4/posts/${gone.id}/thread`)).status, 404, 'missing item is 404');
        const deadline = Date.now() + ((REVALIDATE_S + 1) * 1000);
        while (Date.now() < deadline) {
            assert.equal(await count(page, link('web')), 1, 'Web stays listed');
            await sleep(250);
        }
        const p = await mutate({op: 'post', channel: 'web', user: 'carol', message: 'web still live'});
        await until('Web still live', async () => (await msgText(page, p.id)).includes('web still live'), 3000);

        // One failed Web history read (Rocky 400; the gateway answers 404 without revoking): the tab may
        // clear and resync, but the gateway's next list still has Web, so Web must come back.
        await ctl('/hold', {ms: 0, match: 'posts', min_per_page: 2, channel: 'web', status: 400});
        await until('a Web history read fails once', async () => {
            await page.locator('.post-list__dynamic').evaluate((el) => {
                el.scrollTop = 0;
            }).catch(() => {});
            return !(await ctl('/hold')).armed;
        }, 10000);
        await until('Web listed and readable again after one failed read', async () => (await count(page, link('web'))) === 1 &&
            page.url().endsWith('/osai/channels/web') && (await msgText(page, p.id)).includes('web still live'), 15000);
        await scrollBack(page, 'web5');

        // An eligible live channel_updated for Web after the list (display "WEB"; the gateway's channel DTO
        // has no delete_at): an open Web permalink stays put and Find still offers Web.
        const pl = await openMirror({url: `/osai/pl/${ID('web68')}`, ready: (pg) => pg.locator(`#postMessageText_${ID('web68')}`).waitFor({timeout: 15000})});
        const at = pl.page.url();
        await mutate({op: 'channel_rename', channel: 'web', display: 'WEB'});
        await until('channel_updated delivered', () => S.captured.some((c) => c.where === 'ws frame' && c.text.includes('"channel_updated"') &&
            c.text.includes('WEB')), 5000);
        await sleep(1000);
        assert.equal(pl.page.url(), at, 'open Web permalink not navigated away');
        assert.ok((await msgText(pl.page, ID('web68'))).length > 0 && await selected(pl.page, 'web'), 'permalink still shows the Web post');
        await pl.page.locator('#SidebarChannelNavigatorButton').click();
        await pl.page.locator('#quickSwitchInput').fill('we');
        await until('Find still offers Web after channel_updated', async () => (await pl.page.locator('#quickSwitchModal .suggestion-list__item')
            .evaluateAll((es) => es.map((e) => e.innerText.split('\n')[0].trim().toLowerCase()))).includes('web'));
        await pl.page.keyboard.press('Escape');
        await mutate({op: 'channel_rename', channel: 'web', display: 'Web'});
    });

    for (const [mode, [revoke, restore]] of Object.entries(WEB_REVOCATIONS)) {
        test(`Web ${mode}: purged at once everywhere, General stays up, re-admitted after recovery`, async () => {
            const onWeb = await openOn('web', 'web69');
            const onGeneral = await openOn('town-square', 'root63');
            const webPost = ID('web68');
            const webFile = (await ctl('/post?id=web67')).file_ids[0];
            assert.ok(webFile, 'fixture web67 carries a file');
            assert.equal((await gwRaw('GET', `/api/v4/files/${webFile}`)).status, 200, 'Web file served before revocation');
            const preview = '.file-preview-modal';
            if (mode === 'converted') {
                // Once: the file preview is open and a Web history read is held at Rocky when Web goes.
                await onWeb.page.locator(`[id="post_${ID('web67')}"] img.min-preview`).click();
                await onWeb.page.locator(preview).first().waitFor({timeout: 5000});
                await ctl('/hold', {ms: 4000, match: 'posts', min_per_page: 2, channel: 'web'});
                await onWeb.page.locator('.post-list__dynamic').evaluate((el) => {
                    el.scrollTop = 0;
                });
                await until('Web history read held at Rocky', async () => (await ctl('/hold')).holding > 0, 10000);
            }
            if (mode === 'renamed') {
                // Display name match is case-insensitive: "WEB" keeps Web listed.
                await mutate({op: 'channel_rename', channel: 'web', display: 'WEB'});
                await sleep((REVALIDATE_S + 1) * 1000);
                assert.equal(await count(onGeneral.page, link('web')), 1, 'WEB still admitted');
            }
            const offered = (page) => page.locator('#quickSwitchModal .suggestion-list__item').evaluateAll((es) =>
                es.map((e) => e.innerText.split('\n')[0].trim()));
            if (mode === 'archived') {
                // Once: the General viewer has Find channel open showing Web when Web goes.
                await onGeneral.page.locator('#SidebarChannelNavigatorButton').click();
                await onGeneral.page.locator('#quickSwitchInput').fill('w');
                await until('Web offered before revocation', async () => (await offered(onGeneral.page)).includes('Web'));
            }
            let late;
            if (mode === 'unjoined') {
                // Once: the General viewer follows a known Web permalink; the gateway's answer for that post is
                // complete but held in the browser until Web is gone, then delivered.
                let release;
                late = {gate: new Promise((r) => {
                    release = r;
                }), answered: [], files: []};
                late.release = release;
                await onGeneral.page.route(`**/api/v4/posts/${ID('web67')}**`, async (route) => {
                    const r = await route.fetch();
                    late.answered.push(r.status());
                    await late.gate;
                    await route.fulfill({response: r}).catch(() => {});
                });
                onGeneral.page.on('request', (r) => r.url().includes(webFile) && late.files.push(r.url()));
                await onGeneral.page.evaluate((u) => {
                    window.history.pushState({}, '', u);
                    window.dispatchEvent(new PopStateEvent('popstate'));
                }, `/osai/pl/${ID('web67')}`);
                await until('Web permalink answered by the gateway and held', async () => late.answered.includes(200), 10000);
            }
            await mutate(revoke);
            if (mode === 'archived') {
                await until('open switcher drops Web', async () => !(await offered(onGeneral.page)).includes('Web'), (REVALIDATE_S + 3) * 1000);
                await onGeneral.page.keyboard.press('Escape');
                await onGeneral.page.locator('#SidebarChannelNavigatorButton').click();
                await onGeneral.page.locator('#quickSwitchInput').fill('web');
                await sleep(400);
                assert.deepEqual(await offered(onGeneral.page), [], 'reopened switcher offers no stale Web');
                await onGeneral.page.keyboard.press('Escape');
                await until('switcher closed', async () => !(await count(onGeneral.page, '#quickSwitchInput')));
            }
            await until('Web gone for the viewer on it', async () => (await webGone(onWeb.page)) &&
                UNAVAILABLE.test(await onWeb.page.locator('body').innerText({timeout: 500})), (REVALIDATE_S + 3) * 1000);
            await until('Web gone from the General viewer\'s sidebar', () => webGone(onGeneral.page));
            assert.ok(await noJoin(onWeb.page), 'no Join link on revoked Web');
            assert.ok(!(await onWeb.page.evaluate(() => document.documentElement.innerHTML + JSON.stringify(localStorage) +
                JSON.stringify(sessionStorage))).includes('Web message'), 'no Web content left in the page or storage');
            assert.equal(await count(onWeb.page, preview), 0, 'no Web file preview left open');
            assert.deepEqual(await inStore(onWeb.page, [ID('web69'), ID('web67'), webFile]), [], 'no Web post or file left in browser memory');
            if (mode === 'converted') {
                await until('held Web read released', async () => (await ctl('/hold')).holding === 0, 10000);
                await sleep(1000);
                assert.ok((await webGone(onWeb.page)) && !(await onWeb.page.content()).includes('Web message') &&
                    (await count(onWeb.page, preview)) === 0, 'late Web history response restored nothing');
                await switchTo(onWeb.page, 'town-square', 'root63'); // General still usable from the purged tab
            }
            if (late) {
                await until('General viewer purged of Web', () => webGone(onGeneral.page));
                const route = onGeneral.page.url();
                const files = late.files.length;
                late.release();
                await sleep(1500);
                assert.equal(onGeneral.page.url(), route, 'late permalink reply changed the route');
                assert.ok(!(await onGeneral.page.content()).includes('Web message') && await webGone(onGeneral.page) &&
                    !(await count(onGeneral.page, preview)), 'late permalink reply restored Web content');
                assert.equal(late.files.length, files, 'late permalink reply fetched the Web file');
                assert.deepEqual(await inStore(onGeneral.page, [ID('web67'), webFile]), [], 'late permalink reply reached browser memory');
                await onGeneral.page.unroute(`**/api/v4/posts/${ID('web67')}**`);
                await switchTo(onGeneral.page, 'town-square', 'root63');
            }
            assert.equal((await health()).status, 'ok', 'gateway still up');

            const mark = (await upstreamLog()).length;
            for (const p of [`/api/v4/channels/${C('web')}/posts`, `/api/v4/posts/${webPost}`, `/api/v4/posts/${webPost}/thread`,
                `/api/v4/files/${webFile}`]) {
                assert.equal((await gwRaw('GET', p)).status, 404, `${p} refused while Web is revoked`);
            }
            const reached = (await upstreamLog(mark)).filter((r) => r.path.includes(webPost) || r.path.includes(webFile) ||
                (r.path === `/api/v4/channels/${C('web')}/posts` && r.query.per_page !== '1'));
            assert.deepEqual(reached, [], 'refused Web reads never reached Rocky (only 1-post revalidation probes)');

            // General keeps working, live and after reconnect; a refresh on the Web URL stays unavailable.
            const g = await mutate({op: 'post', user: 'alice', message: `general live during ${mode}`});
            await until('General live during Web revocation', async () => (await msgText(onGeneral.page, g.id)).includes(`general live during ${mode}`), 3000);
            await onGeneral.dropSocket();
            await until('General back after reconnect, still without Web', async () => (await msgText(onGeneral.page, ID('root63'))).length > 0 &&
                (await onGeneral.page.locator(SIDEBAR).isVisible()) && (await webGone(onGeneral.page)), 15000);
            await onWeb.page.goto(onWeb.page.url().replace(/\/osai\/.*$/, '/osai/channels/web'));
            await until('refreshed Web URL unavailable', async () => UNAVAILABLE.test(await onWeb.page.locator('body').innerText({timeout: 500})), 10000);
            const during = await mutate({op: 'post', channel: 'web', user: 'bob', message: `web during ${mode}`});
            await sleep(500);
            assert.ok(!(await onWeb.page.locator('body').innerText()).includes(`web during ${mode}`), 'no Web event while revoked');

            await mutate(restore);
            await until('Web re-admitted without reload', async () => (await count(onGeneral.page, link('web'))) === 1, 20000);
            await until('viewer on the Web URL gets a fresh timeline', async () =>
                (await msgText(onWeb.page, during.id)).includes(`web during ${mode}`), 10000);
        });
    }

    test('-check proves General and Web, and fails without detail when Web is not eligible', async () => {
        const ok = gatewayCheck();
        assert.equal(ok.status, 0, `-check passes: ${ok.out}`);
        for (const [mode, [revoke, restore]] of Object.entries(WEB_REVOCATIONS)) {
            await mutate(revoke);
            const r = gatewayCheck();
            await mutate(restore);
            assert.equal(r.status, 4, `-check exits 4 when Web is ${mode}: ${r.out}`);
            assert.match(r.out, /"result":\s*"web_unavailable"/);
            assert.doesNotMatch(r.out, /CANARY_|zzleak|canaryreader/, `-check output names nothing else (${mode})`);
        }
    });

    test('nothing sensitive reached any browser; Rocky saw only GETs, no discovery, watch or personal lists', async () => {
        await assertNoLeaks();
        const bad = (await upstreamLog()).filter((r) => r.if_none_match || /\/teams\/[a-z0-9]+\/channels$|\/users\/[a-z0-9]+\/teams\/|\/users\/me\/channels|\/channels\/[a-z0-9]+\/members$|\/channels\/private/.test(r.path));
        assert.deepEqual(bad, [], 'no discovery, conditional watch or personal list requests');
    });
});
