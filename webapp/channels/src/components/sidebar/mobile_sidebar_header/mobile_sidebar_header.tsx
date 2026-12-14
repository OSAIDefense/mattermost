// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.
// Modified for the read-only mirror.

import React from 'react';
import type {MouseEvent, KeyboardEvent} from 'react';

import CustomStatusEmoji from 'components/custom_status/custom_status_emoji';
import CustomStatusModal from 'components/custom_status/custom_status_modal';

import {ModalIdentifiers} from 'utils/constants';
import {isReadOnlyMirror} from 'utils/read_only_mirror';

import type {PropsFromRedux} from './index';
import './mobile_sidebar_header.scss';

type Props = PropsFromRedux;

export default function MobileSidebarHeader(props: Props) {
    if (!isReadOnlyMirror && !props.username) {
        return null;
    }

    function handleCustomStatusEmojiClick(event: MouseEvent<HTMLSpanElement> | KeyboardEvent<HTMLSpanElement>) {
        event.stopPropagation();

        const customStatusInputModalData = {
            modalId: ModalIdentifiers.CUSTOM_STATUS,
            dialogType: CustomStatusModal,
        };
        props.openModal(customStatusInputModalData);
    }

    return (
        <div className='mobileSidebarHeader'>
            <h1>{props.teamDisplayName}</h1>
            <div className='mobileSidebarHeader__username'>
                {isReadOnlyMirror ? <span>{'Unofficial read-only mirror'}</span> : (
                    <>
                        <span>{'@' + props.username}</span>
                        <CustomStatusEmoji
                            showTooltip={false}
                            emojiStyle={{
                                verticalAlign: 'top',
                            }}
                            onClick={handleCustomStatusEmojiClick}
                        />
                    </>
                )}
            </div>
        </div>
    );
}
