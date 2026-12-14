#!/usr/bin/env node
// Fake Rocky Mattermost upstream for the read-only mirror tests. Loopback only.
//
//   node server.js --token-file <file holding the one valid reader token>
//
// Listens on three ephemeral 127.0.0.1 ports and prints one JSON line when ready:
//   {"api":N,"ws":N,"control":N}
// api:     Mattermost REST under /api/v4 (Rocky's main host). /api/v4/websocket here is 404.
// ws:      /api/v4/websocket only (Rocky serves its websocket from a separate host).
// control: test control API (see README.md). Never part of what the gateway talks to.
//
// The fake is Rocky, not the filter: it serves every channel, user and file faithfully to an
// authenticated reader and ACCEPTS mutating requests (recording them), so a gateway leak shows up
// in the request log instead of being masked by a rejection.
'use strict';

const http = require('node:http');
const crypto = require('node:crypto');
const fs = require('node:fs');
const {accept} = require('./ws');
const {seed, id, addReaction, bumpThread} = require('./seed');

function arg(name, fallback) {
    const i = process.argv.indexOf(name);
    if (i < 0 || !process.argv[i + 1]) {
        if (fallback !== undefined) {
            return fallback;
        }
        throw new Error(`missing ${name}`);
    }
    return process.argv[i + 1];
}

// The one valid reader token (the gateway's token_file holds the same text).
const TOKEN = fs.readFileSync(arg('--token-file'), 'utf8').trim();
if (!TOKEN) {
    throw new Error('empty token file');
}

// --collapsed-threads <always_on|default_on|default_off|disabled>; --gap N --gap-type <post type>
const COLLAPSED = arg('--collapsed-threads', 'always_on');
const SEED_OPTS = {gap: Number(arg('--gap', '0')), gapType: arg('--gap-type', 'system_join_channel')};

let S; // world state
let log; // request log
let revoked; // '' | 'token' | 'channel-private' | 'team-restricted' | 'reader-removed'
let hold; // {ms, match} applied to the next matching read
let holding = 0; // reads currently being held
let sessions; // websocket sessions by connection_id
let inbound; // frames received from websocket clients
let ids; // counter for new ids
let refuseUntil = 0; // websocket upgrades are refused until this time

function reset() {
    S = seed(SEED_OPTS);
    S.collapsedThreads = COLLAPSED;
    S.abac = 'false'; // EnableAttributeBasedAccessControl as Rocky's authenticated config/client sends it
    log = [];
    revoked = '';
    hold = null;
    for (const s of Object.values(sessions || {})) {
        s.conn?.close(1001);
    }
    sessions = {};
    inbound = [];
    ids = 0;
    refuseUntil = 0;
}
reset();

// ---------- helpers ----------

function send(res, status, body, headers = {}) {
    if (Buffer.isBuffer(body)) {
        res.writeHead(status, {'Content-Type': 'image/png', ...headers});
        res.end(body);
        return;
    }
    res.writeHead(status, {'Content-Type': 'application/json', ...headers});
    res.end(JSON.stringify(body));
}

function apiError(res, status, message) {
    send(res, status, {id: `fake.${status}`, message, detailed_error: '', request_id: '', status_code: status});
}

function readBody(req) {
    return new Promise((resolve) => {
        const chunks = [];
        req.on('data', (c) => chunks.push(c));
        req.on('end', () => resolve(Buffer.concat(chunks).toString('utf8')));
    });
}

function json(text) {
    try {
        return JSON.parse(text);
    } catch {
        return null;
    }
}

function authorized(req) {
    return revoked !== 'token' && req.headers.authorization === `Bearer ${TOKEN}`;
}

const ts = () => S.channels['town-square'];
const team = () => S.teams.osai;
const userById = (uid) => Object.values(S.users).find((u) => u.id === uid);
const channelById = (cid) => Object.values(S.channels).find((c) => c.id === cid);

const keyOf = (c) => Object.keys(S.channels).find((k) => S.channels[k] === c);
const isMember = (c) => S.memberOf.has(keyOf(c));

// What the reader may read, as Rocky decides it: a team member reads every public channel of the
// team, joined or not; anything else needs channel membership. 'reader-removed' takes the osai
// team (and with it every osai channel) away.
function readerCanReadChannel(c) {
    if (!c) {
        return false;
    }
    if (c.team_id === team().id && revoked === 'reader-removed') {
        return false;
    }
    return (c.type === 'O' && c.team_id && teamMember(Object.values(S.teams).find((t) => t.id === c.team_id), S.readerId)) ||
        isMember(c);
}

// Membership records, as Rocky returns them. The reader is a member of both teams until
// 'reader-removed' takes the osai team away, and of the channels in S.memberOf.
function teamMember(t, uid) {
    if (uid !== S.readerId || (t === team() && revoked === 'reader-removed')) {
        return null;
    }
    return {team_id: t.id, user_id: uid, roles: 'team_user', delete_at: 0, scheme_user: true, scheme_admin: false,
        scheme_guest: false, explicit_roles: ''};
}
function channelMember(c, uid) {
    if (uid !== S.readerId || !isMember(c) || !readerCanReadChannel(c)) {
        return null;
    }
    return {channel_id: c.id, user_id: uid, roles: 'channel_user', last_viewed_at: 0, msg_count: 0, mention_count: 0,
        notify_props: {desktop: 'default', mark_unread: 'all', CANARY_member_notify: 'x'}, last_update_at: 0,
        scheme_user: true, scheme_admin: false, scheme_guest: false, explicit_roles: ''};
}

function postList(list, extra = {}) {
    const sorted = list.sort((a, b) => b.create_at - a.create_at);
    const posts = {};
    for (const p of sorted) {
        posts[p.id] = p;
    }
    return {order: sorted.map((p) => p.id), posts, next_post_id: '', prev_post_id: '', has_next: false,
        first_inaccessible_post_time: 0, ...extra};
}

function withParticipants(p, extended) {
    return extended ? p : {...p, participants: null};
}

// post_store.go GetEtag: "<version>.<max UpdateAt>" over the channel's posts (roots only with
// collapsed threads), deleted ones included; with no rows, "<version>.<now>", fresh on every call.
const VERSION = '11.11.4';
function postsEtag(c, crt) {
    const list = Object.values(S.posts).filter((p) => p.channel_id === c.id && (!crt || !p.root_id));
    return `${VERSION}.${list.length ? Math.max(...list.map((p) => p.update_at)) : Date.now()}`;
}

// Mattermost GET /channels/{id}/posts semantics, simplified to what the webapp uses.
function channelPosts(c, q) {
    const crt = q.get('collapsedThreads') === 'true';
    const extended = q.get('collapsedThreadsExtended') === 'true';
    let list = Object.values(S.posts).filter((p) => p.channel_id === c.id);
    if (crt) {
        list = list.filter((p) => !p.root_id);
    }
    const since = Number(q.get('since') || 0);
    if (since) {
        // post_store.go GetPostsSince: UpdateAt > since (deleted included), LIMIT 1000 in storage
        // order, plus the roots of those posts in the posts map only.
        const hit = list.filter((p) => p.update_at > since).sort((a, b) => a.create_at - b.create_at).slice(0, 1000);
        const out = postList(hit.map((p) => withParticipants(p, extended)));
        for (const p of hit) {
            if (p.root_id && !out.posts[p.root_id] && S.posts[p.root_id]) {
                out.posts[p.root_id] = withParticipants(S.posts[p.root_id], extended);
            }
        }
        return out;
    }
    if (q.get('include_deleted') !== 'true') {
        list = list.filter((p) => !p.delete_at);
    }
    list.sort((a, b) => b.create_at - a.create_at);
    const before = q.get('before');
    const after = q.get('after');
    const perPage = Number(q.get('per_page') || 60);
    const page = Number(q.get('page') || 0);
    let slice;
    let prev = '';
    let next = '';
    if (before) {
        const i = list.findIndex((p) => p.id === before);
        slice = list.slice(i + 1 + (page * perPage), i + 1 + ((page + 1) * perPage));
    } else if (after) {
        const i = list.findIndex((p) => p.id === after);
        slice = list.slice(Math.max(0, i - ((page + 1) * perPage)), Math.max(0, i - (page * perPage)));
    } else {
        slice = list.slice(page * perPage, (page + 1) * perPage);
    }
    if (slice.length) {
        const last = list.indexOf(slice[slice.length - 1]);
        prev = list[last + 1]?.id || '';
        next = list[list.indexOf(slice[0]) - 1]?.id || '';
    }
    return postList(slice.map((p) => withParticipants(p, extended)), {prev_post_id: prev, next_post_id: next,
        has_next: Boolean(next)});
}

function threadOf(root, q) {
    const replies = Object.values(S.posts).filter((p) => p.root_id === root.id && !p.delete_at);
    const extended = q.get('collapsedThreadsExtended') === 'true';
    return postList([withParticipants(root, extended), ...replies]);
}

// ---------- websocket ----------

function newSession() {
    const s = {id: crypto.randomUUID().replace(/-/g, '').slice(0, 26), seq: 0, buf: [], conn: null};
    sessions[s.id] = s;
    return s;
}

function deliver(s, msg) {
    const framed = {...msg, seq: s.seq++};
    s.buf.push(framed);
    if (s.buf.length > 500) {
        s.buf.shift();
    }
    s.conn?.send(framed);
}

// Rocky's broadcast scoping for the reader's connections: channel events only for channels the
// reader is a member of, team events only for its teams, user events for the reader. Everything in
// scope is sent unfiltered; the gateway must filter.
function emit(event, data, broadcast) {
    const msg = {event, data, broadcast: {omit_users: null, user_id: '', channel_id: '', team_id: '',
        connection_id: '', omit_connection_id: '', ...broadcast}};
    const b = msg.broadcast;
    if (b.channel_id && !isMember(channelById(b.channel_id))) {
        return;
    }
    if (b.team_id && !teamMember(Object.values(S.teams).find((t) => t.id === b.team_id), S.readerId)) {
        return;
    }
    if (b.user_id && b.user_id !== S.readerId && !b.channel_id && !b.team_id) {
        return;
    }
    for (const s of Object.values(sessions)) {
        deliver(s, msg);
    }
}

function postedEvent(p) {
    const c = channelById(p.channel_id);
    const author = userById(p.user_id);
    emit('posted', {channel_display_name: c.display_name, channel_name: c.name, channel_type: c.type,
        post: JSON.stringify(p), sender_name: `@${author.username}`, set_online: true, team_id: c.team_id,
        mentions: JSON.stringify([S.readerId])}, {channel_id: c.id});
}

function onUpgrade(req, socket) {
    const url = new URL(req.url, 'http://x');
    record(req, url, 'ws');
    if (url.pathname !== '/api/v4/websocket') {
        socket.end('HTTP/1.1 404 Not Found\r\n\r\n');
        return;
    }
    if (Date.now() < refuseUntil) {
        socket.end('HTTP/1.1 503 Service Unavailable\r\n\r\n');
        return;
    }
    if (!authorized(req)) {
        socket.end('HTTP/1.1 401 Unauthorized\r\n\r\n');
        return;
    }
    const wantId = url.searchParams.get('connection_id');
    const wantSeq = Number(url.searchParams.get('sequence_number') || 0);
    let s = wantId ? sessions[wantId] : null;
    const resumable = s && !s.conn && s.buf.some((m) => m.seq === wantSeq);
    if (!resumable) {
        s = newSession();
    }
    const conn = accept(req, socket, (text) => inbound.push({t: Date.now(), connection_id: s.id, frame: json(text) ?? text}),
        () => {
            if (s.conn === conn) {
                s.conn = null;
            }
        });
    if (!conn) {
        return;
    }
    s.conn = conn;
    if (resumable) {
        for (const m of s.buf.filter((x) => x.seq >= wantSeq)) {
            conn.send(m);
        }
    } else {
        deliver(s, {event: 'hello', data: {connection_id: s.id, server_version: '11.11.4.41981771094.fake.false',
            server_hostname: 'fake-rocky'}, broadcast: {omit_users: null, user_id: S.readerId, channel_id: '',
            team_id: '', connection_id: '', omit_connection_id: ''}});
    }
}

// ---------- request log ----------

function record(req, url, port, res) {
    const query = {};
    for (const [k, v] of url.searchParams) {
        query[k] = v;
    }
    const entry = {t: Date.now(), port, method: req.method, path: url.pathname, query,
        has_auth: Boolean(req.headers.authorization), if_none_match: req.headers['if-none-match'] || ''};
    log.push(entry);
    res?.on('finish', () => {
        entry.status = res.statusCode;
    });
}

// ---------- REST ----------

const routes = [];
function route(method, pattern, handler) {
    routes.push({method, re: new RegExp(`^/api/v4${pattern}$`), handler});
}

route('GET', '/users/me', (req, res) => send(res, 200, S.users.reader));
route('GET', '/system/ping', (req, res) => send(res, 200, {status: 'OK'}));
route('GET', '/config/client', (req, res) => send(res, 200, clientConfig()));
route('GET', '/license/client', (req, res) => send(res, 200, {IsLicensed: 'false'}));

route('GET', '/teams/name/([a-z0-9-]+)', (req, res, m) => {
    const t = Object.values(S.teams).find((x) => x.name === m[1]);
    if (!t) {
        return apiError(res, 404, 'team not found');
    }
    if (t === team() && revoked === 'reader-removed') {
        return apiError(res, 403, 'no permission');
    }
    return send(res, 200, t);
});
route('GET', '/teams/([a-z0-9]+)/channels/name/([a-z0-9_-]+)', (req, res, m) => {
    const c = Object.values(S.channels).find((x) => x.team_id === m[1] && x.name === m[2]);
    if (!readerCanReadChannel(c)) {
        return apiError(res, c ? 403 : 404, 'channel not found');
    }
    return send(res, 200, c);
});
// api4 getPublicChannelsForTeam: type O, not deleted, ordered by display name, paged. Policy-enforced
// and group-constrained channels are included, as on Rocky.
route('GET', '/teams/([a-z0-9]+)/channels', (req, res, m, q) => {
    const t = Object.values(S.teams).find((x) => x.id === m[1]);
    if (!t || !teamMember(t, S.readerId)) {
        return apiError(res, 403, 'no permission');
    }
    const per = Number(q.get('per_page') || 60);
    const page = Number(q.get('page') || 0);
    const list = Object.values(S.channels).filter((c) => c.team_id === t.id && c.type === 'O' && !c.delete_at).
        sort((a, b) => a.display_name.localeCompare(b.display_name));
    return send(res, 200, list.slice(page * per, (page + 1) * per));
});
route('GET', '/teams/([a-z0-9]+)', (req, res, m) => {
    const t = Object.values(S.teams).find((x) => x.id === m[1]);
    if (!t) {
        return apiError(res, 404, 'team');
    }
    return teamMember(t, S.readerId) ? send(res, 200, t) : apiError(res, 403, 'no permission');
});
route('GET', '/teams/([a-z0-9]+)/members/([a-z0-9]+)', (req, res, m) => {
    const t = Object.values(S.teams).find((x) => x.id === m[1]);
    const tm = t && teamMember(t, m[2] === 'me' ? S.readerId : m[2]);
    return tm ? send(res, 200, tm) : apiError(res, t ? 404 : 404, 'team member');
});
route('GET', '/channels/([a-z0-9]+)/members/([a-z0-9]+)', (req, res, m) => {
    const c = channelById(m[1]);
    const cm = c && channelMember(c, m[2] === 'me' ? S.readerId : m[2]);
    return cm ? send(res, 200, cm) : apiError(res, c ? 404 : 404, 'channel member');
});
route('GET', '/channels/([a-z0-9]+)', (req, res, m) => {
    const c = channelById(m[1]);
    return readerCanReadChannel(c) ? send(res, 200, c) : apiError(res, c ? 403 : 404, 'channel');
});
route('GET', '/channels/([a-z0-9]+)/posts', (req, res, m, q) => {
    const c = channelById(m[1]);
    if (!readerCanReadChannel(c)) {
        return apiError(res, c ? 403 : 404, 'channel');
    }
    // api4/post.go HandleEtag: 304 when If-None-Match matches, else the ETag header on the list.
    const etag = postsEtag(c, q.get('collapsedThreads') === 'true');
    if (req.headers['if-none-match'] === etag) {
        res.writeHead(304, {ETag: etag});
        return res.end();
    }
    return held(q.get('since') ? 'since' : 'posts', q, () => channelPosts(c, q), res, {ETag: etag}, c.id);
});
route('GET', '/posts/([a-z0-9]+)', (req, res, m) => {
    const p = S.posts[m[1]];
    if (!p || p.delete_at) {
        return apiError(res, 404, 'post');
    }
    return readerCanReadChannel(channelById(p.channel_id)) ? send(res, 200, p) : apiError(res, 403, 'post');
});
route('GET', '/posts/([a-z0-9]+)/thread', (req, res, m, q) => {
    const p = S.posts[m[1]];
    if (!p || p.delete_at) {
        return apiError(res, 404, 'post');
    }
    if (!readerCanReadChannel(channelById(p.channel_id))) {
        return apiError(res, 403, 'post');
    }
    const root = p.root_id ? S.posts[p.root_id] : p;
    return held('thread', q, () => threadOf(root, q), res);
});
route('GET', '/posts/([a-z0-9]+)/files/info', (req, res, m) => {
    const p = S.posts[m[1]];
    if (!p) {
        return apiError(res, 404, 'post');
    }
    return send(res, 200, p.file_ids.map((f) => S.files[f]));
});
route('GET', '/files/([a-z0-9]+)(/thumbnail|/preview)?', (req, res, m) => {
    const f = S.files[m[1]];
    if (!f) {
        return apiError(res, 404, 'file');
    }
    return readerCanReadChannel(channelById(f.channel_id)) ? send(res, 200, S.png) : apiError(res, 403, 'file');
});
route('GET', '/users/([a-z0-9]+)', (req, res, m) => {
    const u = userById(m[1]);
    return u ? send(res, 200, u) : apiError(res, 404, 'user');
});
route('GET', '/users/([a-z0-9]+)/image', (req, res, m) => (userById(m[1]) ? send(res, 200, S.png) : apiError(res, 404, 'user')));
route('POST', '/users/ids', (req, res, m, q, body) => send(res, 200, (json(body) || []).map(userById).filter(Boolean)));
route('POST', '/users/usernames', (req, res, m, q, body) => {
    const names = json(body) || [];
    return send(res, 200, Object.values(S.users).filter((u) => names.includes(u.username)));
});
route('POST', '/users/status/ids', (req, res, m, q, body) => send(res, 200, (json(body) || []).map((uid) =>
    ({user_id: uid, status: 'online', manual: false, last_activity_at: Date.now()}))));
route('GET', '/emoji', (req, res) => send(res, 200, Object.values(S.emojis)));
route('GET', '/emoji/name/([a-z0-9_+-]+)', (req, res, m) => {
    const e = S.emojis[m[1]];
    return e ? send(res, 200, e) : apiError(res, 404, 'emoji');
});
route('GET', '/emoji/([a-z0-9]+)', (req, res, m) => {
    const e = Object.values(S.emojis).find((x) => x.id === m[1]);
    return e ? send(res, 200, e) : apiError(res, 404, 'emoji');
});
route('GET', '/emoji/([a-z0-9]+)/image', (req, res, m) => (Object.values(S.emojis).some((x) => x.id === m[1]) ?
    send(res, 200, S.png) : apiError(res, 404, 'emoji')));

function clientConfig() {
    return {Version: '11.11.4', BuildNumber: '41981771094', SiteName: 'Rocky Linux Mattermost',
        DefaultClientLocale: 'en', EnableCustomEmoji: 'true', FeatureFlagBurnOnRead: 'true',
        CollapsedThreads: S.collapsedThreads, TeammateNameDisplay: 'username',
        EnableSignUpWithEmail: 'true', EnableSignInWithEmail: 'true', ShowEmailAddress: 'true',
        SupportEmail: 'CANARY_config_supportemail@example.invalid', DiagnosticId: 'CANARY_config_diagnosticid',
        WebsocketURL: `ws://127.0.0.1:${ports.ws}`, WebsocketPort: String(ports.ws), WebsocketSecurePort: '443',
        EnableMobileFileDownload: 'true',
        ...(S.abac === null ? {} : {EnableAttributeBasedAccessControl: S.abac})};
}

async function held(kind, q, compute, res, headers = {}, channelId = '') {
    // The snapshot is taken on arrival and released later: changes made during the hold must
    // reach the viewer through the live stream, or they are lost.
    const body = compute();
    if (hold && hold.match === kind && Number(q.get('per_page') || q.get('perPage') || 60) >= hold.minPerPage &&
        (!hold.channel || hold.channel === channelId)) {
        const {ms, status} = hold;
        hold = null;
        holding++;
        await new Promise((r) => setTimeout(r, ms));
        holding--;
        if (status) {
            return apiError(res, status, 'held read'); // a one-off upstream failure
        }
    }
    send(res, 200, body, headers);
}

async function onApi(req, res) {
    const url = new URL(req.url, 'http://x');
    record(req, url, 'api', res);
    const body = await readBody(req);
    const r = routes.find((x) => x.method === req.method && x.re.test(url.pathname));
    if (!authorized(req)) {
        return apiError(res, 401, 'session expired');
    }
    // Every response carries a session cookie, as Rocky's do; it must never reach a viewer.
    res.setHeader('Set-Cookie', 'MMAUTHTOKEN=CANARY_upstream_cookie; Path=/; HttpOnly');
    if (r) {
        return r.handler(req, res, r.re.exec(url.pathname), url.searchParams, body);
    }
    if (req.method !== 'GET') {
        // Accept and record writes, as Rocky would for a member: see the header comment.
        return send(res, 201, {});
    }
    return apiError(res, 404, 'not found');
}

// ---------- control ----------

function newId() {
    return id('live', ids++);
}

// Channel lifecycle, with Rocky's event scoping (app/channel.go): converted is team-wide; deleted
// and restored are team-wide for type O; updated goes to members; created only to its creator.
function channelOp(b, now) {
    const c = S.channels[b.channel];
    if (b.op !== 'channel_create' && !c) {
        throw new Error(`unknown channel ${b.channel}`);
    }
    switch (b.op) {
    case 'channel_create': {
        const n = {...S.channels.web, id: id('chan', `${b.channel}-${now}`), name: b.name || b.channel,
            display_name: b.display, header: `${b.display} header`, create_at: now, update_at: now, last_post_at: 0};
        S.channels[b.channel] = n;
        if (b.member) {
            S.memberOf.add(b.channel);
        }
        return n;
    }
    case 'channel_rename':
        Object.assign(c, {display_name: b.display ?? c.display_name, name: b.name ?? c.name, update_at: now});
        emit('channel_updated', {channel: JSON.stringify(c)}, {channel_id: c.id});
        return c;
    case 'channel_convert':
        Object.assign(c, {type: 'P', update_at: now});
        emit('channel_converted', {channel_id: c.id, channel_type: 'P'}, {team_id: c.team_id});
        return c;
    case 'channel_archive':
    case 'channel_restore': {
        const open = c.type === 'O';
        c.delete_at = b.op === 'channel_archive' ? now : 0;
        c.update_at = now;
        const event = b.op === 'channel_archive' ? 'channel_deleted' : 'channel_restored';
        emit(event, {channel_id: c.id, delete_at: c.delete_at}, open ? {team_id: c.team_id} : {channel_id: c.id});
        return c;
    }
    case 'channel_set':
        // A silent change (no event), e.g. a policy applied or a type fixed up in the database.
        Object.assign(c, b.fields);
        return c;
    case 'membership': {
        // Someone joins or leaves a channel (app/channel.go:3092-3101): the channel's remaining
        // members get user_removed with data.user_id; the removed user gets a targeted one with
        // data.channel_id. Default: the reader.
        const uid = b.user ? S.users[b.user].id : S.readerId;
        if (b.member) {
            if (uid === S.readerId) {
                S.memberOf.add(b.channel);
            }
            emit('user_added', {user_id: uid, team_id: c.team_id}, {channel_id: c.id});
        } else {
            if (uid === S.readerId) {
                S.memberOf.delete(b.channel);
            }
            emit('user_removed', {user_id: uid, remover_id: S.users.alice.id}, {channel_id: c.id});
            emit('user_removed', {channel_id: c.id, remover_id: S.users.alice.id}, {user_id: uid});
        }
        return {};
    }
    case 'channel_member_updated': {
        // E.g. the reader changes notification settings: not an access change.
        const cm = channelMember(c, S.readerId);
        emit('channel_member_updated', {channelMember: JSON.stringify(cm)}, {user_id: S.readerId});
        return {};
    }
    default:
        throw new Error(`unknown op ${b.op}`);
    }
}

function mutate(b) {
    const now = b.at ?? Date.now();
    const emitIt = b.emit !== false;
    const P = (name) => S.posts[S.named[name] || name];
    if (b.op.startsWith('channel_') || b.op === 'membership' || b.op === 'channel_member_updated') {
        return channelOp(b, now);
    }
    switch (b.op) {
    case 'burst': {
        // n edits to existing-or-new posts in one channel, each with its own update_at, no events.
        const c = S.channels[b.channel];
        let last;
        for (let i = 0; i < b.n; i++) {
            last = mutate({op: 'post', channel: b.channel, user: 'carol', message: `${b.message || 'burst'} ${i}`,
                at: now - b.n + i, emit: false});
        }
        c.last_post_at = now;
        return last;
    }
    case 'purge': {
        // Permanent delete: the row is gone, nothing is emitted (the ETag can go backwards).
        const p = P(b.post);
        delete S.posts[p.id];
        return p;
    }
    case 'file_remove': {
        const f = S.files[b.file];
        delete S.files[b.file];
        return f;
    }
    case 'post': {
        const c = S.channels[b.channel || 'town-square'];
        const root = b.root ? P(b.root) : null;
        c.last_post_at = now;
        if (!root) {
            c.last_root_post_at = now;
        }
        const p = {...P('root0'), id: newId(), create_at: now, update_at: now, edit_at: 0, delete_at: 0,
            user_id: S.users[b.user || 'alice'].id, channel_id: c.id, root_id: root ? root.id : '',
            message: b.message, type: b.type || '', props: b.props || {}, file_ids: [], metadata: {},
            reply_count: 0, last_reply_at: 0, participants: null};
        delete p.has_reactions;
        S.posts[p.id] = p;
        if (b.name) {
            S.named[b.name] = p.id;
        }
        if (root) {
            bumpThread(S, p);
            root.update_at = now;
        }
        if (emitIt) {
            postedEvent(p);
        }
        return p;
    }
    case 'edit': {
        const p = P(b.post);
        Object.assign(p, {message: b.message, edit_at: now, update_at: now});
        if (emitIt) {
            emit('post_edited', {post: JSON.stringify(p)}, {channel_id: p.channel_id});
        }
        return p;
    }
    case 'delete': {
        const p = P(b.post);
        Object.assign(p, {delete_at: now, update_at: now});
        if (p.root_id) {
            bumpThread(S, p);
            S.posts[p.root_id].update_at = now;
        }
        if (emitIt) {
            emit('post_deleted', {post: JSON.stringify(p)}, {channel_id: p.channel_id, contains_sanitized_data: true});
            emit('post_deleted', {post: JSON.stringify(p), delete_by: S.users.reader.id},
                {channel_id: p.channel_id, contains_sensitive_data: true});
        }
        return p;
    }
    case 'react':
    case 'unreact': {
        const p = P(b.post);
        const uid = S.users[b.user || 'alice'].id;
        let reaction;
        if (b.op === 'react') {
            addReaction(p, uid, b.emoji, now);
            reaction = p.metadata.reactions[p.metadata.reactions.length - 1];
        } else {
            reaction = p.metadata.reactions.find((r) => r.user_id === uid && r.emoji_name === b.emoji);
            p.metadata.reactions = p.metadata.reactions.filter((r) => r !== reaction);
            p.has_reactions = p.metadata.reactions.length > 0;
            reaction = {...reaction, delete_at: now, update_at: now};
        }
        p.update_at = now;
        if (emitIt) {
            emit(b.op === 'react' ? 'reaction_added' : 'reaction_removed', {reaction: JSON.stringify(reaction)},
                {channel_id: p.channel_id});
        }
        return reaction;
    }
    case 'hostile':
        return hostile(b.name, now);
    default:
        throw new Error(`unknown op ${b.op}`);
    }
}

// Events Rocky may send to the reader's socket that must never reach a viewer.
function hostile(name, now) {
    const tsId = ts().id;
    const reader = S.users.reader.id;
    const ephemeral = {...S.posts[S.named.root0], id: newId(), create_at: now, update_at: now,
        message: 'CANARY_ephemeral', type: 'system_ephemeral', props: {}, metadata: {}};
    const events = {
        ephemeral: () => emit('ephemeral_message', {post: JSON.stringify(ephemeral)}, {user_id: reader, channel_id: tsId}),
        typing: () => emit('typing', {parent_id: '', user_id: S.users.mallory.id}, {channel_id: tsId}),
        status: () => emit('status_change', {status: 'online', user_id: S.users.mallory.id}, {user_id: reader}),
        preferences: () => emit('preferences_changed', {preferences: JSON.stringify([{user_id: reader,
            category: 'CANARY_pref', name: 'x', value: 'CANARY_pref_value'}])}, {user_id: reader}),
        thread_personal: () => emit('thread_updated', {thread: JSON.stringify({id: S.named.threadT,
            unread_replies: 7, unread_mentions: 3, CANARY_thread_personal: true})}, {user_id: reader, team_id: team().id}),
        other_channel: () => mutate({op: 'post', channel: 'group-x', user: 'mallory', message: 'CANARY_live_group'}),
        policy_channel: () => mutate({op: 'post', channel: 'policy-x', user: 'mallory', message: 'CANARY_live_policy'}),
        archived_channel: () => mutate({op: 'post', channel: 'archived-x', user: 'mallory', message: 'CANARY_live_archived'}),
        gm: () => mutate({op: 'post', channel: 'gm-x', user: 'mallory', message: 'CANARY_live_gm'}),
        channel_created: () => emit('channel_created', {channel_id: S.channels['private-x'].id, team_id: team().id},
            {user_id: reader}),
        private_channel: () => mutate({op: 'post', channel: 'private-x', user: 'mallory', message: 'CANARY_live_private'}),
        dm: () => mutate({op: 'post', channel: 'dm-x', user: 'mallory', message: 'CANARY_live_dm'}),
        other_team: () => mutate({op: 'post', channel: 'other-team', user: 'mallory', message: 'CANARY_live_otherteam'}),
        burn: () => mutate({op: 'post', user: 'bob', type: 'burn_on_read', message: 'CANARY_live_burn'}),
        preview: () => mutate({op: 'post', user: 'bob', message: 'live preview',
            props: {previewed_post: S.named.private1}}),
        action: () => mutate({op: 'post', user: 'bob', message: 'live action', props: {attachments: [{text: 'x',
            actions: [{id: 'a', name: 'A', type: 'button', cookie: 'CANARY_live_cookie',
                integration: {url: 'http://10.0.0.5/CANARY_live_action', context: {k: 'CANARY_live_ctx'}}}]}]}}),
        targeted_in_ts: () => emit('posted', {post: JSON.stringify({...ephemeral, type: '', message: 'CANARY_targeted'}),
            channel_type: 'O', channel_name: ts().name, channel_display_name: ts().display_name, team_id: team().id,
            sender_name: '@alice'}, {channel_id: tsId, user_id: reader}),
    };
    if (!events[name]) {
        throw new Error(`unknown hostile ${name}`);
    }
    // A hostile post made via mutate() still lands in Town Square's REST state on purpose.
    return events[name]() ?? {};
}

function revoke(mode) {
    revoked = mode === 'restore' ? '' : mode;
    if (mode === 'token') {
        for (const s of Object.values(sessions)) {
            s.conn?.close(1008);
        }
    } else if (mode === 'channel-private') {
        // Converting keeps members: the reader can still read everything. Only the type says "stop".
        ts().type = 'P';
        emit('channel_converted', {channel_id: ts().id}, {team_id: team().id});
    } else if (mode === 'team-restricted') {
        // Team stays type O but stops being open to join; the reader is still a member.
        team().allow_open_invite = false;
        emit('update_team', {team: JSON.stringify(team())}, {team_id: team().id});
    } else if (mode === 'reader-removed') {
        emit('user_removed', {channel_id: ts().id, remover_id: S.users.alice.id}, {user_id: S.readerId});
        emit('leave_team', {team_id: team().id, user_id: S.readerId}, {user_id: S.readerId});
    } else if (mode === 'restore') {
        ts().type = 'O';
        team().allow_open_invite = true;
    } else {
        throw new Error(`unknown revoke mode ${mode}`);
    }
}

async function onControl(req, res) {
    const url = new URL(req.url, 'http://x');
    const b = json(await readBody(req)) || {};
    try {
        switch (`${req.method} ${url.pathname}`) {
        case 'POST /reset':
            reset();
            return send(res, 200, {});
        case 'GET /world':
            return send(res, 200, {named: S.named, users: Object.fromEntries(Object.entries(S.users).map(([k, u]) => [k, u.id])),
                channels: Object.fromEntries(Object.entries(S.channels).map(([k, c]) => [k, c.id])),
                teams: Object.fromEntries(Object.entries(S.teams).map(([k, t]) => [k, t.id])),
                files: Object.keys(S.files), emojis: Object.fromEntries(Object.entries(S.emojis).map(([k, e]) => [k, e.id]))});
        case 'GET /post':
            return send(res, 200, S.posts[S.named[url.searchParams.get('id')] || url.searchParams.get('id')] || null);
        case 'GET /requests':
            return send(res, 200, log.slice(Number(url.searchParams.get('since') || 0)));
        case 'GET /ws':
            return send(res, 200, {connected: Object.values(sessions).filter((s) => s.conn).length, inbound});
        case 'POST /mutate':
            return send(res, 200, mutate(b));
        case 'POST /ws/drop':
            refuseUntil = Date.now() + Number(b.refuse_ms || 0);
            for (const s of Object.values(sessions)) {
                s.conn?.close(1001);
                if (!b.keep_id) {
                    delete sessions[s.id];
                }
            }
            return send(res, 200, {});
        case 'GET /hold':
            return send(res, 200, {armed: Boolean(hold), holding});
        case 'POST /hold':
            // min_per_page lets a test hold a viewer's page read but not the gateway's 1-post probe.
            // status answers the held read with that error instead of the page.
            hold = {ms: Number(b.ms), match: b.match, minPerPage: Number(b.min_per_page || 0), status: Number(b.status || 0),
                channel: b.channel ? S.channels[b.channel].id : ''};
            return send(res, 200, {});
        case 'POST /revoke':
            revoke(b.mode);
            return send(res, 200, {});
        case 'POST /config':
            if ('CollapsedThreads' in b) {
                S.collapsedThreads = b.CollapsedThreads;
            }
            if ('EnableAttributeBasedAccessControl' in b) { // null omits the key; any other value is sent as given
                S.abac = b.EnableAttributeBasedAccessControl;
            }
            emit('config_changed', {config: clientConfig()}, {});
            return send(res, 200, clientConfig());
        default:
            return send(res, 404, {error: 'unknown control route'});
        }
    } catch (e) {
        return send(res, 400, {error: String(e.message)});
    }
}

// ---------- start ----------

const ports = {};
function listen(name, server) {
    return new Promise((resolve) => server.listen(0, '127.0.0.1', () => {
        ports[name] = server.address().port;
        resolve();
    }));
}

const api = http.createServer(onApi);
api.on('upgrade', (req, socket) => {
    record(req, new URL(req.url, 'http://x'), 'api');
    socket.end('HTTP/1.1 404 Not Found\r\n\r\n');
});
const wsServer = http.createServer((req, res) => {
    record(req, new URL(req.url, 'http://x'), 'ws');
    apiError(res, 404, 'websocket host');
});
wsServer.on('upgrade', onUpgrade);
const control = http.createServer(onControl);

Promise.all([listen('api', api), listen('ws', wsServer), listen('control', control)]).then(() => {
    process.stdout.write(JSON.stringify(ports) + '\n');
});
