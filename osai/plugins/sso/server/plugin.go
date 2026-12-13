// OSAI Defense sign-in plugin: starts and ends the one sign-in trip across
// chat, forum and website, serves account controls, profile sync for the
// trusted clients, and the OSAI look. Contract: osai/SSO-CONTRACT.md.
package main

import (
	"crypto/subtle"
	"embed"
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin"
)

//go:embed assets
var assets embed.FS

const (
	pluginBase   = "/plugins/org.osaidefense.sso"
	returnCookie = "osai_return"
	// set by the chat web app on native "Log out"; the next page load runs the sign-out trip
	signoutCookie = "osai_signout"
	chainedKey    = "chained:"
	chainedTTL    = 30 * 24 * 3600
	maxReturnLen  = 2048
)

type configuration struct {
	ForumOrigin      string
	WWWOrigin        string
	RocketOrigin     string // empty until Rocket.Chat joins the sign-in trip
	ProfileClientIDs string
	TeamName         string
	LegacyChatOrigin string
	V2ChatOrigin     string
	V2ForumOrigin    string
	V2WWWOrigin      string
	V2RocketOrigin   string
}

type Plugin struct {
	plugin.MattermostPlugin
	mu  sync.RWMutex
	cfg *configuration
}

func (p *Plugin) OnConfigurationChange() error {
	cfg := new(configuration)
	if err := p.API.LoadPluginConfiguration(cfg); err != nil {
		return err
	}
	for _, o := range cfg.hops() {
		if o == "" {
			return fmt.Errorf("invalid origin %q", o)
		}
	}
	if err := cfg.validateV2(); err != nil {
		return err
	}
	p.mu.Lock()
	p.cfg = cfg
	p.mu.Unlock()
	return nil
}

func (p *Plugin) config() *configuration {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.cfg
}

// canonicalOrigin returns "https://host[:port]" (lowercase) for an https origin, else "".
func canonicalOrigin(raw string) string {
	u, err := url.Parse(strings.TrimRight(raw, "/"))
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" {
		return ""
	}
	return "https://" + strings.ToLower(u.Host)
}

func (p *Plugin) chatOrigin() string {
	o := canonicalOrigin(p.config().LegacyChatOrigin)
	if o != "" {
		return o
	}
	o = canonicalOrigin(*p.API.GetConfig().ServiceSettings.SiteURL)
	if o == "" {
		panic("SiteURL must be an https origin")
	}
	return o
}

// safeReturn accepts absolute https URLs on the three configured origins, and
// chat-relative paths ("/public/..."), which resolve against the chat origin.
func (p *Plugin) safeReturn(raw string) string {
	cfg := p.config()
	chat := p.chatOrigin()
	if raw == "" || len(raw) > maxReturnLen || strings.ContainsAny(raw, "\\") {
		return chat + "/"
	}
	if strings.HasPrefix(raw, "/") && !strings.HasPrefix(raw, "//") {
		raw = chat + raw
	}
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			return chat + "/"
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" || u.Host == "" {
		return chat + "/"
	}
	origin := "https://" + strings.ToLower(u.Host)
	for _, ok := range append(cfg.hops(), chat) {
		if origin == ok {
			return raw
		}
	}
	return chat + "/"
}

// chain is the trip FORUM -> WWW [-> ROCKET] -> ret; each hop signs in or out, then follows return.
func (p *Plugin) chain(step, ret string) string {
	next := ret
	for _, o := range slices.Backward(p.config().hops()) {
		next = o + "/auth/osai/" + step + "?return=" + url.QueryEscape(next)
	}
	return next
}

// hops are the other sites' origins in trip order; Rocket.Chat only once RocketOrigin is set.
func (c *configuration) hops() []string {
	h := []string{canonicalOrigin(c.ForumOrigin), canonicalOrigin(c.WWWOrigin)}
	if c.RocketOrigin != "" {
		h = append(h, canonicalOrigin(c.RocketOrigin))
	}
	return h
}

func setCookie(w http.ResponseWriter, name, value string, maxAge int, httpOnly bool) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", MaxAge: maxAge,
		Secure: true, HttpOnly: httpOnly, SameSite: http.SameSiteLaxMode})
}

func noStore(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
}

func (p *Plugin) ServeHTTP(c *plugin.Context, w http.ResponseWriter, r *http.Request) {
	userID := r.Header.Get("Mattermost-User-Id")
	if p.serveV2(c, w, r, userID) {
		return
	}
	switch r.URL.Path {
	case "/signin":
		p.startSignin(c, w, r, userID, "/login")
	case "/signup":
		p.startSignin(c, w, r, userID, "/signup_user_complete")
	case "/continue":
		p.continueSignin(c, w, r, userID)
	case "/signout":
		p.signout(c, w, r)
	case "/account":
		p.account(w, r, userID)
	case "/theme.css":
		p.serveAsset(w, "assets/theme.css", "text/css; charset=utf-8")
	case "/favicon.svg":
		p.serveAsset(w, "assets/favicon.svg", "image/svg+xml")
	case "/fonts/public-sans.woff2":
		p.serveAsset(w, "assets/fonts/public-sans-latin-wght-normal.woff2", "font/woff2")
	case "/fonts/source-serif-4.woff2":
		p.serveAsset(w, "assets/fonts/source-serif-4-latin-opsz-normal.woff2", "font/woff2")
	case "/api/v1/status":
		p.status(c, w, userID)
	case "/api/v1/nickname":
		p.setNickname(w, r, userID)
	case "/api/v1/profiles":
		p.profiles(w, r)
	case "/api/v1/grant":
		p.grant(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (p *Plugin) serveAsset(w http.ResponseWriter, name, ctype string) {
	b, err := assets.ReadFile(name)
	if err != nil {
		panic(err) // embedded at build time; missing means a broken build
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Cache-Control", "public, max-age=3600")
	_, _ = w.Write(b)
}

func (p *Plugin) markChained(sessionID string) {
	if sessionID == "" {
		return
	}
	if err := p.API.KVSetWithExpiry(chainedKey+sessionID, []byte("1"), chainedTTL); err != nil {
		p.API.LogError("mark chained failed", "err", err.Error())
	}
}

// startSignin: with a chat session go straight through the trip; otherwise
// remember where to return and show the native login or signup page.
func (p *Plugin) startSignin(c *plugin.Context, w http.ResponseWriter, r *http.Request, userID, page string) {
	noStore(w)
	ret := p.safeReturn(r.URL.Query().Get("return"))
	if userID != "" {
		p.markChained(c.SessionId)
		http.Redirect(w, r, p.chain("login", ret), http.StatusFound)
		return
	}
	setCookie(w, returnCookie, url.QueryEscape(ret), 1800, true)
	http.Redirect(w, r, p.chatOrigin()+page, http.StatusFound)
}

// continueSignin runs once per chat session after a native login or signup.
func (p *Plugin) continueSignin(c *plugin.Context, w http.ResponseWriter, r *http.Request, userID string) {
	noStore(w)
	if userID == "" {
		http.Redirect(w, r, p.chatOrigin()+"/login", http.StatusFound)
		return
	}
	ret := p.safeReturn(r.URL.Query().Get("return"))
	if ck, err := r.Cookie(returnCookie); err == nil {
		if v, err := url.QueryUnescape(ck.Value); err == nil {
			ret = p.safeReturn(v)
		}
		setCookie(w, returnCookie, "", -1, true)
	}
	p.markChained(c.SessionId)
	http.Redirect(w, r, p.chain("login", ret), http.StatusFound)
}

func (p *Plugin) signout(c *plugin.Context, w http.ResponseWriter, r *http.Request) {
	noStore(w)
	ret := p.safeReturn(r.URL.Query().Get("return"))
	if c.SessionId != "" {
		if err := p.API.RevokeSession(c.SessionId); err != nil {
			p.API.LogError("revoke session failed", "err", err.Error())
		}
		_ = p.API.KVDelete(chainedKey + c.SessionId)
	}
	setCookie(w, model.SessionCookieToken, "", -1, true)
	setCookie(w, model.SessionCookieUser, "", -1, false)
	setCookie(w, model.SessionCookieCsrf, "", -1, false)
	setCookie(w, returnCookie, "", -1, true)
	setCookie(w, signoutCookie, "", -1, false)
	http.Redirect(w, r, p.chain("logout", ret), http.StatusFound)
}

func writeJSON(w http.ResponseWriter, v any) {
	noStore(w)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (p *Plugin) status(c *plugin.Context, w http.ResponseWriter, userID string) {
	p.writeStatus(c, w, userID, false, false)
}

func (p *Plugin) writeStatus(c *plugin.Context, w http.ResponseWriter, userID string, shared, pending bool) {
	if userID == "" || c.SessionId == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	v, err := p.API.KVGet(chainedKey + c.SessionId)
	if err != nil {
		http.Error(w, "kv error", http.StatusInternalServerError)
		return
	}
	status := map[string]bool{"chain": v == nil}
	if shared {
		status["shared"] = true
		status["chain"] = status["chain"] || pending
	}
	writeJSON(w, status)
}

// DisplayName is the one name all three sites show: nickname, else username.
// Chat matches it because full names are hidden (PrivacySettings.ShowFullName=false).
func DisplayName(u *model.User) string {
	if n := strings.TrimSpace(u.Nickname); n != "" {
		return n
	}
	return u.Username
}

type profile struct {
	MMUserID    string `json:"mm_user_id"`
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
	Active      bool   `json:"active"`
}

// client authenticates a trusted site's back-channel call (Basic client id and secret).
func (p *Plugin) client(w http.ResponseWriter, r *http.Request) (string, bool) {
	id, secret, ok := r.BasicAuth()
	allowed := false
	for _, a := range strings.Split(p.config().ProfileClientIDs, ",") {
		if a = strings.TrimSpace(a); ok && a != "" && a == id {
			allowed = true
		}
	}
	if allowed {
		app, err := p.API.GetOAuthApp(id)
		allowed = err == nil && app.ClientSecret != "" &&
			subtle.ConstantTimeCompare([]byte(app.ClientSecret), []byte(secret)) == 1
	}
	if !allowed {
		w.Header().Set("WWW-Authenticate", `Basic realm="osai"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}
	return id, allowed
}

// grant tells a site, once, which browser session stands behind the
// prompt=none authorization it just redeemed (by its state).
func (p *Plugin) grant(w http.ResponseWriter, r *http.Request) {
	id, ok := p.client(w, r)
	if !ok {
		return
	}
	g, expiresAt, found, err := p.grantFor(id, r.URL.Query().Get("state"))
	if err != nil {
		p.API.LogError("grant lookup failed", "err", err.Error())
		http.Error(w, "grant lookup failed", http.StatusInternalServerError)
		return
	}
	if !found {
		http.NotFound(w, r)
		return
	}
	writeJSON(w, map[string]any{"grant": g.Grant, "mm_user_id": g.UserID, "expires_at": expiresAt})
}

type endedEntry struct {
	Grant string `json:"grant"`
	endedGrant
}

// profiles lets the trusted clients pull name and status changes, and the
// browser sessions (grants) that ended.
func (p *Plugin) profiles(w http.ResponseWriter, r *http.Request) {
	if _, ok := p.client(w, r); !ok {
		return
	}
	since, err := strconv.ParseInt(r.URL.Query().Get("since"), 10, 64)
	if err != nil || since < 0 {
		since = 0
	}
	out := []profile{}
	cursor := since
	if err := p.sweepLive(time.Now()); err != nil {
		p.API.LogError("ended session sweep failed", "err", err.Error())
		http.Error(w, "ended session sweep failed", http.StatusServiceUnavailable)
		return
	}
	ended, _, err := p.endedGrants()
	if err != nil {
		http.Error(w, "ended session record failed", http.StatusInternalServerError)
		return
	}
	endedOut := []endedEntry{}
	for grant, e := range ended {
		if e.At >= since {
			endedOut = append(endedOut, endedEntry{grant, e})
			cursor = max(cursor, e.At)
		}
	}
	for page := 0; ; page++ {
		users, appErr := p.API.GetUsers(&model.UserGetOptions{Page: page, PerPage: 200})
		if appErr != nil {
			http.Error(w, "user list failed", http.StatusInternalServerError)
			return
		}
		for _, u := range users {
			if u.IsBot || u.UpdateAt < since {
				continue
			}
			out = append(out, profile{u.Id, u.Username, DisplayName(u), u.DeleteAt == 0})
			cursor = max(cursor, u.UpdateAt)
		}
		if len(users) < 200 {
			break
		}
	}
	writeJSON(w, map[string]any{"cursor": cursor, "users": out, "ended_sessions": endedOut})
}

var accountPage = template.Must(template.ParseFS(assets, "assets/account.html"))

func (p *Plugin) account(w http.ResponseWriter, r *http.Request, userID string) {
	cfg := p.config()
	p.renderAccount(w, r, userID, p.chatOrigin(), pluginBase, cfg.ForumOrigin, cfg.WWWOrigin, cfg.RocketOrigin)
}

func (p *Plugin) renderAccount(w http.ResponseWriter, r *http.Request, userID, chat, routeBase, forum, www, rocket string) {
	noStore(w)
	if userID == "" {
		http.Redirect(w, r, chat+routeBase+"/signin?return="+url.QueryEscape(chat+routeBase+"/account"), http.StatusFound)
		return
	}
	u, appErr := p.API.GetUser(userID)
	if appErr != nil {
		http.Error(w, "user lookup failed", http.StatusInternalServerError)
		return
	}
	cfg := p.config()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = accountPage.Execute(w, map[string]string{
		"Username": u.Username, "DisplayName": DisplayName(u), "Nickname": u.Nickname,
		"Chat": chat, "Forum": canonicalOrigin(forum), "WWW": canonicalOrigin(www),
		"Rocket": canonicalOrigin(rocket), "Team": cfg.TeamName, "Base": pluginBase, "AuthBase": routeBase,
	})
}

// setNickname: the plugin router only passes Mattermost-User-Id on a POST that
// carried the session's CSRF token, so a cross-site form cannot reach here signed in.
func (p *Plugin) setNickname(w http.ResponseWriter, r *http.Request, userID string) {
	if r.Method != http.MethodPost {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	if userID == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	var body struct {
		Nickname string `json:"nickname"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	nick := strings.TrimSpace(body.Nickname)
	if utf8.RuneCountInString(nick) > model.UserNicknameMaxRunes {
		http.Error(w, "display name too long", http.StatusBadRequest)
		return
	}
	u, appErr := p.API.GetUser(userID)
	if appErr != nil {
		http.Error(w, "user lookup failed", http.StatusInternalServerError)
		return
	}
	u.Nickname = nick
	if u, appErr = p.API.UpdateUser(u); appErr != nil {
		http.Error(w, appErr.Message, http.StatusBadRequest)
		return
	}
	writeJSON(w, map[string]string{"display_name": DisplayName(u)})
}

// UserHasBeenCreated gives every new account the OSAI theme and the community team.
func (p *Plugin) UserHasBeenCreated(c *plugin.Context, user *model.User) {
	p.applyDefaults(user.Id)
}

func (p *Plugin) applyDefaults(userID string) {
	theme, err := assets.ReadFile("assets/theme.json")
	if err != nil {
		panic(err)
	}
	if appErr := p.API.UpdatePreferencesForUser(userID, []model.Preference{{
		UserId: userID, Category: model.PreferenceCategoryTheme, Name: "", Value: string(theme),
	}}); appErr != nil {
		p.API.LogError("set theme failed", "user_id", userID, "err", appErr.Error())
	}
	team, appErr := p.API.GetTeamByName(p.config().TeamName)
	if appErr != nil {
		p.API.LogError("team lookup failed", "team", p.config().TeamName, "err", appErr.Error())
		return
	}
	if _, appErr := p.API.CreateTeamMember(team.Id, userID); appErr != nil {
		p.API.LogError("join team failed", "user_id", userID, "err", appErr.Error())
	}
}

func main() {
	plugin.ClientMain(&Plugin{})
}
