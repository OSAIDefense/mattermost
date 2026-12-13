package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin"
)

// Shared authentication on the canonical hosts (contract section 7).
// The sign-in form itself is served by the Mattermost edge Worker; this
// plugin completes it, ends sessions, answers status and prompt=none, and
// owns the shared hint cookie. No site is visited on another site's behalf.
const (
	v2Base = "/sso/v2"
	// hintCookie is a random, non-authorizing hint on the parent domain: present
	// while this browser has a Mattermost session. Sites only use it to decide
	// when to ask Mattermost; it is never proof of anything.
	hintCookie  = "osai_s"
	grantPrefix = "v2:grant:"
	grantTTL    = 600
	endedKey    = "v2:ended"
	endedTTL    = 30 * 24 * time.Hour
	liveKey     = "v2:live"
)

func (c *configuration) v2Origins() []string {
	return []string{c.V2ForumOrigin, c.V2WWWOrigin, c.V2RocketOrigin}
}

func (c *configuration) validateV2() error {
	if c.LegacyChatOrigin != "" && canonicalOrigin(c.LegacyChatOrigin) != c.LegacyChatOrigin {
		return errors.New("invalid legacy Mattermost origin")
	}
	if c.V2ChatOrigin == "" && c.V2ForumOrigin == "" && c.V2WWWOrigin == "" && c.V2RocketOrigin == "" {
		return nil
	}
	if c.LegacyChatOrigin == "" {
		return errors.New("shared authentication requires an explicit legacy Mattermost origin")
	}
	origins := append(c.v2Origins(), c.V2ChatOrigin)
	seen := map[string]bool{c.LegacyChatOrigin: true}
	for _, origin := range c.hops() {
		seen[origin] = true
	}
	for _, origin := range origins {
		if origin == "" || canonicalOrigin(origin) != origin || seen[origin] || strings.ContainsAny(origin, "#\\") {
			return errors.New("shared authentication requires four distinct exact HTTPS origins")
		}
		seen[origin] = true
	}
	if c.hintDomain() == "" {
		return errors.New("shared authentication origins must share the Mattermost host's parent domain")
	}
	return nil
}

// hintDomain is the Mattermost host minus its first label, provided every
// shared origin is that domain or one of its subdomains.
func (c *configuration) hintDomain() string {
	host := strings.TrimPrefix(c.V2ChatOrigin, "https://")
	_, parent, ok := strings.Cut(host, ".")
	if !ok || strings.Contains(parent, ":") || !strings.Contains(parent, ".") {
		return ""
	}
	for _, origin := range c.v2Origins() {
		h := strings.TrimPrefix(origin, "https://")
		if h != parent && !strings.HasSuffix(h, "."+parent) {
			return ""
		}
	}
	return parent
}

// v2Return accepts an absolute https URL on one of the four shared origins
// (or a Mattermost-relative path). Returns into the sign-in form itself fall
// back to Mattermost's root so no completion can loop.
func (c *configuration) v2Return(raw string) string {
	fallback := c.V2ChatOrigin + "/"
	if len(raw) > maxReturnLen || strings.ContainsAny(raw, "\\") || strings.ContainsFunc(raw, func(r rune) bool {
		return r < 32 || r == 127
	}) {
		return fallback
	}
	if strings.HasPrefix(raw, "/") && !strings.HasPrefix(raw, "//") {
		raw = c.V2ChatOrigin + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" || u.Host == "" {
		return fallback
	}
	origin := "https://" + strings.ToLower(u.Host)
	if !slices.Contains(append(c.v2Origins(), c.V2ChatOrigin), origin) ||
		(raw != origin && !strings.HasPrefix(strings.ToLower(raw), origin+"/")) {
		return fallback
	}
	if origin == c.V2ChatOrigin && isSigninPath(u.Path) {
		return fallback
	}
	return raw
}

func isSigninPath(path string) bool {
	switch strings.TrimSuffix(path, "/") {
	case "/login", "/signup_user_complete", "/sso/signin", "/sso/signup", v2Base + "/signin", v2Base + "/signup":
		return true
	}
	return false
}

func (p *Plugin) serveV2(c *plugin.Context, w http.ResponseWriter, r *http.Request, userID string) bool {
	cfg := p.config()
	requestPath, explicit := strings.CutPrefix(r.URL.Path, "/v2/")
	if !explicit {
		requestPath = strings.TrimPrefix(r.URL.Path, "/")
	}
	if cfg.V2ChatOrigin == "" || !strings.EqualFold("https://"+r.Host, cfg.V2ChatOrigin) {
		if explicit {
			http.NotFound(w, r)
		}
		return explicit
	}
	switch requestPath {
	case "signin", "signup", "signout", "account", "session", "authorize", "api/v1/status", "api/v1/logout":
	default:
		if explicit {
			http.NotFound(w, r)
		}
		return explicit
	}
	noStore(w)
	w.Header().Set("Referrer-Policy", "no-referrer")
	if requestPath == "api/v1/logout" {
		// The edge routes Mattermost's own POST /api/v4/users/logout here, so a
		// native "Log out" is a shared sign-out. Mattermost only passes the user
		// on a POST that carried the session's CSRF token (or a bearer token).
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			http.Error(w, "method", http.StatusMethodNotAllowed)
			return true
		}
		if p.v2EndSession(c, w, userID) {
			writeJSON(w, map[string]string{"status": "OK"})
		}
		return true
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return true
	}
	if r.Method == http.MethodHead {
		return true
	}
	ret := cfg.v2Return(r.URL.Query().Get("return"))
	switch requestPath {
	case "signin", "signup":
		if userID != "" {
			p.v2SetHint(w, r, cfg)
			http.Redirect(w, r, ret, http.StatusFound)
			return true
		}
		if _, err := r.Cookie(model.SessionCookieToken); err != nil {
			// The edge serves the form whenever no session cookie is sent.
			http.Error(w, "the sign-in form is served by the Mattermost edge", http.StatusNotFound)
			return true
		}
		// A stale session cookie: drop it so the edge serves the form.
		p.v2ClearCookies(w, cfg)
		http.Redirect(w, r, cfg.V2ChatOrigin+v2Base+"/"+requestPath+"?return="+url.QueryEscape(ret), http.StatusFound)
	case "signout":
		if p.v2EndSession(c, w, userID) {
			http.Redirect(w, r, ret, http.StatusFound)
		}
	case "account":
		p.renderAccount(w, r, userID, cfg.V2ChatOrigin, v2Base, cfg.V2ForumOrigin, cfg.V2WWWOrigin, cfg.V2RocketOrigin)
	case "session", "api/v1/status":
		p.v2Session(w, r, cfg, userID)
	case "authorize":
		p.v2Authorize(w, r, cfg, userID, c.SessionId)
	}
	return true
}

// v2Session answers the browser's shared state to the exact shared origins.
func (p *Plugin) v2Session(w http.ResponseWriter, r *http.Request, cfg *configuration, userID string) {
	w.Header().Add("Vary", "Origin")
	if origin := r.Header.Get("Origin"); origin != "" && slices.Contains(cfg.v2Origins(), origin) {
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Access-Control-Allow-Credentials", "true")
	}
	var user *model.User
	if userID != "" {
		if u, appErr := p.API.GetUser(userID); appErr == nil && u.DeleteAt == 0 {
			user = u
		} else if appErr != nil && appErr.StatusCode != http.StatusNotFound {
			http.Error(w, "user lookup failed", http.StatusServiceUnavailable)
			return
		}
	}
	if user == nil {
		p.v2ClearHint(w, cfg)
		writeJSON(w, map[string]bool{"signed_in": false})
		return
	}
	p.v2SetHint(w, r, cfg)
	writeJSON(w, map[string]any{
		"signed_in": true, "mm_user_id": user.Id, "username": user.Username, "display_name": DisplayName(user),
	})
}

// v2Authorize gives Mattermost's OAuth authorize endpoint prompt=none
// semantics: with a session it continues to the standard endpoint (trusted
// clients get their code at once); without one it returns to the client's
// registered callback with error=login_required and never shows a page.
func (p *Plugin) v2Authorize(w http.ResponseWriter, r *http.Request, cfg *configuration, userID, sessionID string) {
	q := r.URL.Query()
	if q.Get("prompt") != "none" {
		http.Error(w, "only prompt=none is served here", http.StatusBadRequest)
		return
	}
	redirectURI := q.Get("redirect_uri")
	app, appErr := p.API.GetOAuthApp(q.Get("client_id"))
	target, err := url.Parse(redirectURI)
	if appErr != nil || err != nil || !slices.Contains(app.CallbackUrls, redirectURI) ||
		!slices.Contains(cfg.v2Origins(), target.Scheme+"://"+target.Host) {
		http.Error(w, "unknown client or callback", http.StatusBadRequest)
		return
	}
	failure := ""
	if userID == "" {
		failure = "login_required"
	} else if u, appErr := p.API.GetUser(userID); appErr != nil || u.DeleteAt != 0 {
		failure = "login_required"
	} else if !app.IsTrusted {
		failure = "consent_required"
	}
	if failure != "" {
		if failure == "login_required" {
			p.v2ClearHint(w, cfg)
		}
		values := target.Query()
		values.Set("error", failure)
		values.Set("state", q.Get("state"))
		target.RawQuery = values.Encode()
		target.Fragment = ""
		http.Redirect(w, r, target.String(), http.StatusFound)
		return
	}
	if err := p.rememberGrant(app.Id, q.Get("state"), userID, sessionID); err != nil {
		p.API.LogError("shared authorization could not record its grant", "err", err.Error())
		http.Error(w, "shared authentication is unavailable", http.StatusServiceUnavailable)
		return
	}
	q.Del("prompt")
	http.Redirect(w, r, cfg.V2ChatOrigin+"/oauth/authorize?"+q.Encode(), http.StatusFound)
}

// v2EndSession revokes this browser's Mattermost session, records the
// sign-out for the profile feed (sites end that user's sessions), and clears
// the Mattermost cookies and the shared hint.
func (p *Plugin) v2EndSession(c *plugin.Context, w http.ResponseWriter, userID string) bool {
	if c.SessionId != "" {
		// A site revoking its own exchanged OAuth token is not a sign-out: only
		// browser sessions end grants. Record first: a recorded end for a session
		// that then survives is harmless, an unrecorded one would leave sites signed in.
		session, appErr := p.API.GetSession(c.SessionId)
		if appErr != nil {
			http.Error(w, "could not read Mattermost session", http.StatusServiceUnavailable)
			return false
		}
		if session.IsOAuth {
			if err := p.API.RevokeSession(c.SessionId); err != nil {
				http.Error(w, "could not revoke Mattermost session", http.StatusServiceUnavailable)
				return false
			}
			return true
		}
		if err := p.recordEnded(c.SessionId, userID, time.Now()); err != nil {
			p.API.LogError("shared sign-out could not be recorded", "err", err.Error())
			http.Error(w, "could not record sign-out", http.StatusServiceUnavailable)
			return false
		}
		if err := p.API.RevokeSession(c.SessionId); err != nil {
			p.API.LogError("shared sign-out could not revoke Mattermost session")
			http.Error(w, "could not revoke Mattermost session", http.StatusServiceUnavailable)
			return false
		}
		_ = p.API.KVDelete(chainedKey + c.SessionId)
	}
	p.v2ClearCookies(w, p.config())
	return true
}

func (p *Plugin) v2ClearCookies(w http.ResponseWriter, cfg *configuration) {
	setCookie(w, model.SessionCookieToken, "", -1, true)
	setCookie(w, model.SessionCookieUser, "", -1, false)
	setCookie(w, model.SessionCookieCsrf, "", -1, false)
	setCookie(w, signoutCookie, "", -1, false)
	p.v2ClearHint(w, cfg)
}

func (p *Plugin) v2SetHint(w http.ResponseWriter, r *http.Request, cfg *configuration) {
	if c, err := r.Cookie(hintCookie); err == nil && c.Value != "" {
		return
	}
	value := make([]byte, 16)
	rand.Read(value)
	hours := 720
	if h := p.API.GetConfig().ServiceSettings.SessionLengthWebInHours; h != nil && *h > 0 {
		hours = *h
	}
	http.SetCookie(w, &http.Cookie{Name: hintCookie, Value: base64.RawURLEncoding.EncodeToString(value),
		Domain: cfg.hintDomain(), Path: "/", MaxAge: hours * 3600, Secure: true, SameSite: http.SameSiteLaxMode})
}

func (p *Plugin) v2ClearHint(w http.ResponseWriter, cfg *configuration) {
	http.SetCookie(w, &http.Cookie{Name: hintCookie, Value: "", Domain: cfg.hintDomain(), Path: "/",
		MaxAge: -1, Secure: true, SameSite: http.SameSiteLaxMode})
}

// A grant names one browser's Mattermost session without revealing it. A
// site learns the grant behind its sign-in from the back channel (grantFor)
// and ends exactly those local sessions when the feed reports it ended, so
// signing out on one device leaves the user's other devices signed in.
func grantID(sessionID string) string {
	sum := sha256.Sum256([]byte("osai-sso-grant:" + sessionID))
	return base64.RawURLEncoding.EncodeToString(sum[:16])
}

func grantKey(clientID, state string) string {
	sum := sha256.Sum256([]byte(state))
	return grantPrefix + clientID + ":" + base64.RawURLEncoding.EncodeToString(sum[:16])
}

type pendingGrant struct {
	Grant     string `json:"g"`
	UserID    string `json:"u"`
	SessionID string `json:"s"`
}

func (p *Plugin) rememberGrant(clientID, state, userID, sessionID string) error {
	value, err := json.Marshal(pendingGrant{grantID(sessionID), userID, sessionID})
	if err != nil {
		return err
	}
	if appErr := p.API.KVSetWithExpiry(grantKey(clientID, state), value, grantTTL); appErr != nil {
		return appErr
	}
	return nil
}

// grantFor hands the client the grant behind the authorization it just
// redeemed, once, with when its Mattermost session expires (unix ms), and
// starts watching that session (sweepLive).
func (p *Plugin) grantFor(clientID, state string) (pendingGrant, int64, bool, error) {
	var g pendingGrant
	key := grantKey(clientID, state)
	raw, appErr := p.API.KVGet(key)
	if appErr != nil {
		return g, 0, false, appErr
	}
	if raw == nil {
		return g, 0, false, nil
	}
	if appErr := p.API.KVDelete(key); appErr != nil {
		return g, 0, false, appErr
	}
	if json.Unmarshal(raw, &g) != nil {
		return g, 0, false, nil
	}
	// A sign-out may race the site's callback: never hand out an ended grant.
	session, appErr := p.API.GetSession(g.SessionID)
	if appErr != nil || session.UserId != g.UserID || session.IsExpired() {
		return g, 0, false, nil
	}
	if session.ExpiresAt <= 0 {
		return g, 0, false, errors.New("browser session has no expiry")
	}
	if err := p.updateLive(func(live map[string]pendingGrant) { live[g.Grant] = g }); err != nil {
		return g, 0, false, err
	}
	return g, session.ExpiresAt, true, nil
}

// Grants handed to sites, watched until their session ends however it ends
// (expiry, password change, an administrator's revoke): sweepLive reports
// those the plugin saw no sign-out for.
func (p *Plugin) updateLive(change func(map[string]pendingGrant)) error {
	for range 8 {
		raw, appErr := p.API.KVGet(liveKey)
		if appErr != nil {
			return appErr
		}
		live := map[string]pendingGrant{}
		if raw != nil && json.Unmarshal(raw, &live) != nil {
			return errors.New("live grant record is corrupt")
		}
		change(live)
		next, err := json.Marshal(live)
		if err != nil {
			return err
		}
		ok, appErr := p.API.KVCompareAndSet(liveKey, raw, next)
		if appErr != nil {
			return appErr
		}
		if ok {
			return nil
		}
	}
	return errors.New("live grant record is busy")
}

// sweepLive records as ended every watched grant whose session is gone,
// expired or no longer the user's. It fails rather than guess when
// Mattermost cannot answer.
func (p *Plugin) sweepLive(now time.Time) error {
	raw, appErr := p.API.KVGet(liveKey)
	if appErr != nil {
		return appErr
	}
	live := map[string]pendingGrant{}
	if raw != nil && json.Unmarshal(raw, &live) != nil {
		return errors.New("live grant record is corrupt")
	}
	ended, _, err := p.endedGrants()
	if err != nil {
		return err
	}
	var gone []string
	for id, g := range live {
		if _, done := ended[id]; !done {
			session, appErr := p.API.GetSession(g.SessionID)
			if appErr == nil && session.UserId == g.UserID && !session.IsExpired() {
				continue
			}
			if appErr != nil {
				// The plugin API reports a missing session and a failed read alike;
				// only call it ended while Mattermost still answers for its user.
				if _, userErr := p.API.GetUser(g.UserID); userErr != nil && userErr.StatusCode != http.StatusNotFound {
					return userErr
				}
			}
			if err := p.recordEnded(g.SessionID, g.UserID, now); err != nil {
				return err
			}
		}
		gone = append(gone, id)
	}
	if len(gone) == 0 {
		return nil
	}
	return p.updateLive(func(live map[string]pendingGrant) {
		for _, id := range gone {
			delete(live, id)
		}
	})
}

type endedGrant struct {
	UserID string `json:"mm_user_id"`
	At     int64  `json:"at"`
}

// endedGrants maps grant -> when its Mattermost session ended, kept 30 days.
func (p *Plugin) endedGrants() (map[string]endedGrant, []byte, error) {
	raw, appErr := p.API.KVGet(endedKey)
	if appErr != nil {
		return nil, nil, appErr
	}
	out := map[string]endedGrant{}
	if raw != nil && json.Unmarshal(raw, &out) != nil {
		return nil, nil, errors.New("ended session record is corrupt")
	}
	return out, raw, nil
}

func (p *Plugin) recordEnded(sessionID, userID string, at time.Time) error {
	for range 8 {
		current, raw, err := p.endedGrants()
		if err != nil {
			return err
		}
		cutoff := at.Add(-endedTTL).UnixMilli()
		for id, e := range current {
			if e.At < cutoff {
				delete(current, id)
			}
		}
		current[grantID(sessionID)] = endedGrant{userID, at.UnixMilli()}
		next, err := json.Marshal(current)
		if err != nil {
			return err
		}
		ok, appErr := p.API.KVCompareAndSet(endedKey, raw, next)
		if appErr != nil {
			return appErr
		}
		if ok {
			return nil
		}
	}
	return errors.New("ended session record is busy")
}
