// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.
// Modified for the read-only mirror.

import {WebSocketClient} from '@mattermost/client';

import {isReadOnlyMirror} from 'utils/read_only_mirror';

class ReadOnlyWebSocketClient extends WebSocketClient {
    override sendMessage() {
        // Native ping has its own method. The viewer sends no application actions.
    }
}

const WebClient = isReadOnlyMirror ? new ReadOnlyWebSocketClient() : new WebSocketClient();
export default WebClient;
