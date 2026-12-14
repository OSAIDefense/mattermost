package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

const (
	tTeam  = "tttttttttttttttttttttttttt"
	tChan  = "cccccccccccccccccccccccccc"
	tOther = "oooooooooooooooooooooooooo"
	tUser  = "uuuuuuuuuuuuuuuuuuuuuuuuuu"
	tPost  = "pppppppppppppppppppppppppp"
	tBurn  = "bbbbbbbbbbbbbbbbbbbbbbbbbb"
	tFile  = "ffffffffffffffffffffffffff"
	tOld   = "aaaaaaaaaaaaaaaaaaaaaaaaaa"
	tWeb   = "wwwwwwwwwwwwwwwwwwwwwwwwww"
	tWPost = "xxxxxxxxxxxxxxxxxxxxxxxxxx"
	tPriv  = "vvvvvvvvvvvvvvvvvvvvvvvvvv"
	tRead  = "rrrrrrrrrrrrrrrrrrrrrrrrrr" // the token's user
	tToken = "dummy-token"
)

func TestSanitizePostDropsHiddenData(t *testing.T) {
	var p Post
	json.Unmarshal([]byte(`{"id":"`+tPost+`","channel_id":"`+tChan+`","user_id":"`+tUser+`","message":"hi",
		"participants":[{"id":"`+tUser+`","username":"CANARY"}],
		"props":{"previewed_post":"x","attachments":[{"text":"t","actions":[{"integration":{"url":"http://secret","context":{"k":"CANARY"}}}]}]},
		"metadata":{"embeds":[{"type":"permalink","data":{"post":{"message":"CANARY"}}}],"images":{"http://x/i.png":{}},
		"acknowledgements":[{"user_id":"CANARY"}]}}`), &p)
	out := string(mustJSON(sanitizePost(&p, tChan, nil)))
	for _, bad := range []string{"CANARY", "previewed_post", "secret", "embeds", "images", "actions"} {
		if strings.Contains(out, bad) {
			t.Errorf("sanitized post contains %q: %s", bad, out)
		}
	}
	for _, typ := range []string{"burn_on_read", "system_ephemeral", "system_join_channel", "custom_x"} {
		q := Post{ID: tPost, ChannelID: tChan, Type: typ}
		if sanitizePost(&q, tChan, nil) != nil {
			t.Errorf("type %q not dropped", typ)
		}
	}
	if sanitizePost(&Post{ID: tPost, ChannelID: tOther}, tChan, nil) != nil {
		t.Error("other-channel post not dropped")
	}
	del := sanitizePost(&Post{ID: tPost, ChannelID: tChan, DeleteAt: 5, Message: "gone", FileIDs: []string{tFile}}, tChan, nil)
	if del == nil || del.Message != "" || len(del.FileIDs) != 0 {
		t.Errorf("deleted post not a bare tombstone: %+v", del)
	}
}

// Validation takes the next token ahead of queued browser reads, even with the queue full,
// but under the same rate and 429 pause.
func TestValidationPriority(t *testing.T) {
	l := newRateLimiter(10)
	l.tokens = 0
	l.waiting = maxQueue
	if err := l.wait(context.Background(), false); err != errBusy {
		t.Fatalf("full queue admitted a browser read: %v", err)
	}
	l.waiting = 0
	order := make(chan string, 2)
	go func() { l.wait(context.Background(), false); order <- "browser" }()
	time.Sleep(20 * time.Millisecond)
	l.mu.Lock()
	l.waiting = maxQueue // the browser above plus a full queue
	l.mu.Unlock()
	if err := l.wait(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	order <- "validation"
	if first := <-order; first != "validation" {
		t.Fatalf("%s took the token first", first)
	}
	<-order
	l.throttle("1")
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if err := l.wait(ctx, true); err == nil {
		t.Fatal("validation ignored the 429 pause")
	}
}

// Upstream's Retry-After is honoured in full, as seconds or a date, and never shortened; the
// 60s cap bounds only the fallback.
func TestThrottleHonoursRetryAfter(t *testing.T) {
	l := newRateLimiter(10)
	if l.throttle("120"); l.paused() < 119*time.Second {
		t.Fatalf("numeric Retry-After clipped: %v", l.paused())
	}
	if l.throttle("1"); l.paused() < 119*time.Second {
		t.Fatalf("shorter Retry-After shortened the pause: %v", l.paused())
	}
	l = newRateLimiter(10)
	if l.throttle(time.Now().Add(90 * time.Second).UTC().Format(http.TimeFormat)); l.paused() < 88*time.Second {
		t.Fatalf("date Retry-After not honoured: %v", l.paused())
	}
	l = newRateLimiter(10)
	for range 10 {
		l.throttle("")
	}
	if p := l.paused(); p > backoff429Max || p < backoff429Max-time.Second {
		t.Fatalf("fallback not capped at %v: %v", backoff429Max, p)
	}
}

// fakeRocky is a minimal upstream: REST answers, a websocket that relays test events, and a
// log of request paths.
type fakeRocky struct {
	srv      *httptest.Server
	mu       sync.Mutex
	paths    []string
	reject   atomic.Bool
	forbid   atomic.Bool  // channel history answers 403 (read_channel_content revoked)
	fail     atomic.Int32 // this many next team lookups answer 503
	webBad   atomic.Bool  // Web resolves as a private channel
	webFail  atomic.Bool  // Web membership answers 503
	abac     atomic.Value // client config EnableAttributeBasedAccessControl; "absent" omits it
	events   chan string
	wsOpened chan struct{}
}

func newFakeRocky(t *testing.T) *fakeRocky {
	f := &fakeRocky{events: make(chan string, 16), wsOpened: make(chan struct{}, 4)}
	f.abac.Store("false")
	post := `{"id":"` + tPost + `","channel_id":"` + tChan + `","user_id":"` + tUser + `","message":"hello","file_ids":["` + tFile + `"],
		"metadata":{"files":[{"id":"` + tFile + `","post_id":"` + tPost + `","name":"a.html","mime_type":"text/html"}]}}`
	burn := `{"id":"` + tBurn + `","channel_id":"` + tChan + `","type":"burn_on_read","message":"CANARY"}`
	webPost := `{"id":"` + tWPost + `","channel_id":"` + tWeb + `","user_id":"` + tOther + `","message":"web hello"}`
	routes := map[string]string{
		"/api/v4/teams/name/osai":                               `{"id":"` + tTeam + `","name":"osai","type":"O","allow_open_invite":true,"allowed_domains":"","description":"CANARY"}`,
		"/api/v4/teams/" + tTeam + "/members/me":                `{"team_id":"` + tTeam + `","user_id":"` + tRead + `","roles":"CANARY"}`,
		"/api/v4/channels/" + tChan + "/members/me":             `{"channel_id":"` + tChan + `","user_id":"` + tRead + `","roles":"CANARY"}`,
		"/api/v4/teams/" + tTeam + "/channels/name/town-square": `{"id":"` + tChan + `","team_id":"` + tTeam + `","name":"town-square","display_name":"General","type":"O"}`,
		"/api/v4/teams/" + tTeam + "/channels/name/web":         `{"id":"` + tWeb + `","team_id":"` + tTeam + `","name":"web","display_name":"Web","type":"O"}`,
		"/api/v4/channels/" + tWeb + "/members/me":              `{"channel_id":"` + tWeb + `","user_id":"` + tRead + `"}`,
		"/api/v4/channels/" + tWeb + "/posts":                   `{"order":["` + tWPost + `"],"posts":{"` + tWPost + `":` + webPost + `}}`,
		"/api/v4/posts/" + tWPost:                               webPost,
		"/api/v4/config/client":                                 `{"Version":"11.11.4","WebsocketURL":"wss://ws.example","SiteURL":"https://up.example","EnableLinkPreviews":"true","EnableTutorial":"true","EnableOnboardingFlow":"true","DiagnosticId":"CANARY"ABAC}`,
		"/api/v4/license/client":                                `{"IsLicensed":"true","Company":"Rocky","Users":"CANARY"}`,
		"/api/v4/channels/" + tChan + "/posts":                  `{"order":["` + tPost + `","` + tBurn + `"],"posts":{"` + tPost + `":` + post + `,"` + tBurn + `":` + burn + `}}`,
		"/api/v4/posts/" + tPost:                                post,
		"/api/v4/users/" + tUser:                                `{"id":"` + tUser + `","username":"u","email":"CANARY@x","first_name":"CANARY"}`,
	}
	up := websocket.Upgrader{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.paths = append(f.paths, r.Method+" "+r.URL.Path)
		f.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+tToken || f.reject.Load() {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "MMAUTHTOKEN", Value: "CANARY"})
		w.Header().Set("X-Upstream", "CANARY")
		if r.URL.Path == "/api/v4/websocket" {
			c, err := up.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer c.Close()
			c.WriteMessage(websocket.TextMessage, []byte(`{"event":"hello","data":{"connection_id":"x"},"seq":0}`))
			// A closed socket stops taking events, so none is lost to it after a reconnect.
			closed := make(chan struct{})
			go func() {
				defer close(closed)
				for {
					if _, _, err := c.ReadMessage(); err != nil {
						return
					}
				}
			}()
			f.wsOpened <- struct{}{}
			for {
				select {
				case <-closed:
					return
				case ev, ok := <-f.events:
					if !ok || c.WriteMessage(websocket.TextMessage, []byte(ev)) != nil {
						return
					}
				}
			}
		}
		if r.URL.Path == "/api/v4/teams/name/osai" && f.fail.Add(-1) >= 0 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if r.URL.Path == "/api/v4/files/"+tFile {
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, "<script>CANARY</script>")
			return
		}
		if r.URL.Path == "/api/v4/teams/"+tTeam+"/channels/name/web" && f.webBad.Load() {
			io.WriteString(w, `{"id":"`+tWeb+`","team_id":"`+tTeam+`","name":"web","display_name":"Web","type":"P"}`)
			return
		}
		if r.URL.Path == "/api/v4/channels/"+tWeb+"/members/me" && f.webFail.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if r.URL.Path == "/api/v4/channels/"+tChan+"/posts" && f.forbid.Load() {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if r.URL.Path == "/api/v4/channels/"+tChan+"/posts" {
			// History: the page before tPost is all hidden; the next older one is visible.
			switch r.URL.Query().Get("before") {
			// As upstream: prev_post_id names the next older post, outside the page, and
			// before is strict, so continuing from prev_post_id would skip tOld.
			case tPost:
				io.WriteString(w, `{"order":["`+tBurn+`"],"posts":{"`+tBurn+`":`+burn+`},"prev_post_id":"`+tOld+`"}`)
				return
			case tBurn:
				io.WriteString(w, `{"order":["`+tOld+`"],"posts":{"`+tOld+`":{"id":"`+tOld+`","channel_id":"`+tChan+`","user_id":"`+tUser+`","message":"old"}},"prev_post_id":""}`)
				return
			}
			// Forward likewise: after tOld comes hidden tBurn, then tPost.
			switch r.URL.Query().Get("after") {
			case tOld:
				io.WriteString(w, `{"order":["`+tBurn+`"],"posts":{"`+tBurn+`":`+burn+`},"next_post_id":"`+tPost+`"}`)
				return
			case tBurn:
				io.WriteString(w, `{"order":["`+tPost+`"],"posts":{"`+tPost+`":`+post+`},"next_post_id":""}`)
				return
			}
		}
		body, ok := routes[r.URL.Path]
		if r.URL.Path == "/api/v4/config/client" {
			abac := ""
			if v := f.abac.Load().(string); v != "absent" {
				abac = `,"EnableAttributeBasedAccessControl":"` + v + `"`
			}
			body = strings.Replace(body, "ABAC", abac, 1)
		}
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"message":"CANARY upstream error"}`)
			return
		}
		io.WriteString(w, body)
	}))
	t.Cleanup(func() { close(f.events); f.srv.Close() })
	return f
}

func (f *fakeRocky) count(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, p := range f.paths {
		if strings.HasPrefix(p, prefix) {
			n++
		}
	}
	return n
}

func testConfig(t *testing.T, f *fakeRocky) *Config {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "root.html"), []byte("<html>mirror</html>"), 0o644)
	cfg := &Config{Listen: "x", UpstreamURL: f.srv.URL, UpstreamWSURL: "ws" + strings.TrimPrefix(f.srv.URL, "http"),
		TeamName: "osai", ChannelName: "town-square", TeamID: tTeam, ChannelID: tChan, WebChannelName: "web", WebChannelID: tWeb,
		WebappDir: dir, TokenFile: "unused", ReconnectMinMS: 50, ReconnectMaxMS: 200, RevalidateS: 60, UpstreamRPS: 1000, WebReadmitS: 1}
	if err := cfg.validate(); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func startGateway(t *testing.T, f *fakeRocky) (*gateway, *httptest.Server) {
	g := newGateway(testConfig(t, f), tToken)
	ctx, cancel := context.WithCancel(context.Background())
	go g.run(ctx)
	srv := httptest.NewServer(g.handler())
	t.Cleanup(func() { cancel(); g.hub.closeAll(); srv.Close() })
	<-f.wsOpened
	waitFor(t, func() bool { p, _ := g.state(); return p != nil })
	return g, srv
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	for i := 0; i < 500; i++ {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition not reached")
}

func get(t *testing.T, srv *httptest.Server, method, path string) (int, string, http.Header) {
	t.Helper()
	req, _ := http.NewRequest(method, srv.URL+path, nil)
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	return r.StatusCode, string(b), r.Header
}

func TestGatewayServesOnlyTownSquare(t *testing.T) {
	f := newFakeRocky(t)
	g, srv := startGateway(t, f)

	code, body, hdr := get(t, srv, "GET", "/api/v4/mirror/bootstrap")
	if code != 200 || strings.Contains(body, "CANARY") || strings.Contains(body, "ws.example") || strings.Contains(body, "up.example") {
		t.Fatalf("bootstrap %d: %s", code, body)
	}
	if hdr.Get("Set-Cookie") != "" || hdr.Get("X-Upstream") != "" {
		t.Fatal("upstream headers forwarded")
	}
	var boot struct {
		Channel    Channel           `json:"channel"`
		Channels   []Channel         `json:"channels"`
		Generation *uint64           `json:"channels_generation"`
		Config     map[string]string `json:"config"`
	}
	if err := json.Unmarshal([]byte(body), &boot); err != nil || len(boot.Channels) != 2 || boot.Generation == nil ||
		boot.Channels[0].ID != tChan || !reflect.DeepEqual(boot.Channels[0], boot.Channel) || boot.Channels[1].ID != tWeb ||
		boot.Config["EnableTutorial"] != "false" || boot.Config["EnableOnboardingFlow"] != "false" {
		t.Fatalf("bootstrap channels/onboarding: %v %s", err, body)
	}

	code, body, _ = get(t, srv, "GET", "/api/v4/channels/"+tChan+"/posts?page=0&per_page=60&evil=1")
	if code != 200 || !strings.Contains(body, tPost) || strings.Contains(body, tBurn) || strings.Contains(body, "CANARY") {
		t.Fatalf("posts %d: %s", code, body)
	}

	// An all-hidden history page is skipped, without exposing the hidden cursor.
	code, body, _ = get(t, srv, "GET", "/api/v4/channels/"+tChan+"/posts?before="+tPost+"&per_page=30")
	if code != 200 || !strings.Contains(body, tOld) || strings.Contains(body, tBurn) || !strings.Contains(body, `"prev_post_id":""`) {
		t.Fatalf("history skip %d: %s", code, body)
	}
	code, body, _ = get(t, srv, "GET", "/api/v4/channels/"+tChan+"/posts?after="+tOld+"&per_page=30")
	if code != 200 || !strings.Contains(body, `"order":["`+tPost+`"]`) || strings.Contains(body, tBurn) || !strings.Contains(body, `"next_post_id":""`) {
		t.Fatalf("forward skip %d: %s", code, body)
	}

	// Seen ids are served; the author's private fields are not.
	if code, body, _ = get(t, srv, "GET", "/api/v4/users/"+tUser); code != 200 || strings.Contains(body, "CANARY") {
		t.Fatalf("user %d: %s", code, body)
	}
	// Active content is never served inline.
	code, _, hdr = get(t, srv, "GET", "/api/v4/files/"+tFile)
	if code != 200 || hdr.Get("Content-Type") != "application/octet-stream" ||
		!strings.HasPrefix(hdr.Get("Content-Disposition"), "attachment") || !strings.Contains(hdr.Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("file %d: %v", code, hdr)
	}

	// Unseen ids, other channels, unknown routes and writes never reach upstream.
	before := f.count("")
	for _, c := range []struct {
		method, path string
		want         int
	}{
		{"GET", "/api/v4/posts/" + tOther, 404},
		{"GET", "/api/v4/posts/" + tBurn, 404},
		{"GET", "/api/v4/channels/" + tOther + "/posts", 404},
		{"GET", "/api/v4/channels/" + tChan + "/posts?before=" + tOther, 404},
		{"GET", "/api/v4/users/" + tOther, 404},
		{"GET", "/api/v4/users/me", 404},
		{"GET", "/api/v4/files/" + tOther, 404},
		{"POST", "/api/v4/posts", 405},
		{"DELETE", "/api/v4/posts/" + tPost, 405},
	} {
		if code, body, _ := get(t, srv, c.method, c.path); code != c.want || strings.Contains(body, "CANARY") {
			t.Errorf("%s %s: %d %s", c.method, c.path, code, body)
		}
	}
	if n := f.count(""); n != before {
		t.Errorf("refused requests reached upstream: %d calls", n-before)
	}

	// A periodic check rides out one transient upstream failure, but not a definitive refusal.
	f.fail.Store(1)
	if err := g.revalidate(context.Background()); err != nil {
		t.Fatalf("periodic check after one 503: %v", err)
	}
	f.forbid.Store(true)
	start := time.Now()
	if err := g.revalidate(context.Background()); err != errAccessLost || time.Since(start) > time.Second {
		t.Fatalf("periodic check on 403: %v after %v", err, time.Since(start))
	}

	// Losing history-read rights fails closed at once, and revalidation keeps it closed.
	get(t, srv, "GET", "/api/v4/channels/"+tChan+"/posts?page=0&per_page=30")
	if code, body, _ := get(t, srv, "GET", "/healthz"); code != 503 || !strings.Contains(body, "access_lost") {
		t.Fatalf("healthz after 403: %d %s", code, body)
	}
	time.Sleep(300 * time.Millisecond) // several revalidation attempts at the test's backoff
	if code, _, _ := get(t, srv, "GET", "/api/v4/mirror/bootstrap"); code != 503 {
		t.Fatalf("bootstrap after 403: %d", code)
	}
}

// Upstream permission policies are inert only with attribute-based access control explicitly
// off: anything else keeps the mirror down, -check included; a config change rechecks at once.
func TestServesOnlyWithABACOff(t *testing.T) {
	f := newFakeRocky(t)
	g, srv := startGateway(t, f)
	health := func() (int, string) { code, body, _ := get(t, srv, "GET", "/healthz"); return code, body }
	if code, body := health(); code != 200 {
		t.Fatalf("serving with ABAC off: %d %s", code, body)
	}
	f.abac.Store("true")
	f.events <- `{"event":"config_changed","data":{"config":{}},"broadcast":{}}`
	waitFor(t, func() bool { code, body := health(); return code == 503 && strings.Contains(body, "abac_active") })
	time.Sleep(300 * time.Millisecond) // several revalidation attempts at the test's backoff
	if code, _, _ := get(t, srv, "GET", "/api/v4/mirror/bootstrap"); code != 503 {
		t.Fatalf("bootstrap with ABAC on: %d", code)
	}
	f.abac.Store("false")
	waitFor(t, func() bool { code, _ := health(); return code == 200 })

	for _, v := range []string{"absent", "TRUE", ""} {
		f.abac.Store(v)
		if err := g.revalidate(context.Background()); err != errABACActive {
			t.Errorf("periodic check with ABAC %q: %v", v, err)
		}
		if code := runCheck(newGateway(testConfig(t, f), tToken)); code != 5 {
			t.Errorf("-check with ABAC %q: exit %d", v, code)
		}
	}
}

// Web is mirrored beside General on the same socket; other channels never are. A direct
// visibility change withholds Web at once (catalog, routes, seen ids) while General carries on;
// unrelated membership changes do not; re-admission takes two good checks web_readmit_s apart.
func TestWebChannelWithheldAndReadmitted(t *testing.T) {
	f := newFakeRocky(t)
	g, srv := startGateway(t, f)
	ws, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/api/v4/websocket", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	read := func() map[string]any {
		ws.SetReadDeadline(time.Now().Add(3 * time.Second))
		_, b, err := ws.ReadMessage()
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		json.Unmarshal(b, &m)
		return m
	}
	catalog := func(seq float64, want ...string) {
		t.Helper()
		m := read()
		data, _ := m["data"].(map[string]any)
		chans, _ := data["channels"].([]any)
		var ids []string
		for _, c := range chans {
			ids = append(ids, c.(map[string]any)["id"].(string))
		}
		if m["event"] != "mirror_channels" || m["seq"] != seq || !reflect.DeepEqual(ids, want) {
			t.Fatalf("want catalog %v as seq %v, got %v", want, seq, m)
		}
	}
	read() // hello
	catalog(1, tChan, tWeb)

	if code, body, _ := get(t, srv, "GET", "/api/v4/channels/"+tWeb+"/posts?page=0&per_page=30"); code != 200 || !strings.Contains(body, tWPost) {
		t.Fatalf("web posts %d: %s", code, body)
	}
	// Seen ids stay in their own channel: a Web post is no General cursor.
	if code, _, _ := get(t, srv, "GET", "/api/v4/channels/"+tChan+"/posts?before="+tWPost); code != 404 {
		t.Fatalf("cross-channel cursor: %d", code)
	}

	ev := func(event, bcastChan, bcastUser string, data map[string]any) {
		d, _ := json.Marshal(data)
		f.events <- `{"event":"` + event + `","data":` + string(d) + `,"broadcast":{"channel_id":"` + bcastChan + `","user_id":"` + bcastUser + `","team_id":"` + tTeam + `"}}`
	}
	posted := func(ch, typ, name, id string) {
		ev("posted", ch, "", map[string]any{"channel_type": typ, "team_id": tTeam, "channel_name": name,
			"post": `{"id":"` + id + `","channel_id":"` + ch + `","user_id":"` + tUser + `","message":"m"}`})
	}
	probes := f.count("GET /api/v4/channels/" + tWeb + "/posts")
	member, _ := json.Marshal(map[string]any{"channel_id": tWeb, "user_id": tRead, "notify_props": map[string]any{"desktop": "all"}})
	posted(tOther, "O", "third", tOther)                                                     // a third public channel
	posted(tPriv, "P", "secret", tPriv)                                                      // a private channel the reader joined
	ev("user_removed", tWeb, "", map[string]any{"user_id": tUser, "remover_id": tUser})      // someone else left Web
	ev("channel_member_updated", "", tRead, map[string]any{"channelMember": string(member)}) // reader's notify change
	ev("channel_converted", "", "", map[string]any{"channel_id": tOther})                    // another channel converted
	posted(tWeb, "O", "web", tBurn)
	if m := read(); m["event"] != "posted" || m["seq"] != 2.0 || m["broadcast"].(map[string]any)["channel_id"] != tWeb ||
		m["data"].(map[string]any)["channel_display_name"] != "Web" {
		t.Fatalf("want only the Web post as seq 2, got %v", m)
	}
	// The notify change was rechecked (one coalesced Web check), not taken as revocation.
	waitFor(t, func() bool { return f.count("GET /api/v4/channels/"+tWeb+"/posts") == probes+1 })

	// Conversion withholds Web at once; nothing Web reaches upstream after; General carries on.
	ev("channel_converted", "", "", map[string]any{"channel_id": tWeb, "channel_type": "P"})
	catalog(3, tChan)
	before := f.count("")
	for _, p := range []string{"/api/v4/channels/" + tWeb + "/posts", "/api/v4/posts/" + tWPost, "/api/v4/posts/" + tBurn,
		"/api/v4/posts/" + tWPost + "/thread", "/api/v4/users/" + tOther} {
		if code, _, _ := get(t, srv, "GET", p); code != 404 {
			t.Errorf("%s after revocation: %d", p, code)
		}
	}
	if n := f.count(""); n != before {
		f.mu.Lock()
		t.Errorf("withheld Web reads reached upstream: %v", f.paths[before:])
		f.mu.Unlock()
	}
	if code, body, _ := get(t, srv, "GET", "/api/v4/channels/"+tChan+"/posts"); code != 200 || !strings.Contains(body, tPost) {
		t.Fatalf("General after Web revocation %d: %s", code, body)
	}

	// Two good checks web_readmit_s apart re-admit it.
	g.updateWeb(context.Background())
	if _, body, _ := get(t, srv, "GET", "/healthz"); !strings.Contains(body, `"channels":1`) {
		t.Fatalf("re-admitted on one check: %s", body)
	}
	time.Sleep(time.Second + 100*time.Millisecond)
	g.updateWeb(context.Background())
	catalog(4, tChan, tWeb)
	g.mu.RLock()
	strict := g.web.strict
	g.mu.RUnlock()
	if strict {
		t.Fatal("strict gate kept after re-admission")
	}

	// The reader's own removal (addressed to it) withholds Web again.
	ev("user_removed", "", tRead, map[string]any{"channel_id": tWeb, "remover_id": tUser})
	catalog(5, tChan)

	// Off loopback the production re-admit floor holds; the second channel is always "web".
	prod := *testConfig(t, f)
	prod.UpstreamURL, prod.UpstreamWSURL = "https://chat.example", "wss://chat.example"
	if prod.validate() == nil {
		t.Error("short web_readmit_s accepted for a remote upstream")
	}
	if prod.WebReadmitS = minReadmitS; prod.validate() != nil {
		t.Error("web_readmit_s 300 refused")
	}
	if prod.WebChannelName = "general"; prod.validate() == nil {
		t.Error(`web_channel_name other than "web" accepted`)
	}

	// -check keeps the team and General pinned; only the Web id may be blank, and an
	// ineligible Web is one generic result, exit 4.
	cfg := testConfig(t, f)
	path := filepath.Join(t.TempDir(), "config.json")
	cfg.WebChannelID = ""
	os.WriteFile(path, mustJSON(cfg), 0o600)
	if _, err := loadConfig(path, true); err != nil {
		t.Fatalf("-check config with blank web_channel_id: %v", err)
	}
	unpinned := *cfg
	unpinned.ChannelID = ""
	os.WriteFile(path, mustJSON(&unpinned), 0o600)
	if _, err := loadConfig(path, true); err == nil {
		t.Fatal("-check config without the General pin accepted")
	}
	f.webBad.Store(true)
	if code := runCheck(newGateway(cfg, tToken)); code != 4 {
		t.Fatalf("-check with Web private: exit %d", code)
	}
}

// A Web check that fails without a definitive answer (here a 503, retried once) withholds Web,
// also across a reconnect, while General stays up; the next good check re-admits it without the
// strict gate. Results of checks overtaken by a revocation, catalog frames listing a withheld
// Web, and new shared reads from an ended scope are all void.
func TestWebWithheldOnFailedCheck(t *testing.T) {
	f := newFakeRocky(t)
	g, srv := startGateway(t, f)
	channels := func() string {
		_, body, _ := get(t, srv, "GET", "/healthz")
		return body
	}
	f.webFail.Store(true)
	f.events <- `{"event":"role_updated","data":{},"broadcast":{}}` // drop and re-establish the socket
	<-f.wsOpened
	waitFor(t, func() bool { return strings.Contains(channels(), `"channels":1`) })
	if code, _, _ := get(t, srv, "GET", "/api/v4/channels/"+tWeb+"/posts"); code != 404 {
		t.Fatalf("Web history while its check fails: %d", code)
	}
	if code, _, _ := get(t, srv, "GET", "/api/v4/channels/"+tChan+"/posts"); code != 200 {
		t.Fatalf("General while Web check fails: %d", code)
	}
	f.webFail.Store(false)
	g.updateWeb(context.Background())
	if !strings.Contains(channels(), `"channels":2`) {
		t.Fatalf("not re-admitted on the next good check: %s", channels())
	}

	// An unreadable policy event withholds Web until a recheck, which re-admits it.
	epoch := func() uint64 { g.mu.RLock(); defer g.mu.RUnlock(); return g.web.epoch }
	e := epoch()
	f.events <- `{"event":"channel_access_control_updated","data":{"channel":"???"},"broadcast":{"channel_id":"` + tWeb + `"}}`
	waitFor(t, func() bool { return epoch() > e && strings.Contains(channels(), `"channels":2`) })

	// A good result from a check that a revocation overtook counts for nothing.
	g.mu.RLock()
	e0, ch := g.web.epoch, g.web.ch
	g.mu.RUnlock()
	queued := g.catalogFrame()
	g.revokeWeb()
	g.webGood(ch, e0)
	g.mu.RLock()
	stale := g.web.admitted || !g.web.goodSince.IsZero()
	g.mu.RUnlock()
	if stale || !queued.web || g.webLive(queued.wepoch) {
		t.Fatalf("stale check or catalog frame still counts: %v %+v", stale, queued)
	}

	// No new shared upstream read starts for a scope that has ended.
	n := f.count("")
	var l PostList
	ctx := context.WithValue(context.Background(), guardKey{}, &fillGuard{live: func() bool { return false }})
	if err := g.up.getJSON(ctx, "/api/v4/channels/"+tWeb+"/posts", url.Values{"before": {tWPost}}, &l); err != errScopeOver || f.count("") != n {
		t.Fatalf("ended scope read: %v, %d calls", err, f.count("")-n)
	}
}

// HTML is the page only through rootHTML, with its CSP: never as a static file, under any
// spelling; other static assets (SVG included) are served, typed by extension only.
func TestStaticServesNoDocuments(t *testing.T) {
	f := newFakeRocky(t)
	g := newGateway(testConfig(t, f), tToken)
	srv := httptest.NewServer(g.handler())
	defer srv.Close()
	dir := g.cfg.WebappDir
	os.WriteFile(filepath.Join(dir, "icon.svg"), []byte("<svg/>"), 0o644)
	os.WriteFile(filepath.Join(dir, "noext"), []byte("<html><script>x</script></html>"), 0o644)
	for _, p := range []string{"/static/root.html", "/static/ROOT.HTML", "/static/x/../root.html", "/static//root.html",
		"/static/root.html/", "/static/a.xhtml"} {
		if code, body, _ := get(t, srv, "GET", p); code != 404 || strings.Contains(body, "mirror</html>") {
			t.Errorf("%s: %d %q", p, code, body)
		}
	}
	if code, _, hdr := get(t, srv, "GET", "/static/icon.svg"); code != 200 || hdr.Get("Content-Type") != "image/svg+xml" {
		t.Errorf("svg: %d %v", code, hdr)
	}
	if _, _, hdr := get(t, srv, "GET", "/static/noext"); hdr.Get("Content-Type") != "application/octet-stream" {
		t.Errorf("untyped file sniffed: %v", hdr)
	}
	want := func(host string) string {
		return "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
			"img-src 'self' data: blob:; font-src 'self' data:; media-src 'self' blob:; worker-src 'self' blob:; " +
			"connect-src 'self' wss://" + host + "; object-src 'none'; frame-src 'none'; frame-ancestors 'self'; " +
			"base-uri 'none'; form-action 'none'"
	}
	for _, c := range []struct{ method, path, host, wantHost string }{
		{"GET", "/", "", strings.TrimPrefix(srv.URL, "http://")},
		{"GET", "/osai/channels/town-square", "", strings.TrimPrefix(srv.URL, "http://")},
		{"HEAD", "/osai/pl/x", "mirror.example:8443", "mirror.example:8443"},
		{"GET", "/", "evil.example,x'", "invalid.invalid"},
	} {
		req, _ := http.NewRequest(c.method, srv.URL+c.path, nil)
		if c.host != "" {
			req.Host = c.host
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if csp := resp.Header.Get("Content-Security-Policy"); resp.StatusCode != 200 || csp != want(c.wantHost) ||
			resp.Header.Get("Cache-Control") != "no-cache" {
			t.Errorf("%s %s (host %q): %d %q", c.method, c.path, c.host, resp.StatusCode, csp)
		}
	}
}

// Policy and group events, which upstream sends instead of channel_updated/update_team, are
// access events; team policy or group management fails the team check.
func TestPolicyAndGroupEvents(t *testing.T) {
	g := &gateway{cfg: &Config{TeamName: "osai", ChannelName: "town-square", WebChannelName: "web"},
		teamID: tTeam, channelID: tChan, webID: tWeb, readerID: tRead}
	webCh := func(extra string) string {
		return `{"id":"` + tWeb + `","team_id":"` + tTeam + `","name":"web","display_name":"Web","type":"O"` + extra + `}`
	}
	member := func(user string) string { return `{"group_id":"g","user_id":"` + user + `"}` }
	for _, c := range []struct {
		event, bChan, bTeam, bUser, key, val string
		want                                 action
	}{
		{"channel_access_control_updated", tWeb, "", "", "channel", webCh(""), actRecheckWeb},
		{"channel_access_control_updated", tWeb, "", "", "channel", webCh(`,"policy_enforced":true`), actRevokeWeb},
		{"channel_access_control_updated", tWeb, "", "", "channel", "not json", actWithholdRecheckWeb},
		{"channel_access_control_updated", tChan, "", "", "channel", "{}", actDown},
		{"channel_access_control_updated", tOther, "", "", "channel", "{}", actNone},
		{"team_access_control_updated", "", tTeam, "", "team", `{"id":"` + tTeam + `"}`, actDown},
		{"received_group_associated_to_channel", tWeb, "", "", "group_id", "g", actRecheckWeb},
		{"received_group_not_associated_to_channel", tWeb, "", "", "group_id", "g", actRecheckWeb},
		{"received_group_associated_to_channel", tChan, "", "", "group_id", "g", actDown},
		{"received_group_associated_to_channel", tOther, "", "", "group_id", "g", actNone},
		{"received_group_associated_to_team", "", tTeam, "", "group_id", "g", actDown},
		{"received_group_not_associated_to_team", "", tTeam, "", "group_id", "g", actDown},
		{"group_member_deleted", "", "", tRead, "group_member", member(tRead), actDown},
		{"group_member_deleted", "", "", tRead, "group_member", "bad", actDown},
		{"group_member_deleted", "", "", tUser, "group_member", member(tUser), actNone},
		{"permission_policy_updated", "", "", "", "actions", `["channel_read_access"]`, actDown},
		{"config_changed", "", "", "", "config", "{}", actDown},
		{"license_changed", "", "", "", "license", "{}", actDown},
		{"custom_profile_attributes_values_updated", "", "", "", "user_id", tRead, actDown},
		{"custom_profile_attributes_values_updated", "", "", "", "user_id", "bad", actDown},
		{"custom_profile_attributes_values_updated", "", "", "", "user_id", tUser, actNone},
	} {
		ev := &upEvent{Event: c.event, Data: map[string]json.RawMessage{c.key: mustJSON(c.val)}}
		ev.Broadcast.ChannelID, ev.Broadcast.TeamID, ev.Broadcast.UserID = c.bChan, c.bTeam, c.bUser
		if got := g.accessAction(ev); got != c.want {
			t.Errorf("%s on %s%s: action %d, want %d", c.event, c.bChan, c.bTeam, got, c.want)
		}
	}
	base := `{"id":"` + tTeam + `","name":"osai","type":"O","allow_open_invite":true`
	for _, c := range []struct {
		extra string
		ok    bool
	}{
		{`,"allowed_domains":""}`, true},
		{`}`, false},
		{`,"allowed_domains":null}`, false},
		{`,"allowed_domains":"example.org"}`, false},
		{`,"allowed_domains":"","group_constrained":true}`, false},
		{`,"allowed_domains":"","policy_enforced":true}`, false},
	} {
		var team upTeam
		if err := json.Unmarshal([]byte(base+c.extra), &team); err != nil {
			t.Fatal(err)
		}
		if g.teamOK(&team) != c.ok {
			t.Errorf("team %s: ok %v, want %v", c.extra, !c.ok, c.ok)
		}
	}
}

func TestWebsocketFiltersAndFailsClosed(t *testing.T) {
	f := newFakeRocky(t)
	g, srv := startGateway(t, f)

	ws, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/api/v4/websocket", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	read := func() map[string]any {
		ws.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, b, err := ws.ReadMessage()
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "CANARY") {
			t.Fatalf("leak: %s", b)
		}
		var m map[string]any
		json.Unmarshal(b, &m)
		return m
	}
	if m := read(); m["event"] != "hello" || m["seq"] != 0.0 {
		t.Fatalf("hello: %v", m)
	}
	if m := read(); m["event"] != "mirror_channels" || m["seq"] != 1.0 {
		t.Fatalf("catalog: %v", m)
	}
	waitFor(t, func() bool { return g.hub.count() == 1 })

	ev := func(event, channel, user, key, inner string) string {
		data, _ := json.Marshal(map[string]any{key: inner, "delete_by": "CANARY",
			"channel_type": "O", "team_id": tTeam, "channel_name": "town-square"})
		return `{"event":"` + event + `","data":` + string(data) + `,"broadcast":{"channel_id":"` + channel + `","user_id":"` + user + `"}}`
	}
	p := func(id, ch, typ string) string {
		return `{"id":"` + id + `","channel_id":"` + ch + `","type":"` + typ + `","user_id":"` + tUser + `","message":"m"}`
	}
	f.events <- ev("posted", tOther, "", "post", p(tOther, tOther, ""))                 // other channel
	f.events <- ev("posted", tChan, tUser, "post", p(tPost, tChan, "system_ephemeral")) // targeted
	f.events <- ev("posted", tChan, "", "post", p(tBurn, tChan, "burn_on_read"))        // hidden type
	f.events <- ev("preferences_changed", tChan, "", "preferences", "[]")               // not allowlisted
	f.events <- ev("post_deleted", tChan, "", "post", `{"id":"`+tPost+`","channel_id":"`+tChan+`","message":"CANARY"}`)

	m := read()
	if m["event"] != "post_deleted" || m["seq"] != 2.0 {
		t.Fatalf("expected only the delete as seq 2, got %v", m)
	}

	ws.WriteJSON(map[string]any{"action": "ping", "seq": 7})
	ws.WriteJSON(map[string]any{"action": "user_typing", "seq": 8, "data": map[string]any{"channel_id": tChan}})
	if m := read(); m["seq_reply"] != 7.0 || m["status"] != "OK" {
		t.Fatalf("ping reply: %v", m)
	}

	// A rejected token fails the mirror closed until restart.
	f.reject.Store(true)
	get(t, srv, "GET", "/api/v4/posts/"+tPost) // cached reads may answer; force an upstream call:
	g.up.cache.invalidate("")
	get(t, srv, "GET", "/api/v4/posts/"+tPost)
	waitFor(t, func() bool { return g.up.isRejected() })
	if code, body, _ := get(t, srv, "GET", "/healthz"); code != 503 || !strings.Contains(body, "token_rejected") {
		t.Fatalf("healthz %d %s", code, body)
	}
	if code, _, _ := get(t, srv, "GET", "/api/v4/mirror/bootstrap"); code != 503 {
		t.Fatalf("bootstrap after rejection: %d", code)
	}
	ws.SetReadDeadline(time.Now().Add(2 * time.Second))
	for {
		if _, _, err := ws.ReadMessage(); err != nil {
			break // socket closed by the gateway
		}
	}
}

func TestSanitizeMobileFileDownload(t *testing.T) {
	for _, tc := range []struct {
		name string
		up   map[string]string
		want string
	}{
		{name: "true", up: map[string]string{"EnableMobileFileDownload": "true"}, want: "true"},
		{name: "false", up: map[string]string{"EnableMobileFileDownload": "false"}, want: "false"},
		{name: "absent", up: map[string]string{}},
		{name: "invalid", up: map[string]string{"EnableMobileFileDownload": "True"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.up["EnableMobileFileUpload"] = "true"
			cfg := sanitizeClientConfig(tc.up)
			if got, ok := cfg["EnableMobileFileDownload"]; got != tc.want || ok != (tc.want != "") {
				t.Errorf("EnableMobileFileDownload = %q, present %t; want %q", got, ok, tc.want)
			}
			if _, ok := cfg["EnableMobileFileUpload"]; ok {
				t.Error("EnableMobileFileUpload was exposed")
			}
		})
	}
}
