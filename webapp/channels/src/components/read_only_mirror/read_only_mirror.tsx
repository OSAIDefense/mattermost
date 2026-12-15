// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.
// Modified for read-only mirror navigation.

import React, {useEffect, useLayoutEffect, useState} from 'react';
import {useSelector} from 'react-redux';
import {Link, Redirect, matchPath, useLocation} from 'react-router-dom';

import type {Channel} from '@mattermost/types/channels';
import type {ClientConfig, ClientLicense} from '@mattermost/types/config';
import type {Post} from '@mattermost/types/posts';
import type {Team} from '@mattermost/types/teams';

import {GeneralTypes, TeamTypes, UserTypes} from 'mattermost-redux/action_types';
import {selectChannel} from 'mattermost-redux/actions/channels';
import {selectTeam} from 'mattermost-redux/actions/teams';
import {Client4} from 'mattermost-redux/client';
import {getCurrentChannel} from 'mattermost-redux/selectors/entities/channels';

import {emitBrowserWindowResized} from 'actions/views/browser';
import {selectPostAndHighlight} from 'actions/views/rhs';
import * as WebSocketActions from 'actions/websocket_actions';
import {getIsRhsExpanded, getSelectedPostId} from 'selectors/rhs';
import {getIsMobileView} from 'selectors/views/browser';
import store from 'stores/redux_store';

import ChannelHeader from 'components/channel_header';
import {CenterChannelFrame} from 'components/channel_layout/center_channel/center_channel';
import {ChannelLayout} from 'components/channel_layout/channel_controller';
import ModalController from 'components/modal_controller';
import PostView from 'components/post_view';
import RhsThread from 'components/rhs_thread';
import RootProvider from 'components/root/root_provider';
import Sidebar from 'components/sidebar';
import {WithUserTheme} from 'components/theme_provider/theme_context';

import {ID_PATH_PATTERN} from 'utils/path';

import './read_only_mirror.scss';

const channelPath = '/osai/channels/town-square';
const discussionOrigin = 'https://chat.rockylinux.org';
const discussionPostId = new RegExp(`^${ID_PATH_PATTERN}$`);
const viewerId = 'mirror-local-viewer';

type Bootstrap = {
    team: Team;
    channel: Channel;
    channels?: Channel[];
    channels_generation?: number;
    config: Partial<ClientConfig>;
    license: Partial<ClientLicense>;
};

function channelForPath(channels: Channel[], pathname: string) {
    return channels.find(({name}) => pathname === `/osai/channels/${name}`);
}

async function bootstrap(signal: AbortSignal) {
    const response = await fetch('/api/v4/mirror/bootstrap', {credentials: 'omit', redirect: 'error', signal});
    if (!response.ok) {
        throw new Error('General is unavailable');
    }
    const {team, channel, channels, config, license, channels_generation: channelsGeneration}: Bootstrap = await response.json();
    if (team?.name !== 'osai' || !team.id || !config || !license || channel?.name !== 'town-square') {
        throw new Error('Unexpected mirror configuration');
    }
    const legacy = channels === undefined && channelsGeneration === undefined;
    const liveCatalog = typeof channelsGeneration === 'number' && Number.isSafeInteger(channelsGeneration) && channelsGeneration > 0;
    if (!legacy && !liveCatalog) {
        throw new Error('Unexpected mirror catalog generation');
    }
    const publicChannels = WebSocketActions.validateMirrorChannels(legacy ? [channel] : channels, team.id, channel.id);
    signal.throwIfAborted();

    Client4.readOnly = true;
    Client4.includeCookies = false;
    Client4.setAuthHeader = false;

    store.dispatch({
        type: GeneralTypes.CLIENT_CONFIG_RECEIVED,
        data: {
            ...config,
            WebsocketURL: '',
            PluginsEnabled: 'false',
            EnableUserStatuses: 'false',
            EnableOnboardingFlow: 'false',
            EnableTutorial: 'false',
        },
    });
    store.dispatch({type: GeneralTypes.CLIENT_LICENSE_RECEIVED, data: license});
    store.dispatch({
        type: UserTypes.RECEIVED_ME,
        data: {id: viewerId, username: 'viewer', first_name: 'Viewer', locale: 'en', roles: '', timezone: {}},
    });
    store.dispatch({type: TeamTypes.RECEIVED_TEAM, data: team});
    store.dispatch({type: TeamTypes.RECEIVED_MY_TEAM_MEMBER, data: {team_id: team.id, user_id: viewerId, roles: '', delete_at: 0}});

    store.dispatch(selectTeam(team));
    WebSocketActions.receiveMirrorChannels(publicChannels);
    const {pathname} = window.location;
    const permalink = matchPath(pathname, {path: `/osai/pl/:postid(${ID_PATH_PATTERN})`, exact: true});
    const selected = channelForPath(publicChannels, pathname)?.id || ((pathname === '/' || permalink) ? channel.id : '');
    store.dispatch(selectChannel(selected));
    return {publicChannels, anchorId: channel.id, liveCatalog};
}

function isLiveDiscussionPost(post: Post | undefined, channelId: string): post is Post {
    return Boolean(post && post.channel_id === channelId && post.delete_at === 0 &&
        post.state !== 'DELETED' && discussionPostId.test(post.id));
}

function JoinDiscussion({href}: {href: string}) {
    return (
        <footer className='read-only-mirror__discussion'>
            <a
                id='mirror-join-discussion'
                className='btn btn-primary'
                href={href}
                rel='noreferrer'
                referrerPolicy='no-referrer'
            >
                {'Join the Conversation'}
            </a>
        </footer>
    );
}

function Timeline({channelId, channels, postId}: {channelId: string; channels: Channel[]; postId?: string}) {
    const post = useSelector((state: ReturnType<typeof store.getState>) => (postId ? state.entities.posts.posts[postId] : undefined));
    const [postUnavailable, setPostUnavailable] = useState(false);
    const authorized = post && channels.some(({id}) => id === post.channel_id);
    const canShowPost = authorized && !post.delete_at && post.channel_id === channelId;

    useLayoutEffect(() => {
        if (postId && !post) {
            const controller = new AbortController();
            setPostUnavailable(false);
            WebSocketActions.resolveMirrorPermalink(postId, controller.signal).then((available) => {
                if (!controller.signal.aborted && !available) {
                    setPostUnavailable(true);
                }
            });
            return () => controller.abort();
        }
        if (post && authorized && !post.delete_at && post.channel_id !== channelId) {
            WebSocketActions.selectMirrorChannel(post.channel_id);
        } else if (post?.root_id && canShowPost) {
            store.dispatch(selectPostAndHighlight(post));
        }
        return undefined;
    }, [authorized, canShowPost, channelId, channels, postId, post]);

    if (postId && (postUnavailable || (post && (!authorized || post.delete_at > 0)))) {
        return (
            <p role='status'>
                {'This message is unavailable. '}
                <Link to={channelPath}>{'Back to General'}</Link>
            </p>
        );
    }
    if (postId && !canShowPost) {
        return <p role='status'>{'Loading message…'}</p>;
    }

    return (
        <PostView
            channelId={channelId}
            focusedPostId={post?.root_id || postId}
        />
    );
}

export default function ReadOnlyMirror() {
    const {pathname} = useLocation();
    const channel = useSelector(getCurrentChannel);
    const isMobileView = useSelector(getIsMobileView);
    const selectedPostId = useSelector(getSelectedPostId);
    const connected = useSelector((state: ReturnType<typeof store.getState>) => state.websocket.connected);
    const drawerOpen = useSelector((state: ReturnType<typeof store.getState>) => state.views.lhs.isOpen);
    const postsLoaded = useSelector((state: ReturnType<typeof store.getState>) => Boolean(channel && state.entities.posts.postsInChannel[channel.id]));
    const expanded = useSelector(getIsRhsExpanded);
    const [bootstrapFailed, setBootstrapFailed] = useState(false);
    const [channels, setChannels] = useState<Channel[]>([]);
    const displayChannel = channels.find(({id}) => id === channel?.id);
    const homeRoute = pathname === '/';

    const permalinkId = matchPath<{postid: string}>(pathname, {path: `/osai/pl/:postid(${ID_PATH_PATTERN})`, exact: true})?.params.postid;
    const requested = channelForPath(channels, pathname);
    const activeRoute = Boolean(permalinkId || (requested && requested.id === channel?.id));
    const showThread = Boolean(displayChannel && activeRoute && postsLoaded && selectedPostId);
    const permalinkPost = useSelector((state: ReturnType<typeof store.getState>) =>
        (permalinkId ? state.entities.posts.posts[permalinkId] : undefined));
    const threadRoot = useSelector((state: ReturnType<typeof store.getState>) =>
        (selectedPostId ? state.entities.posts.posts[selectedPostId] : undefined));
    let discussionHref: string | undefined;
    if (connected && activeRoute && postsLoaded && displayChannel && !(isMobileView && drawerOpen)) {
        const {id, name} = displayChannel;
        const livePermalink = isLiveDiscussionPost(permalinkPost, id) ? permalinkPost : undefined;
        const liveRoot = isLiveDiscussionPost(threadRoot, id) && !threadRoot.root_id ? threadRoot : undefined;

        if (name === 'town-square' || name === 'web') {
            if (showThread && liveRoot && (!permalinkId || livePermalink)) {
                const postId = livePermalink?.root_id === liveRoot.id ? livePermalink.id : liveRoot.id;
                discussionHref = `${discussionOrigin}/osai/pl/${postId}`;
            } else if (!showThread && livePermalink) {
                discussionHref = `${discussionOrigin}/osai/pl/${livePermalink.id}`;
            } else if (!showThread && !permalinkId) {
                discussionHref = `${discussionOrigin}/osai/channels/${name}`;
            }
        }
    }

    useLayoutEffect(() => {
        if (requested) {
            WebSocketActions.selectMirrorChannel(requested.id);
        } else if (permalinkId) {
            WebSocketActions.selectMirrorPermalinkChannel();
        } else if (!homeRoute) {
            WebSocketActions.selectMirrorChannel('');
        }
    }, [requested, permalinkId, homeRoute]);

    useEffect(() => {
        const controller = new AbortController();
        document.body.classList.add('read-only-mirror-page', 'channel-view');
        const resize = () => store.dispatch(emitBrowserWindowResized());
        window.addEventListener('resize', resize);
        resize();
        let retry: number | undefined;
        let retryDelay = 1000;
        const scheduleRestart = () => {
            if (!controller.signal.aborted) {
                window.clearTimeout(retry);
                setChannels([]);
                retry = window.setTimeout(start, retryDelay);
                retryDelay = Math.min(retryDelay * 2, 4000);
            }
        };
        const start = async () => {
            try {
                const {publicChannels, anchorId, liveCatalog} = await bootstrap(controller.signal);
                if (!controller.signal.aborted) {
                    setBootstrapFailed(false);
                    setChannels(publicChannels);
                    WebSocketActions.initializeMirror(publicChannels, anchorId, liveCatalog, setChannels, scheduleRestart);
                }
            } catch {
                if (!controller.signal.aborted) {
                    setBootstrapFailed(true);
                    scheduleRestart();
                }
            }
        };
        start();

        return () => {
            window.clearTimeout(retry);
            document.body.classList.remove('read-only-mirror-page', 'channel-view');
            window.removeEventListener('resize', resize);
            controller.abort();
            WebSocketActions.close();
        };
    }, []);

    return (
        <RootProvider>
            <WithUserTheme>
                {!connected && <p role='status'>{bootstrapFailed ? 'General is unavailable. Reconnecting…' : 'Connecting to the General mirror…'}</p>}
                {connected &&
                    <div className={`main-wrapper read-only-mirror${showThread ? ' read-only-mirror--has-thread' : ''}`}>
                        <ChannelLayout sidebar={<Sidebar mirrorChannels={channels}/>}>
                            <CenterChannelFrame
                                lhsOpen={drawerOpen}
                                isMobileView={isMobileView}
                            >
                                <div className='read-only-mirror__content'>
                                    <main
                                        className='read-only-mirror__timeline center-channel'
                                        id='app-content'
                                    >
                                        {!isMobileView && <ChannelHeader/>}
                                        {homeRoute && <Redirect to={channelPath}/>}
                                        {!homeRoute && !requested && (!permalinkId || !displayChannel) &&
                                            <p role='status'>
                                                {'This channel or message is unavailable. '}
                                                <Link to={channelPath}>{'Back to General'}</Link>
                                            </p>}
                                        {activeRoute && displayChannel && (postsLoaded ? (
                                            <Timeline
                                                key={`${displayChannel.id}:${permalinkId || ''}`}
                                                channelId={displayChannel.id}
                                                channels={channels}
                                                postId={permalinkId}
                                            />
                                        ) : <p role='status'>{'Loading channel…'}</p>)}
                                        {!showThread && discussionHref && <JoinDiscussion href={discussionHref}/>}
                                    </main>
                                    {showThread &&
                                        <aside
                                            className={`read-only-mirror__thread sidebar--right resize-disabled${expanded ? ' expanded' : ''}`}
                                            aria-labelledby='rhsPanelTitle'
                                        >
                                            <div className='post-right__container'>
                                                <RhsThread/>
                                                {discussionHref && <JoinDiscussion href={discussionHref}/>}
                                            </div>
                                        </aside>
                                    }
                                </div>
                            </CenterChannelFrame>
                        </ChannelLayout>
                        <ModalController/>
                    </div>
                }
            </WithUserTheme>
        </RootProvider>
    );
}
