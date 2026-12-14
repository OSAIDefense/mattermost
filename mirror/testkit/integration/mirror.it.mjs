// Black-box acceptance suite for the read-only Town Square mirror. OPT-IN: runs only with MIRROR_IT=1.
//
//   MIRROR_IT=1 MIRROR_WEBAPP_DIR=<mirror build channels/dist> [MIRROR_GATEWAY_BIN=<binary>] \
//     [MIRROR_PLAYWRIGHT_DIR=<dir containing node_modules/playwright-core>] \
//     node --test --test-concurrency=1 mirror/testkit/integration/mirror.it.mjs
//
// Wiring: see harness.mjs. Tests share one world and run in order.
import assert from 'node:assert/strict';
import {after, before, describe, test} from 'node:test';

import {ENABLED, FORBIDDEN, ID, REVALIDATE_S, S, assertNoLeaks, bootStack, count, ctl, expectReplies, gatewayCheck, gwRaw, health,
    msgText, mutate, openMirror, openThread, replyButton, scrollBackTo, shot, sleep, startSuite, stopSuite, until,
    upstreamLog} from './harness.mjs';

// The hidden post type for the gap world (see the fake's --gap-type).
const GAP_TYPE = 'system_join_channel';

// ---------- suite ----------

describe('read-only mirror (fake Rocky)', {skip: !ENABLED && 'set MIRROR_IT=1 to run'}, () => {
    before(startSuite);
    after(stopSuite);

    test('cold load: Town Square, names, avatars, files, emoji, reply counts; no login, no write controls', async () => {
        const {page, consoleErrors} = await openMirror();
        assert.match(await msgText(page, ID('root63')), /Town Square message 63/);
        await expectReplies(page, 'threadT');
        assert.equal(await count(page, `[id="postReaction-${ID('reactRoot')}-+1"]`), 1, 'existing reaction shown');
        await shot(page, 'desktop');
        const ok = (re) => S.captured.some((c) => re.test(c.where) && !c.where.startsWith('headers'));
        await until('avatar, file thumbnail and custom emoji image fetched', () =>
            ok(new RegExp(`/api/v4/users/${S.world.users.alice}/image`)) &&
            ok(/\/api\/v4\/files\/[a-z0-9]+\/(thumbnail|preview)|\/api\/v4\/files\/[a-z0-9]+$/) &&
            ok(new RegExp(`/api/v4/emoji/${S.world.emojis.fixture_emoji}/image`)));

        await page.locator(`[id="post_${ID('root63')}"]`).hover();
        for (const sel of ['#post_textbox', '#reply_textbox', '[id^="addReaction-"]', '[id^="CENTER_reaction_"]',
            '[id^="CENTER_button_"]', '[id^="edit_post_"]', '[id^="delete_post_"]', 'a[href*="/login"]', '.FollowButton']) {
            assert.equal(await count(page, sel), 0, `no ${sel}`);
        }
        assert.equal(await page.getByRole('button', {name: /^(follow|following)$/i}).count(), 0, 'no Follow control');
        assert.deepEqual(consoleErrors.filter((e) => !/favicon/.test(e)), [], 'no console errors');
    });

    test('live: new post, edit, delete, reactions, thread replies and live reply counts', async () => {
        const {page} = await openMirror();
        const p = await mutate({op: 'post', user: 'bob', message: 'live root one'});
        await until('new post', async () => (await msgText(page, p.id)).includes('live root one'), 3000);
        await mutate({op: 'edit', post: 'root62', message: 'edited live 62'});
        await until('edit', async () => (await msgText(page, ID('root62'))).includes('edited live 62'), 3000);
        await mutate({op: 'delete', post: 'root61'});
        await until('delete', async () => !(await page.content()).includes('Town Square message 61'), 3000);
        await mutate({op: 'react', post: 'root63', user: 'carol', emoji: 'heart'});
        await until('reaction added', async () => (await count(page, `[id="postReaction-${ID('root63')}-heart"]`)) === 1, 3000);
        await mutate({op: 'unreact', post: 'root63', user: 'carol', emoji: 'heart'});
        await until('reaction removed', async () => (await count(page, `[id="postReaction-${ID('root63')}-heart"]`)) === 0, 3000);

        await mutate({op: 'post', root: 'threadT', user: 'dave', message: 'live reply A', name: 'replyA'});
        await expectReplies(page, 'threadT');
        await openThread(page, 'threadT');
        const b = await mutate({op: 'post', root: 'threadT', user: 'alice', message: 'live reply B', name: 'replyB'});
        await until('reply in open thread', async () =>
            (await page.locator(`#rhsPostMessageText_${b.id}`).innerText({timeout: 500}).catch(() => '')).includes('live reply B'), 3000);
        await expectReplies(page, 'threadT');
        await shot(page, 'thread');
        await mutate({op: 'delete', post: 'replyB'});
        await until('reply deleted in thread', async () => !(await page.locator('#rhsContainer').innerText({timeout: 1000})).includes('live reply B'), 3000);
        await expectReplies(page, 'threadT');
    });

    test('fan-out: a desktop and an iPhone-sized viewer get the same live post', async () => {
        const a = await openMirror();
        const b = await openMirror({mobile: true});
        const p = await mutate({op: 'post', user: 'carol', message: 'fan-out post'});
        for (const v of [a, b]) {
            await until('fan-out post on each viewer', async () => (await msgText(v.page, p.id)).includes('fan-out post'), 3000);
        }
        await shot(b.page, 'mobile');
        await openThread(b.page, 'threadT');
        await shot(b.page, 'mobile-thread');
    });

    test('scrolling back loads an older page of history through the native post list', async () => {
        const {page} = await openMirror();
        const mark = (await upstreamLog()).length;
        await scrollBackTo(page, 'root20');
        assert.ok((await upstreamLog(mark)).some((r) => r.path.endsWith('/posts') && r.query.before),
            'older page fetched with before=');
    });

    test('mention and author name offer no write actions (popover absent or read-only)', async () => {
        const {page} = await openMirror();
        for (const target of [`#postMessageText_${ID('mentionRoot')} .mention-link`, `[id="post_${ID('mentionRoot')}"] .user-popover`]) {
            const el = page.locator(target).first();
            if (!(await el.count())) {
                continue;
            }
            await el.click();
            await sleep(800);
            const popover = page.locator('.user-profile-popover, [role="dialog"]');
            assert.equal(await popover.getByRole('button', {name: /message|call|add to|edit|status/i}).count(), 0,
                `no message/call/add/edit actions after clicking ${target}`);
            await page.keyboard.press('Escape');
        }
        assert.ok(page.url().includes('/osai/channels/town-square'), 'still on Town Square (no DM navigation)');
    });

    test('hostile upstream events and props never render', async () => {
        const {page} = await openMirror();
        const made = {};
        for (const name of ['ephemeral', 'typing', 'status', 'preferences', 'thread_personal', 'other_channel',
            'private_channel', 'dm', 'other_team', 'policy_channel', 'archived_channel', 'gm', 'channel_created', 'burn', 'preview', 'action', 'targeted_in_ts']) {
            made[name] = await mutate({op: 'hostile', name});
        }
        await mutate({op: 'delete', post: 'root60'}); // also emits Rocky's admin-only copy with delete_by
        const s = await mutate({op: 'post', user: 'alice', message: 'sentinel after hostile'});
        await until('sentinel', async () => (await msgText(page, s.id)).includes('sentinel after hostile'), 3000);
        await sleep(300);
        assert.equal(await count(page, `[id="post_${made.burn.id}"]`), 0, 'live burn-on-read post not shown');
        const text = await page.locator('body').innerText({timeout: 1000});
        for (const f of FORBIDDEN) {
            assert.ok(!text.includes(f), `page text contains ${f}`);
        }
        assert.equal(await count(page, '.attachment--permalink, .post__embed-container, [id^="messageAttachmentList_"] button'), 0,
            'no permalink previews, embeds or action buttons');
    });

    test('browser reconnect: missed thread delete, reaction change and older edit recovered, no gap', async () => {
        const {page, dropSocket} = await openMirror();
        await openThread(page, 'threadT');
        await until('reply 2 and smile shown', async () =>
            (await page.locator('#rhsContainer').innerText({timeout: 1000})).includes('Thread T reply 2') &&
            (await count(page, `[id="postReaction-${ID('reply1')}-smile"]`)) > 0);

        const mark = (await upstreamLog()).length;
        await dropSocket();
        await mutate({op: 'delete', post: 'reply2'});
        await mutate({op: 'unreact', post: 'reply1', user: 'bob', emoji: 'smile'});
        await mutate({op: 'react', post: 'reply1', user: 'carol', emoji: 'heart'});
        await mutate({op: 'edit', post: 'root57', message: 'edited while browser offline'});
        await ctl('/hold', {ms: 2000, match: 'posts', min_per_page: 2});

        // The browser reconnects on its own (3-5 s) and re-reads the latest channel page, then the
        // open thread. The channel read's snapshot is taken on arrival and released 2 s later; an
        // edit made inside that window must still reach the viewer.
        await until('browser resync channel read is being held', async () => (await ctl('/hold')).holding > 0, 15000);
        await mutate({op: 'edit', post: 'root56', message: 'edited during resync'});
        assert.ok((await ctl('/hold')).holding > 0, 'edit landed while the resync read was still held');
        await until('browser resync re-read the open thread', async () =>
            (await upstreamLog(mark)).some((r) => r.path === `/api/v4/posts/${ID('threadT')}/thread`), 10000);

        await until('thread reply 2 gone', async () => !(await page.locator('#rhsContainer').innerText({timeout: 1000})).includes('Thread T reply 2'));
        await until('smile removed, heart added', async () =>
            (await count(page, `[id="postReaction-${ID('reply1')}-smile"]`)) === 0 &&
            (await count(page, `[id="postReaction-${ID('reply1')}-heart"]`)) > 0);
        await until('older main post edit', async () => (await msgText(page, ID('root57'))).includes('edited while browser offline'));
        await until('edit during resync', async () => (await msgText(page, ID('root56'))).includes('edited during resync'));
        await expectReplies(page, 'threadT');
    });

    test('gateway reconnect after losing Rocky: viewers converge without reload', async () => {
        const {page} = await openMirror();
        await openThread(page, 'threadT');
        await ctl('/ws/drop', {keep_id: false, refuse_ms: 1500});
        await until('health reports upstream down', async () => (await health()).status === 'unavailable', 1500);
        await mutate({op: 'delete', post: 'reply3'});
        await mutate({op: 'react', post: 'reply1', user: 'dave', emoji: 'tada'});
        await mutate({op: 'edit', post: 'root59', message: 'edited while upstream down'});
        await until('health back', async () => (await health()).status === 'ok', 8000);
        await until('thread reply 3 gone', async () => !(await page.locator('#rhsContainer').innerText({timeout: 1000})).includes('Thread T reply 3'), 12000);
        await until('reaction added during outage', async () => (await count(page, `[id="postReaction-${ID('reply1')}-tada"]`)) > 0);
        await until('edit during outage', async () => (await msgText(page, ID('root59'))).includes('edited while upstream down'));
        await expectReplies(page, 'threadT');
        const live = await mutate({op: 'post', user: 'dave', message: 'live after upstream reconnect'});
        await until('live again', async () => (await msgText(page, live.id)).includes('live after upstream reconnect'), 3000);
    });

    test('unauthorized reads are refused and never reach Rocky', async () => {
        const c = S.world.channels;
        const leakIds = [c['off-topic'], c['help-desk'], c['archived-x'], c['policy-x'], c['group-x'], c['gm-x'], c['private-x'],
            c['dm-x'], c['other-team'], ID('private1'), ID('offtopic1'), ID('helpdesk1'), ID('policy1'), ID('group1'), ID('archived1'), ID('gm1'),
            S.world.users.mallory, S.world.users.erin, S.world.emojis.zzleak_emoji, S.world.teams.other,
            ...S.world.files.filter((f) => f.startsWith('zzleak'))];
        const mark = (await upstreamLog()).length;
        const ts = c['town-square'];
        const privFile = S.world.files.find((f) => f.startsWith('zzleak'));
        const paths = [
            ...[c['off-topic'], c['help-desk'], c['archived-x'], c['policy-x'], c['group-x'], c['private-x'], c['gm-x'], c['dm-x'], c['other-team']].flatMap((id) => [`/api/v4/channels/${id}/posts`, `/api/v4/channels/${id}`]),
            `/api/v4/posts/${ID('private1')}`, `/api/v4/posts/${ID('private1')}/thread`, `/api/v4/posts/${ID('private1')}/files/info`,
            `/api/v4/files/${privFile}`, `/api/v4/files/${privFile}/preview`,
            `/api/v4/users/${S.world.users.mallory}`, `/api/v4/users/${S.world.users.mallory}/image`, `/api/v4/users/${S.world.users.erin}`,
            '/api/v4/users/me', '/api/v4/users/username/zzleakmallory', `/api/v4/users/${S.world.users.reader}`,
            '/api/v4/teams/name/zzleakteam', `/api/v4/teams/${S.world.teams.other}/channels/name/town-square`,
            `/api/v4/emoji/${S.world.emojis.zzleak_emoji}/image`, '/api/v4/emoji/name/zzleak_emoji',
            `/api/v4/channels/${ts}/posts?before=${ID('private1')}`, `/api/v4/channels/${ts}/posts?after=${ID('offtopic1')}`,
            `/api/v4/channels/${ts}/../${c['private-x']}/posts`, `/api/v4/channels/${ts}%2F..%2F${c['private-x']}/posts`,
            `/api/v4//channels/${c['private-x']}/posts`, `/API/V4/channels/${c['private-x']}/posts`,
            `/api/v4/channels/${c['private-x'].toUpperCase()}/posts`, `/api/v4/channels/${c['private-x']}%2Fposts`,
            '/api/v4/users?per_page=200', '/api/v4/channels', `/api/v4/teams/${S.world.teams.osai}/channels`, '/api/v4/system/logs',
            '/api/v4/config', '/api/v4/users/search', '/api/v4/posts/search', '/api/v5/users/me', '/__fixture/world', '/plugins/x',
        ];
        for (const p of paths) {
            const r = await gwRaw('GET', p);

            // Outside /api/v4/ the gateway may answer with the app shell (SPA fallback); that is not data.
            const shell = !p.startsWith('/api/v4/') && r.status === 200 && /text\/html/.test(r.headers['content-type'] || '');
            assert.ok(r.status >= 400 || shell, `GET ${p} -> ${r.status} must be refused`);
        }
        const ids = await gwRaw('POST', '/api/v4/users/ids', [S.world.users.mallory, S.world.users.erin, S.world.users.reader]);
        assert.ok(!/zzleak|canaryreader/.test(ids.text), 'users/ids must not answer for unproven users');
        const names = await gwRaw('POST', '/api/v4/users/usernames', ['zzleakmallory', 'zzleakerin', 'canaryreader']);
        assert.ok(!/zzleak|canaryreader/.test(names.text), 'users/usernames must not answer for unproven users');
        const cfg = await gwRaw('GET', '/api/v4/config/client?format=old');
        if (cfg.status === 200) {
            const j = JSON.parse(cfg.text);
            assert.ok(!j.WebsocketURL, 'served config must blank WebsocketURL');
        }
        const leaked = (await upstreamLog(mark)).filter((r) => leakIds.some((id) => (r.path + JSON.stringify(r.query)).includes(id)));
        assert.deepEqual(leaked, [], 'no request for a foreign id reached Rocky');
    });

    test('writes are refused over HTTP and websocket and never reach Rocky', async () => {
        const mark = (await upstreamLog()).length;
        const ts = S.world.channels['town-square'];
        const r63 = ID('root63');
        const writes = [
            ['POST', '/api/v4/posts', {channel_id: ts, message: 'should never post'}],
            ['PUT', `/api/v4/posts/${r63}`, {id: r63, message: 'x'}], ['PUT', `/api/v4/posts/${r63}/patch`, {message: 'x'}],
            ['DELETE', `/api/v4/posts/${r63}`], ['POST', `/api/v4/posts/${r63}/pin`],
            ['POST', '/api/v4/reactions', {user_id: S.world.users.alice, post_id: r63, emoji_name: 'smile'}],
            ['DELETE', `/api/v4/users/${S.world.users.alice}/posts/${ID('reactRoot')}/reactions/+1`],
            ['POST', `/api/v4/files?channel_id=${ts}`], ['POST', `/api/v4/channels/${ts}/members`, {user_id: S.world.users.alice}],
            ['POST', `/api/v4/teams/${S.world.teams.osai}/members`, {team_id: S.world.teams.osai}],
            ['PUT', `/api/v4/users/${S.world.users.reader}/preferences`, []], ['POST', '/api/v4/channels/members/me/view', {channel_id: ts}],
            ['PUT', `/api/v4/users/${S.world.users.alice}/patch`, {nickname: 'x'}], ['PUT', '/api/v4/users/me/status', {status: 'online'}],
            ['POST', '/api/v4/users/login', {login_id: 'x', password: 'y'}], ['POST', '/api/v4/users/logout'],
            ['POST', '/api/v4/users', {email: 'x@example.invalid', username: 'x', password: 'xxxxxxxxxxxx'}],
            ['POST', '/api/v4/actions/dialogs/submit', {}], [`POST`, `/api/v4/posts/${ID('actionRoot')}/actions/approve`, {}],
            ['PATCH', `/api/v4/posts/${r63}`, {}], ['POST', `/api/v4/channels/${ts}/posts`, {message: 'x'}],
            ['GET', `/api/v4/posts/${r63}`, undefined, {'X-HTTP-Method-Override': 'DELETE'}],
        ];
        for (const [method, p, body, headers] of writes) {
            const r = await gwRaw(method, p, body, headers);
            if (method !== 'GET') {
                assert.ok(r.status >= 400, `${method} ${p} -> ${r.status} must be refused`);
            }
        }

        const viewer = await openMirror();
        const ws = new WebSocket(`ws://127.0.0.1:${S.gw.port}/api/v4/websocket`);
        const frames = [];
        ws.onmessage = (e) => frames.push(JSON.parse(e.data));
        await until('raw websocket hello', () => frames.some((f) => f.event === 'hello'));
        const inboundBefore = (await ctl('/ws')).inbound.length;
        ws.send(JSON.stringify({action: 'user_typing', seq: 1, data: {channel_id: ts, parent_id: ''}}));
        ws.send(JSON.stringify({action: 'presence', seq: 2, data: {}}));
        ws.send(JSON.stringify({action: 'get_statuses', seq: 3, data: {}}));
        ws.send(JSON.stringify({action: 'posted', seq: 4, data: {post: '{"message":"ws write"}'}}));
        ws.send(JSON.stringify({action: 'ping', seq: 5}));
        await until('pong', () => frames.some((f) => f.seq_reply === 5 && f.status === 'OK'));
        await sleep(500);
        ws.close();
        const forwarded = (await ctl('/ws')).inbound.slice(inboundBefore).filter((f) =>
            /user_typing|presence|get_statuses|ws write/.test(JSON.stringify(f.frame)));
        assert.deepEqual(forwarded, [], 'browser websocket actions never forwarded upstream');
        assert.ok(!(await viewer.page.locator('body').innerText({timeout: 1000})).includes('ws write'));

        const nonGet = (await upstreamLog(mark)).filter((r) => r.method !== 'GET');
        assert.deepEqual(nonGet, [], 'no mutating request reached Rocky');
    });

    // channel-private and team-restricted leave the reader able to read (as on Rocky): only the
    // gateway's own checks can stop the mirror. reader-removed makes Rocky refuse the reads.
    for (const mode of ['channel-private', 'team-restricted', 'reader-removed']) {
        test(`revocation (${mode}) mid-session fails closed, clears the page, recovers on restore`, async () => {
            const {page} = await openMirror();
            await ctl('/revoke', {mode});
            await until('health reports access lost', async () => (await health()).reason === 'access_lost', (REVALIDATE_S + 3) * 1000);
            await until('stale content cleared from the open page', async () =>
                !(await page.locator('body').innerText({timeout: 1000})).includes('Thread root T'), 8000);
            const r = await gwRaw('GET', `/api/v4/channels/${S.world.channels['town-square']}/posts`);
            assert.ok(r.status >= 400, `reads refused while revoked (${r.status})`);
            await ctl('/revoke', {mode: 'restore'});
            await until('health back after restore', async () => (await health()).status === 'ok', (REVALIDATE_S + 6) * 1000);
            await openMirror();
        });
    }

    test('variant world: inline threads (CollapsedThreads disabled) and 400-post hidden gaps', async () => {
        const saved = {fake: S.fake, gw: S.gw, world: S.world};
        const stack = await bootStack(['--collapsed-threads', 'disabled', '--gap', '400', '--gap-type', GAP_TYPE]);
        try {
            // 400 hidden posts are newer than every visible root: the first page must still show them.
            const {page} = await openMirror();
            assert.match(await msgText(page, ID('root63')), /Town Square message 63/, 'newest visible row kept');
            await until('thread replies inline in the channel', async () =>
                (await msgText(page, ID('reply1'))).includes('Thread T reply 1'));
            const r = await mutate({op: 'post', root: 'threadT', user: 'dave', message: 'inline live reply'});
            await until('live reply inline', async () => (await msgText(page, r.id)).includes('inline live reply'), 3000);

            // Another 400 hidden posts sit between roots 20 and 21.
            await scrollBackTo(page, 'root21', 20000);
            await scrollBackTo(page, 'root20', 20000);
        } finally {
            for (const p of stack.procs) {
                p.kill('SIGTERM');
            }
            Object.assign(S, saved);
        }
    });

    test('ABAC flag not exactly "false" (true, missing, "False") closes everything with no content read; "false" recovers without reload', async () => {
        const {page} = await openMirror();
        // Victims are plain posts; threadT (root58) is the sentinel and must survive for later tests.
        for (const [flag, victim] of [['true', 'root62'], [null, 'root59'], ['False', 'root57']]) {
            assert.ok((await msgText(page, ID('threadT'))).length > 0, 'threadT shown before');
            assert.ok((await msgText(page, ID(victim))).length > 0, `${victim} shown before`);
            await ctl('/config', {EnableAttributeBasedAccessControl: flag});
            await until(`health closed for ${flag}`, async () => (await health()).reason === 'abac_active', 5000);
            await until('page cleared', async () => !(await msgText(page, ID('threadT'))), 8000);
            assert.equal((await gwRaw('GET', '/api/v4/mirror/bootstrap')).status, 503, 'bootstrap closed');
            const n = (await upstreamLog()).length;
            const check = gatewayCheck();
            assert.equal(check.status, 5, check.out);
            assert.match(check.out, /"result":"abac_active"/);
            await sleep(REVALIDATE_S * 1000 + 500); // retries and -check keep reading only the flag
            const paths = new Set((await upstreamLog(n)).map((r) => r.path));
            assert.ok(paths.has('/api/v4/config/client'), 'flag re-read while closed');
            assert.deepEqual([...paths], ['/api/v4/config/client'], 'nothing but config/client read while closed');
            await mutate({op: 'delete', post: victim}); // missed by the closed gateway; recovery must resync it
            await ctl('/config', {EnableAttributeBasedAccessControl: 'false'});
            await until('health back', async () => (await health()).status === 'ok', 8000);
            await until('page back without reload', async () => (await msgText(page, ID('threadT'))).length > 0, 15000);
            await until('delete during closure applied', async () => !(await msgText(page, ID(victim))), 8000);
        }
        const live = await mutate({op: 'post', user: 'dave', message: 'live after abac recovery'});
        await until('live again', async () => (await msgText(page, live.id)).includes('live after abac recovery'), 5000);
    });

    test('token rejection is final: fail closed, no retries', async () => {
        const {page} = await openMirror();
        await ctl('/revoke', {mode: 'token'});
        await until('health reports token rejected', async () => (await health()).reason === 'token_rejected', 5000);
        await until('page cleared', async () => !(await page.locator('body').innerText({timeout: 1000})).includes('Thread root T'), 8000);
        const r = await gwRaw('GET', `/api/v4/channels/${S.world.channels['town-square']}/posts`);
        assert.equal(r.status, 503, 'API answers 503 after token rejection');
        const n = (await upstreamLog()).length;
        await sleep(REVALIDATE_S * 1000 + 1500);
        assert.equal((await upstreamLog()).length, n, 'no upstream requests after a rejected token');
    });

    test('nothing sensitive reached any browser; Rocky only ever saw GETs', assertNoLeaks);
});
