// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.
// Modified for the read-only mirror.

import React from 'react';
import {FormattedMessage} from 'react-intl';
import {useSelector} from 'react-redux';

import {getIsLhsOpen} from 'selectors/lhs';

import NotifyCounts from 'components/notify_counts';
import MenuIcon from 'components/widgets/icons/menu_icon';

import {isReadOnlyMirror} from 'utils/read_only_mirror';

type Props = {
    actions: {
        toggleLhs: (e?: React.MouseEvent<HTMLButtonElement, MouseEvent>) => void;
    };
};

const CollapseLhsButton: React.FunctionComponent<Props> = (props: Props) => {
    const isOpen = useSelector(getIsLhsOpen);
    return (
        <button
            key='navbar-toggle-sidebar'
            type='button'
            id={isReadOnlyMirror ? 'mirror-channel-toggle' : undefined}
            aria-controls={isReadOnlyMirror ? 'SidebarContainer' : undefined}
            aria-expanded={isReadOnlyMirror ? isOpen : undefined}
            className='navbar-toggle'
            data-toggle='collapse'
            data-target='#sidebar-nav'
            onClick={props.actions.toggleLhs}
        >
            <span className='sr-only'>
                <FormattedMessage
                    id='navbar.toggle2'
                    defaultMessage='Toggle sidebar'
                />
            </span>
            <MenuIcon className='style--none icon icon__menu icon--sidebarHeaderTextColor'/>
            {!isReadOnlyMirror && <NotifyCounts/>}
        </button>
    );
};

export default CollapseLhsButton;
