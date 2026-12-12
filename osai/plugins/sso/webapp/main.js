// OSAI Defense sign-in, chat side. Plain script, no build step.
// 1. After a native chat login or signup, run the sign-in trip once per chat session
//    so the forum and website are signed in too.
// 2. A native chat "Log out" runs the sign-out trip so the forum and website sign out too
//    (via the osai_signout cookie; see below).
// 3. Adds "Account (all OSAI sites)" to the main menu.
// Skipped in the desktop app, where links to other hosts open the system browser.
(function () {
    var ID = 'org.osaidefense.sso';
    var BASE = '/plugins/' + ID;

    function inDesktopApp() {
        return Boolean(window.desktop) || /Mattermost\/|Electron\//.test(navigator.userAgent);
    }

    function Plugin() {}

    Plugin.prototype.initialize = function (registry, store) {
        registry.registerMainMenuAction('Account (all OSAI sites)', function () {
            window.location.assign(BASE + '/account');
        });
        if (inDesktopApp()) {
            return;
        }
        var SIGNOUT = 'osai_signout';
        if (document.cookie.split('; ').indexOf(SIGNOUT + '=1') !== -1) {
            window.location.assign(BASE + '/signout?return=' + encodeURIComponent(window.location.origin + '/'));
            return;
        }

        // The plugin loads before login too, so check each time a user becomes signed in.
        var checkedFor = null;
        function maybeChain() {
            var id = store.getState().entities.users.currentUserId;
            if (!id || id === checkedFor) {
                return;
            }
            checkedFor = id;
            fetch(BASE + '/api/v1/status', {credentials: 'same-origin'}).
                then(function (r) { return r.ok ? r.json() : null; }).
                then(function (d) {
                    if (!d || !d.chain) {
                        return;
                    }
                    // Chat's own post-login route change can cancel a navigation started
                    // at the same moment, so try again until the page actually leaves.
                    var go = function () {
                        window.location.assign(BASE + '/continue?return=' + encodeURIComponent(window.location.href));
                    };
                    go();
                    setTimeout(go, 1500);
                    setTimeout(go, 4000);
                }).
                catch(function () { /* chat keeps working; the trip runs on the next login */ });
        }
        store.subscribe(maybeChain);
        maybeChain();

        // Native "Log out": chat clears its session and reloads itself, which would cancel
        // any navigation we start. So mark the logout in a short-lived cookie; the reload
        // (nginx at "/", or this script on the logged-out page) then runs the sign-out trip.
        registry.registerReducer(function (state, action) {
            if (action && action.type === 'LOGOUT_REQUEST') {
                document.cookie = SIGNOUT + '=1; Path=/; Max-Age=120; Secure; SameSite=Lax';
            }
            return state || {};
        });
    };

    window.registerPlugin(ID, new Plugin());
}());
