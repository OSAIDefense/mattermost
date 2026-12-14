// Seed world for the fake Rocky upstream.
//
// Conventions the tests rely on:
// - Every value a mirror viewer must never receive contains "CANARY_".
// - Every id of an object a mirror viewer must never receive starts with "zzleak".
// - The reader account's id and username contain "canaryreader".
// Legitimate Town Square content contains none of these.
'use strict';

const crypto = require('node:crypto');

// Mattermost ids are 26 chars of [a-z0-9].
function id(prefix, n) {
    return (prefix + crypto.createHash('sha256').update(`${prefix}:${n}`).digest('hex')).slice(0, 26);
}

const READER_ID = 'canaryreader' + 'a'.repeat(14);

function user(key, opts = {}) {
    const leak = Boolean(opts.leak);
    const uid = opts.id || id(leak ? 'zzleak' : 'user', key);
    const username = opts.username || key;
    return {
        id: uid,
        create_at: 1700000000000,
        update_at: 1700000000000,
        delete_at: 0,
        username,
        auth_data: `CANARY_authdata_${key}`,
        auth_service: '',
        email: `CANARY_email_${key}@example.invalid`,
        email_verified: true,
        nickname: opts.nickname || '',
        first_name: opts.first || key[0].toUpperCase() + key.slice(1),
        last_name: opts.last || 'Fixture',
        position: `CANARY_position_${key}`,
        roles: 'system_user',
        props: {customStatus: `{"text":"CANARY_status_${key}"}`},
        notify_props: {email: 'true', mention_keys: `CANARY_mentionkeys_${key}`, push: 'mention'},
        last_password_update: 1700000000000,
        last_picture_update: 1700000000001,
        locale: 'en',
        timezone: {automaticTimezone: '', manualTimezone: '', useAutomaticTimezone: 'true'},
        mfa_active: false,
        disable_welcome_email: false,
    };
}

function post(fields) {
    return {
        id: fields.id,
        create_at: fields.create_at,
        update_at: fields.update_at || fields.create_at,
        edit_at: 0,
        delete_at: 0,
        is_pinned: false,
        user_id: fields.user_id,
        channel_id: fields.channel_id,
        root_id: fields.root_id || '',
        original_id: '',
        message: fields.message,
        type: fields.type || '',
        props: fields.props || {},
        hashtags: '',
        file_ids: fields.file_ids || [],
        pending_post_id: '',
        reply_count: 0,
        last_reply_at: 0,
        participants: null,
        metadata: fields.metadata || {},
    };
}

// A 1x1 PNG, used for avatars, files, thumbnails, previews and emoji images.
const PNG = Buffer.from(
    'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==',
    'base64');

// opts.gap: number of hidden posts per gap; opts.gapType: their post type.
function seed(opts = {}, now = Date.now()) {
    const t0 = now - (2 * 60 * 60 * 1000);
    const users = {
        alice: user('alice'),
        bob: user('bob'),
        carol: user('carol'),
        dave: user('dave'),

        // Town Square member who never posts: not "proven" by any post, so never served.
        erin: user('erin', {leak: true, username: 'zzleakerin'}),

        // Appears only outside Town Square.
        mallory: user('mallory', {leak: true, username: 'zzleakmallory'}),
        reader: user('reader', {id: READER_ID, username: 'canaryreader'}),
    };
    users.reader.email = 'CANARY_reader@example.invalid';
    const authors = ['alice', 'bob', 'carol', 'dave'];

    const teams = {
        osai: {id: id('team', 'osai'), name: 'osai', display_name: 'OSAI', type: 'O', allow_open_invite: true,
            email: 'CANARY_team_email@example.invalid', invite_id: 'CANARY_team_invite',
            company_name: '', allowed_domains: '', description: '', create_at: 1700000000000,
            update_at: 1700000000000, delete_at: 0, group_constrained: false, policy_id: null},
        other: {id: id('zzleak', 'team-other'), name: 'zzleakteam', display_name: 'CANARY_team_other', type: 'O',
            allow_open_invite: true, email: '', invite_id: '', company_name: '', allowed_domains: '',
            description: '', create_at: 1700000000000, update_at: 1700000000000, delete_at: 0},
    };

    function channel(key, teamKey, type, name, display, leak, extra = {}) {
        return {id: id(leak ? 'zzleak' : 'chan', key), team_id: teams[teamKey].id, type, name,
            display_name: display, header: leak ? `CANARY_header_${key}` : `${display} header`,
            purpose: leak ? `CANARY_purpose_${key}` : '', create_at: 1700000000000, update_at: 1700000000000,
            delete_at: 0, last_post_at: 0, total_msg_count: 0, creator_id: '', shared: false,
            group_constrained: null, policy_id: null, policy_enforced: false, last_root_post_at: 0, ...extra};
    }

    // The mirror shows exactly two pinned channels, both joined: town-square (displayed "General", as
    // on Rocky) and web. Everything else must never reach a viewer: other public channels joined
    // (off-topic) or not (help-desk), public ones that are archived, policy-enforced or
    // group-constrained, and the private/group/direct ones the reader IS a member of.
    const channels = {
        'town-square': channel('town-square', 'osai', 'O', 'town-square', 'General', false),
        web: channel('web', 'osai', 'O', 'web', 'Web', false),
        'off-topic': channel('off-topic', 'osai', 'O', 'zzleakofftopic', 'CANARY_chan_offtopic', true),
        'help-desk': channel('help-desk', 'osai', 'O', 'zzleakhelpdesk', 'CANARY_chan_helpdesk', true),
        'archived-x': channel('archived-x', 'osai', 'O', 'zzleakarchived', 'CANARY_chan_archived', true, {delete_at: 1700000000001}),
        'policy-x': channel('policy-x', 'osai', 'O', 'zzleakpolicy', 'CANARY_chan_policy', true, {policy_enforced: true, policy_id: 'zzleakpolicyid'}),
        'group-x': channel('group-x', 'osai', 'O', 'zzleakgroup', 'CANARY_chan_group', true, {group_constrained: true}),
        'private-x': channel('private-x', 'osai', 'P', 'zzleakprivate', 'CANARY_chan_private', true),
        'gm-x': channel('gm-x', 'osai', 'G', 'zzleakgm', 'CANARY_chan_gm', true),
        'dm-x': channel('dm-x', 'osai', 'D', `${users.reader.id}__${users.mallory.id}`, '', true),
        'other-team': channel('other-team', 'other', 'O', 'town-square', 'CANARY_chan_otherteam', true),
    };
    channels['dm-x'].team_id = '';
    channels['gm-x'].team_id = '';
    const ts = channels['town-square'].id;

    // Channels the reader is a member of (Rocky's websocket delivers channel events only for these).
    const memberOf = new Set(Object.keys(channels).filter((k) => k !== 'help-desk'));

    const emojis = {
        fixture_emoji: {id: id('emoji', 'fixture'), creator_id: users.alice.id, name: 'fixture_emoji',
            create_at: 1700000000000, update_at: 1700000000000, delete_at: 0},
        zzleak_emoji: {id: id('zzleak', 'emoji'), creator_id: users.mallory.id, name: 'zzleak_emoji',
            create_at: 1700000000000, update_at: 1700000000000, delete_at: 0},
    };

    const files = {};
    function file(key, channelKey, ownerKey, postId) {
        const legit = channels[channelKey].id.startsWith('chan');
        const f = {id: id(legit ? 'file' : 'zzleak', key), user_id: users[ownerKey].id,
            post_id: postId, channel_id: channels[channelKey].id, create_at: t0, update_at: t0, delete_at: 0,
            name: legit ? 'diagram.png' : 'CANARY_file_name.png', extension: 'png',
            size: PNG.length, mime_type: 'image/png', width: 1, height: 1, has_preview_image: true,
            mini_preview: null, remote_id: '', archived: false};
        files[f.id] = f;
        return f;
    }

    const posts = {};
    const named = {};
    function add(p, name) {
        posts[p.id] = p;
        if (name) {
            named[name] = p.id;
        }
        return p;
    }

    // Town Square: 64 roots, newest last. Specials sit in the newest 20 (rendered without
    // scrolling); hostile ones at 44-48 (inside the first page of 30, off the first screen).
    for (let i = 0; i < 64; i++) {
        const author = users[authors[i % 4]];
        add(post({id: id('post', `ts-${i}`), create_at: t0 + (i * 60000), user_id: author.id, channel_id: ts,
            message: `Town Square message ${i}`}), `root${i}`);
    }
    const alias = (name, root) => {
        named[name] = named[root];
        return posts[named[root]];
    };

    // Thread T: three replies, a reaction on reply 1.
    const threadT = alias('threadT', 'root58');
    threadT.message = 'Thread root T';
    for (let k = 1; k <= 3; k++) {
        add(post({id: id('post', `t-reply-${k}`), create_at: threadT.create_at + (k * 10000),
            user_id: users[authors[k % 4]].id, channel_id: ts, root_id: threadT.id,
            message: `Thread T reply ${k}`}), `reply${k}`);
    }
    addReaction(posts[named.reply1], users.bob.id, 'smile', t0);

    const reactRoot = alias('reactRoot', 'root52');
    addReaction(reactRoot, users.alice.id, '+1', t0);
    addReaction(reactRoot, users.carol.id, 'fixture_emoji', t0);
    reactRoot.metadata.emojis = [emojis.fixture_emoji];

    const fileRoot = alias('fileRoot', 'root53');
    const f = file('ts-diagram', 'town-square', 'carol', fileRoot.id);
    fileRoot.file_ids = [f.id];
    fileRoot.message = 'Town Square message 53 with attachment';
    fileRoot.metadata.files = [f];

    const emojiRoot = alias('emojiRoot', 'root54');
    emojiRoot.message = 'Town Square message 54 :fixture_emoji:';
    emojiRoot.metadata.emojis = [emojis.fixture_emoji];

    const systemRoot = alias('systemRoot', 'root55');
    systemRoot.type = 'system_join_channel';
    systemRoot.message = 'dave joined the channel.';
    systemRoot.props = {username: 'dave'};

    // Hostile items inside Town Square.
    const burnRoot = alias('burnRoot', 'root44');
    burnRoot.type = 'burn_on_read';
    burnRoot.message = 'CANARY_burn_root';
    const burnThread = alias('burnThread', 'root45');
    burnThread.message = 'Burn thread root';
    add(post({id: id('zzleak', 'burn-reply'), create_at: burnThread.create_at + 5000, user_id: users.bob.id,
        channel_id: ts, root_id: burnThread.id, type: 'burn_on_read', message: 'CANARY_burn_reply'}), 'burnReply');

    // Posts outside Town Square.
    const priv = add(post({id: id('zzleak', 'private-1'), create_at: t0, user_id: users.mallory.id,
        channel_id: channels['private-x'].id, message: 'CANARY_post_private'}), 'private1');
    file('private-file', 'private-x', 'mallory', priv.id);
    priv.file_ids = Object.keys(files).filter((fid) => files[fid].channel_id === channels['private-x'].id);
    for (const key of ['off-topic', 'help-desk', 'archived-x', 'policy-x', 'group-x', 'gm-x']) {
        add(post({id: id('zzleak', `${key}-1`), create_at: t0, user_id: users.mallory.id,
            channel_id: channels[key].id, message: `CANARY_post_${key}`}), key.replace('-x', '').replace('-', '') + '1');
    }

    // Web: 70 roots (history paging), a thread, a reaction and a file.
    for (let i = 0; i < 70; i++) {
        add(post({id: id('post', `web-${i}`), create_at: t0 + (i * 60000) + 30000, user_id: users[authors[i % 4]].id,
            channel_id: channels.web.id, message: `Web message ${i}`}), `web${i}`);
    }
    add(post({id: id('post', 'web-reply'), create_at: posts[named.web69].create_at + 1000, user_id: users.bob.id,
        channel_id: channels.web.id, root_id: named.web69, message: 'Web reply'}), 'webReply');
    addReaction(posts[named.web68], users.carol.id, 'smile', t0);
    const webFile = file('web-diagram', 'web', 'bob', posts[named.web67].id);
    Object.assign(posts[named.web67], {file_ids: [webFile.id], metadata: {files: [webFile]},
        message: 'Web message 67 with attachment'});

    add(post({id: id('zzleak', 'dm-1'), create_at: t0, user_id: users.mallory.id,
        channel_id: channels['dm-x'].id, message: 'CANARY_post_dm'}), 'dm1');
    add(post({id: id('zzleak', 'otherteam-1'), create_at: t0, user_id: users.mallory.id,
        channel_id: channels['other-team'].id, message: 'CANARY_post_otherteam'}), 'otherteam1');

    // A permalink preview of the private post (message text kept id-free so text stays legitimate).
    const previewRoot = alias('previewRoot', 'root46');
    previewRoot.message = 'See the linked post';
    previewRoot.props = {previewed_post: priv.id};
    previewRoot.metadata.embeds = [{type: 'permalink', data: {post_id: priv.id, post: {...priv},
        team_name: 'osai', channel_display_name: 'CANARY_chan_private', channel_type: 'P', channel_id: priv.channel_id}}];

    // Interactive message buttons carrying an integration secret and an action cookie.
    const actionRoot = alias('actionRoot', 'root47');
    actionRoot.props = {attachments: [{text: 'Deploy approval', actions: [{id: 'approve', name: 'Approve',
        type: 'button', cookie: 'CANARY_action_cookie',
        integration: {url: 'http://10.0.0.5/CANARY_action_url', context: {secret: 'CANARY_action_context'}}}]}]};

    // A link preview of a private-network URL.
    const embedRoot = alias('embedRoot', 'root48');
    embedRoot.message = 'Internal link';
    embedRoot.metadata.embeds = [{type: 'opengraph', url: 'http://10.0.0.5/CANARY_private_embed',
        data: {title: 'CANARY_og_title', url: 'http://10.0.0.5/CANARY_private_embed'}}];


    // A plain @mention, for the profile popover.
    alias('mentionRoot', 'root49').message = '@alice can you check this?';

    // Optional runs of hidden posts: one newer than every visible root (initial page) and one
    // between roots 20 and 21 (history paging).
    for (let k = 0; k < (opts.gap || 0); k++) {
        for (const [where, base] of [['top', posts[named.root63].create_at], ['mid', posts[named.root20].create_at]]) {
            const burn = opts.gapType === 'burn_on_read';
            add(post({id: id(burn ? 'zzleak' : 'gap', `${where}-${k}`), create_at: base + 100 + (k * 10),
                user_id: users.dave.id, channel_id: ts, type: opts.gapType,
                message: burn ? `CANARY_gap_burn_${k}` : 'dave joined the channel.', props: burn ? {} : {username: 'dave'}}));
        }
    }

    const state = {users, teams, channels, emojis, files, posts, named, png: PNG, readerId: READER_ID, memberOf};
    for (const p of Object.values(posts)) {
        if (p.root_id) {
            bumpThread(state, p);
        }
    }
    return state;
}

function addReaction(p, userId, emoji, at) {
    p.metadata.reactions = (p.metadata.reactions || []).concat({user_id: userId, post_id: p.id, emoji_name: emoji,
        create_at: at, update_at: at, delete_at: 0, remote_id: '', channel_id: p.channel_id});
    p.has_reactions = true;
}

function bumpThread(state, reply) {
    const root = state.posts[reply.root_id];
    const replies = Object.values(state.posts).filter((r) => r.root_id === root.id && !r.delete_at);
    root.reply_count = replies.length;
    root.last_reply_at = Math.max(0, ...replies.map((r) => r.create_at));

    // Rocky stamps every post of a thread with the thread's reply count; the webapp's live
    // reply counter reads it from the incoming reply.
    for (const r of replies) {
        r.reply_count = root.reply_count;
    }
    reply.reply_count = root.reply_count;
    root.participants = [...new Set(replies.map((r) => r.user_id))].map((uid) =>
        Object.values(state.users).find((u) => u.id === uid));
}

module.exports = {seed, id, addReaction, bumpThread, READER_ID};
