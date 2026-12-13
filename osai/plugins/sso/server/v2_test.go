package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

var v2Cfg = &configuration{
	LegacyChatOrigin: "https://legacy-mm.example",
	ForumOrigin:      "https://legacy-forum.example",
	WWWOrigin:        "https://legacy-www.example",
	V2ChatOrigin:     "https://mm.osai.test",
	V2ForumOrigin:    "https://forum.osai.test",
	V2WWWOrigin:      "https://osai.test",
	V2RocketOrigin:   "https://chat.osai.test",
}

func v2Plugin(t *testing.T) (*Plugin, *plugintest.API) {
	require.NoError(t, v2Cfg.validateV2())
	api := &plugintest.API{}
	hours := 24
	api.On("GetConfig").Return(&model.Config{ServiceSettings: model.ServiceSettings{
		SiteURL: &v2Cfg.V2ChatOrigin, SessionLengthWebInHours: &hours,
	}}).Maybe()
	api.On("GetUser", "ordinary").Return(&model.User{Id: "ordinary", Username: "ada", Nickname: "Ada"}, nil).Maybe()
	api.On("GetOAuthApp", "forum-app").Return(&model.OAuthApp{
		Id: "forum-app", IsTrusted: true, CallbackUrls: []string{"https://forum.osai.test/auth/osai/callback"},
	}, nil).Maybe()
	api.On("GetOAuthApp", "legacy-app").Return(&model.OAuthApp{
		Id: "legacy-app", IsTrusted: true, CallbackUrls: []string{"https://legacy-forum.example/auth/osai/callback"},
	}, nil).Maybe()
	p := &Plugin{cfg: v2Cfg}
	p.SetAPI(api)
	return p, api
}

func v2Do(p *Plugin, method, route, session string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, v2Cfg.V2ChatOrigin+route, nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	if session != "" {
		req.Header.Set("Mattermost-User-Id", "ordinary")
	}
	if strings.HasPrefix(route, "/v2/session") {
		req.Header.Set("Origin", "https://osai.test")
	}
	out := httptest.NewRecorder()
	p.ServeHTTP(&plugin.Context{SessionId: session}, out, req)
	return out
}

func cookieNamed(out *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range out.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func TestV2SigninReturnsExactlyAndSetsHint(t *testing.T) {
	p, _ := v2Plugin(t)
	deep := v2Cfg.V2ForumOrigin + "/posts/" + strings.Repeat("a", 1600) + "?encoded=%2B&order=2#discussion"
	out := v2Do(p, http.MethodGet, "/v2/signin?return="+url.QueryEscape(deep), "session")
	require.Equal(t, http.StatusFound, out.Code)
	require.Equal(t, deep, out.Header().Get("Location"))
	hint := cookieNamed(out, hintCookie)
	require.NotNil(t, hint)
	require.Equal(t, "osai.test", hint.Domain)
	require.False(t, hint.HttpOnly, "pages read the hint")
	require.Len(t, hint.Value, 22)
	require.Equal(t, 24*3600, hint.MaxAge)

	// An existing hint is kept, so sites do not re-check on every completion.
	again := v2Do(p, http.MethodGet, "/v2/signin?return="+url.QueryEscape(deep), "session", hint)
	require.Nil(t, cookieNamed(again, hintCookie))

	for in, want := range map[string]string{
		"https://evil.test/":                          v2Cfg.V2ChatOrigin + "/",
		"https://forum.osai.test@evil.test/":          v2Cfg.V2ChatOrigin + "/",
		"https://mm.osai.test/login?redirect_to=/x":   v2Cfg.V2ChatOrigin + "/",
		"https://mm.osai.test/sso/v2/signin?return=x": v2Cfg.V2ChatOrigin + "/",
		"/osai/channels/town-square":                  v2Cfg.V2ChatOrigin + "/osai/channels/town-square",
		"https://chat.osai.test/auth/osai/login?return=https%3A%2F%2Fchat.osai.test%2Fhome": "https://chat.osai.test/auth/osai/login?return=https%3A%2F%2Fchat.osai.test%2Fhome",
	} {
		require.Equal(t, want, v2Cfg.v2Return(in), in)
	}
}

func TestV2SigninWithoutSession(t *testing.T) {
	p, _ := v2Plugin(t)
	require.Equal(t, http.StatusNotFound, v2Do(p, http.MethodGet, "/v2/signin", "").Code, "the edge serves the form")
	stale := v2Do(p, http.MethodGet, "/v2/signup?return=%2Fx", "", &http.Cookie{Name: model.SessionCookieToken, Value: "old"})
	require.Equal(t, http.StatusFound, stale.Code)
	require.Equal(t, v2Cfg.V2ChatOrigin+"/sso/v2/signup?return="+url.QueryEscape(v2Cfg.V2ChatOrigin+"/x"), stale.Header().Get("Location"))
	require.Negative(t, cookieNamed(stale, model.SessionCookieToken).MaxAge)
	require.Negative(t, cookieNamed(stale, hintCookie).MaxAge)
}

func TestV2SignoutRevokesAndRecords(t *testing.T) {
	p, api := v2Plugin(t)
	api.On("RevokeSession", "session").Return(nil).Twice()
	api.On("GetSession", "session").Return(&model.Session{Id: "session", UserId: "ordinary"}, nil)
	api.On("GetSession", "oauth").Return(&model.Session{Id: "oauth", UserId: "ordinary", IsOAuth: true}, nil)
	api.On("RevokeSession", "oauth").Return(nil).Once()
	api.On("KVDelete", chainedKey+"session").Return(nil)
	api.On("KVGet", endedKey).Return(nil, nil).Twice()
	api.On("KVCompareAndSet", endedKey, []byte(nil), mock.MatchedBy(func(b []byte) bool {
		var m map[string]endedGrant
		return json.Unmarshal(b, &m) == nil && m[grantID("session")].UserID == "ordinary" && m[grantID("session")].At > 0
	})).Return(true, nil).Twice()

	out := v2Do(p, http.MethodGet, "/v2/signout?return="+url.QueryEscape("https://osai.test/a#b"), "session")
	require.Equal(t, http.StatusFound, out.Code)
	require.Equal(t, "https://osai.test/a#b", out.Header().Get("Location"))
	require.Negative(t, cookieNamed(out, model.SessionCookieToken).MaxAge)
	require.Negative(t, cookieNamed(out, hintCookie).MaxAge)
	require.Equal(t, "osai.test", cookieNamed(out, hintCookie).Domain)

	require.Equal(t, http.StatusMethodNotAllowed, v2Do(p, http.MethodGet, "/v2/api/v1/logout", "session").Code)
	native := v2Do(p, http.MethodPost, "/v2/api/v1/logout", "session")
	require.Equal(t, http.StatusOK, native.Code)
	require.JSONEq(t, `{"status":"OK"}`, native.Body.String())
	// A site revoking its exchanged OAuth token records nothing (KV mocks are Twice).
	require.Equal(t, http.StatusOK, v2Do(p, http.MethodPost, "/v2/api/v1/logout", "oauth").Code)
	api.AssertExpectations(t)
}

func TestV2SessionStatus(t *testing.T) {
	p, _ := v2Plugin(t)
	in := v2Do(p, http.MethodGet, "/v2/session", "session")
	require.Equal(t, "https://osai.test", in.Header().Get("Access-Control-Allow-Origin"))
	require.Equal(t, "true", in.Header().Get("Access-Control-Allow-Credentials"))
	require.Equal(t, "Origin", in.Header().Get("Vary"))
	require.Equal(t, "no-store", in.Header().Get("Cache-Control"))
	require.JSONEq(t, `{"signed_in":true,"mm_user_id":"ordinary","username":"ada","display_name":"Ada"}`, in.Body.String())

	out := v2Do(p, http.MethodGet, "/v2/session", "")
	require.JSONEq(t, `{"signed_in":false}`, out.Body.String())
	require.Negative(t, cookieNamed(out, hintCookie).MaxAge)

	req := httptest.NewRequest(http.MethodGet, v2Cfg.V2ChatOrigin+"/v2/session", nil)
	req.Header.Set("Origin", "https://evil.test")
	evil := httptest.NewRecorder()
	p.ServeHTTP(&plugin.Context{}, evil, req)
	require.Empty(t, evil.Header().Get("Access-Control-Allow-Origin"))
}

func TestV2PromptNone(t *testing.T) {
	p, api := v2Plugin(t)
	api.On("GetOAuthApp", "unknown").Return(nil, model.NewAppError("t", "x", nil, "", http.StatusNotFound))
	params := url.Values{
		"response_type": {"code"}, "client_id": {"forum-app"}, "state": {"s t"},
		"redirect_uri": {"https://forum.osai.test/auth/osai/callback"}, "code_challenge": {strings.Repeat("c", 43)},
		"code_challenge_method": {"S256"}, "prompt": {"none"},
	}
	route := func(change func(url.Values)) string {
		q := url.Values{}
		for k, v := range params {
			q[k] = v
		}
		change(q)
		return "/v2/authorize?" + q.Encode()
	}
	same := func(url.Values) {}

	var remembered []byte
	api.On("KVSetWithExpiry", grantKey("forum-app", "s t"), mock.Anything, int64(grantTTL)).
		Run(func(a mock.Arguments) { remembered = a.Get(1).([]byte) }).Return(nil).Once()
	in := v2Do(p, http.MethodGet, route(same), "session")
	require.Equal(t, http.StatusFound, in.Code)
	var g pendingGrant
	require.NoError(t, json.Unmarshal(remembered, &g))
	require.Equal(t, pendingGrant{grantID("session"), "ordinary", "session"}, g)
	next, err := url.Parse(in.Header().Get("Location"))
	require.NoError(t, err)
	require.Equal(t, v2Cfg.V2ChatOrigin+"/oauth/authorize", next.Scheme+"://"+next.Host+next.Path)
	require.Empty(t, next.Query().Get("prompt"), "the standard endpoint must not see prompt again")
	require.Equal(t, params.Get("code_challenge"), next.Query().Get("code_challenge"))

	out := v2Do(p, http.MethodGet, route(same), "")
	require.Equal(t, "https://forum.osai.test/auth/osai/callback?error=login_required&state=s+t", out.Header().Get("Location"))

	for _, bad := range []func(url.Values){
		func(q url.Values) { q.Del("prompt") },
		func(q url.Values) { q.Set("redirect_uri", "https://evil.test/cb") },
		func(q url.Values) { q.Set("client_id", "unknown") },
		func(q url.Values) {
			q.Set("client_id", "legacy-app")
			q.Set("redirect_uri", "https://legacy-forum.example/auth/osai/callback")
		},
	} {
		res := v2Do(p, http.MethodGet, route(bad), "")
		require.Equal(t, http.StatusBadRequest, res.Code)
		require.Empty(t, res.Header().Get("Location"))
	}
}

func TestV2LegacyHostUntouched(t *testing.T) {
	p, _ := v2Plugin(t)
	req := httptest.NewRequest(http.MethodGet, v2Cfg.LegacyChatOrigin+"/v2/signin", nil)
	out := httptest.NewRecorder()
	p.ServeHTTP(&plugin.Context{}, out, req)
	require.Equal(t, http.StatusNotFound, out.Code)
}

func TestGrantAndEndedSessionsFeed(t *testing.T) {
	p, api := v2Plugin(t)
	p.cfg = &configuration{}
	*p.cfg = *v2Cfg
	p.cfg.ProfileClientIDs = "forum-app"
	api.On("GetOAuthApp", "forum-app").Unset()
	api.On("GetOAuthApp", "forum-app").Return(&model.OAuthApp{Id: "forum-app", ClientSecret: "secret"}, nil)
	// An in-memory key-value store behind the plugin API.
	kv := map[string][]byte{}
	api.On("KVGet", mock.Anything).Return(func(k string) []byte { return kv[k] }, func(string) *model.AppError { return nil })
	api.On("KVDelete", mock.Anything).Run(func(a mock.Arguments) { delete(kv, a.String(0)) }).Return(nil)
	api.On("KVCompareAndSet", mock.Anything, mock.Anything, mock.Anything).Return(
		func(k string, old, next []byte) bool {
			if string(kv[k]) != string(old) {
				return false
			}
			kv[k] = next
			return true
		}, func(string, []byte, []byte) *model.AppError { return nil })
	api.On("GetUsers", mock.Anything).Return([]*model.User{{Id: "ordinary", Username: "ada", UpdateAt: 20}}, nil)
	expires := time.Now().Add(time.Hour).UnixMilli()
	live := &model.Session{Id: "session", UserId: "ordinary", ExpiresAt: expires}
	api.On("GetSession", "session").Return(live, nil).Times(2)
	kv[grantKey("forum-app", "st")], _ = json.Marshal(pendingGrant{grantID("session"), "ordinary", "session"})

	call := func(route, secret string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, v2Cfg.V2ChatOrigin+route, nil)
		req.SetBasicAuth("forum-app", secret)
		out := httptest.NewRecorder()
		p.ServeHTTP(&plugin.Context{}, out, req)
		return out
	}
	require.Equal(t, http.StatusUnauthorized, call("/api/v1/grant?state=st", "wrong").Code)
	first := call("/api/v1/grant?state=st", "secret")
	require.JSONEq(t, `{"grant":"`+grantID("session")+`","mm_user_id":"ordinary","expires_at":`+strconv.FormatInt(expires, 10)+`}`, first.Body.String())
	require.Equal(t, http.StatusNotFound, call("/api/v1/grant?state=st", "secret").Code, "single use")

	// While its session lives, the grant is watched and not reported.
	require.JSONEq(t, `{"cursor":1000,"users":[],"ended_sessions":[]}`, call("/api/v1/profiles?since=1000", "secret").Body.String())

	// An administrator revokes the session with no hook: the next feed reports it, once recorded.
	api.On("GetSession", "session").Return(nil, model.NewAppError("GetSession", "app.session.get.app_error", nil, "", http.StatusBadRequest))
	var feed struct {
		Ended []struct {
			Grant string `json:"grant"`
			User  string `json:"mm_user_id"`
			At    int64  `json:"at"`
		} `json:"ended_sessions"`
	}
	require.NoError(t, json.Unmarshal(call("/api/v1/profiles?since=1000", "secret").Body.Bytes(), &feed))
	require.Len(t, feed.Ended, 1)
	require.Equal(t, grantID("session"), feed.Ended[0].Grant)
	require.Equal(t, "ordinary", feed.Ended[0].User)
	require.Equal(t, "{}", string(kv[liveKey]))

	// When Mattermost cannot answer at all, the feed fails rather than end grants.
	kv[liveKey], _ = json.Marshal(map[string]pendingGrant{"g2": {"g2", "other", "s2"}})
	api.On("GetSession", "s2").Return(nil, model.NewAppError("GetSession", "app.session.get.app_error", nil, "", http.StatusBadRequest))
	api.On("GetUser", "other").Return(nil, model.NewAppError("GetUser", "db", nil, "", http.StatusInternalServerError))
	api.On("LogError", "ended session sweep failed", "err", mock.Anything).Once()
	require.Equal(t, http.StatusServiceUnavailable, call("/api/v1/profiles?since=1000", "secret").Code)
	require.Contains(t, string(kv[liveKey]), "g2")
}
