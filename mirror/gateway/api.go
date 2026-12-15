package main

import (
	"context"
	"errors"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const maxStreams = 16

func (g *gateway) handler() http.Handler {
	streams := make(chan struct{}, maxStreams)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "SAMEORIGIN")
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			h.Set("Allow", "GET, HEAD")
			writeError(w, http.StatusMethodNotAllowed)
			return
		}
		p := r.URL.Path
		switch {
		case p == "/healthz":
			g.healthz(w)
		case p == "/api/v4/websocket":
			g.serveWS(w, r)
		case strings.HasPrefix(strings.ToLower(p), "/api/"):
			h.Set("Cache-Control", "no-store")
			g.api(w, r, streams)
		case strings.HasPrefix(p, "/static/"):
			g.static(w, r, strings.TrimPrefix(p, "/static/"))
		case path.Ext(p) != "":
			// App routes never have extensions; /favicon.ico and the like are not the page.
			http.NotFound(w, r)
		default:
			g.rootHTML(w, r)
		}
	})
}

func (g *gateway) healthz(w http.ResponseWriter) {
	g.mu.RLock()
	ready, reason, last := g.ready, g.reason, g.lastEvent
	g.mu.RUnlock()
	w.Header().Set("Cache-Control", "no-store")
	if g.up.isRejected() {
		ready, reason = false, "token_rejected"
	}
	if ready {
		g.mu.RLock()
		n := len(g.channelsLocked())
		g.mu.RUnlock()
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "upstream_ws": "connected",
			"last_upstream_event_age_s": int(time.Since(last).Seconds()), "channels": n})
		return
	}
	writeJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "unavailable", "upstream_ws": "disconnected", "reason": reason})
}

var (
	reInt  = regexp.MustCompile(`^[0-9]{1,15}$`)
	reBool = regexp.MustCompile(`^(true|false)$`)
	reDir  = regexp.MustCompile(`^(up|down)$`)
)

type paramRule int

const (
	pInt paramRule = iota
	pBool
	pPostID
	pDir
)

// The native client's post queries. include_deleted is deliberately absent (admin-only).
var postsParams = map[string]paramRule{
	"page": pInt, "per_page": pInt, "since": pInt, "before": pPostID, "after": pPostID,
	"skipFetchThreads": pBool, "collapsedThreads": pBool, "collapsedThreadsExtended": pBool,
}

var threadParams = map[string]paramRule{
	"perPage": pInt, "fromPost": pPostID, "fromCreateAt": pInt, "fromUpdateAt": pInt,
	"direction": pDir, "skipFetchThreads": pBool, "collapsedThreads": pBool,
	"collapsedThreadsExtended": pBool, "updatesOnly": pBool,
}

// filterQuery keeps only allowed, well-formed params; ok is false when a param names a post
// not seen in channel ch (the request is then refused without asking upstream).
func (g *gateway) filterQuery(in url.Values, rules map[string]paramRule, ch string) (url.Values, bool) {
	out := url.Values{}
	for k, vs := range in {
		rule, allowed := rules[k]
		if !allowed || len(vs) != 1 {
			continue
		}
		v := vs[0]
		switch rule {
		case pInt:
			if !reInt.MatchString(v) {
				continue
			}
			if n, _ := strconv.Atoi(v); (k == "per_page" || k == "perPage") && n > 200 {
				v = "200"
			}
		case pBool:
			if !reBool.MatchString(v) {
				continue
			}
		case pDir:
			if !reDir.MatchString(v) {
				continue
			}
		case pPostID:
			if v == "" {
				continue
			}
			if !g.seen.postIn(v, ch) {
				return nil, false
			}
		}
		out.Set(k, v)
	}
	return out, true
}

// req is one browser request bound to the epoch and the channel scope it started in. Its
// context is cancelled when the mirror goes down or its channel is withheld, and nothing it
// fetched is recorded or written after that.
type req struct {
	g      *gateway
	w      http.ResponseWriter
	r      *http.Request
	ctx    context.Context
	cancel context.CancelFunc
	sc     scope
	stops  []func() bool
	guard  *fillGuard // carried in ctx: shared upstream reads end with the scope
}

// bind moves the request into channel ch's scope; false (answer 404, ask nothing upstream)
// when ch is not a currently mirrored channel.
func (q *req) bind(ch string) bool {
	sc, ok := q.g.scopeFor(ch)
	if !ok || sc.epoch != q.sc.epoch {
		return false
	}
	q.sc = sc
	if sc.ctx != nil {
		q.stops = append(q.stops, context.AfterFunc(sc.ctx, q.cancel))
		q.guard.ends = append(q.guard.ends, sc.ctx)
	}
	return true
}

// bindBits binds a user or emoji to a channel whose data referenced it.
func (q *req) bindBits(bits uint8) bool {
	switch {
	case bits&bitTS != 0:
		return true // requests start bound to General
	case bits&bitWeb != 0:
		return q.bind(q.g.webID)
	}
	return false
}

// dead is the status to answer instead once the request's scope is over: 503 while the whole
// mirror is down, 404 once its channel is withheld; 0 while live.
func (q *req) dead() int {
	switch {
	case !q.g.live(q.sc.epoch):
		return http.StatusServiceUnavailable
	case !q.g.liveScope(q.sc):
		return http.StatusNotFound
	}
	return 0
}

func (q *req) json(v any) {
	if s := q.dead(); s != 0 {
		writeError(q.w, s)
		return
	}
	writeJSON(q.w, http.StatusOK, v)
}

func (q *req) record(posts []*Post, r *refs) { q.g.recordLive(q.sc, posts, r) }

func (g *gateway) api(w http.ResponseWriter, r *http.Request, streams chan struct{}) {
	p, _, down := g.stateCtx()
	if p == nil {
		writeError(w, http.StatusServiceUnavailable)
		return
	}
	sc, ok := g.scopeFor(g.channelID)
	if !ok {
		writeError(w, http.StatusServiceUnavailable)
		return
	}
	q := &req{g: g, w: w, r: r, sc: sc}
	q.guard = &fillGuard{live: func() bool { return q.dead() == 0 }, ends: []context.Context{down}}
	// Every upstream read of this request uses q.ctx, which carries the guard.
	q.ctx, q.cancel = context.WithCancel(context.WithValue(r.Context(), guardKey{}, q.guard))
	defer q.cancel()
	defer context.AfterFunc(down, q.cancel)()
	defer func() {
		for _, stop := range q.stops {
			stop()
		}
	}()
	// boundPost binds to the channel a seen post belongs to.
	boundPost := func(id string) bool {
		ch, ok := g.seen.postChannel(id)
		return ok && q.bind(ch)
	}

	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/v4/"), "/")
	n := len(parts)
	switch {
	case n == 2 && parts[0] == "mirror" && parts[1] == "bootstrap":
		// channels lists what the sidebar may show: General, and Web while admitted. A snapshot
		// listing Web is written only if Web is still admitted in that epoch, else retaken.
		for {
			g.mu.RLock()
			out := map[string]any{"team": p.team, "channel": g.cur.channel, "channels": g.channelsLocked(),
				"channels_generation": g.gen, "config": p.config, "license": p.license}
			web, wepoch := g.web.admitted, g.web.epoch
			g.mu.RUnlock()
			if !web || g.webLive(wepoch) {
				q.json(out)
				break
			}
		}

	case n == 3 && parts[0] == "channels" && parts[2] == "posts" && q.bind(parts[1]):
		params, ok := g.filterQuery(r.URL.Query(), postsParams, q.sc.ch)
		if !ok {
			writeError(w, http.StatusNotFound)
			return
		}
		out, err := q.channelPosts(params)
		if err != nil {
			q.fail(err)
			return
		}
		q.json(out)

	case n == 2 && parts[0] == "posts" && boundPost(parts[1]):
		sp, err := q.livePost(parts[1])
		if err != nil {
			q.fail(err)
			return
		}
		q.json(sp)

	case n == 3 && parts[0] == "posts" && parts[2] == "thread" && boundPost(parts[1]):
		params, ok := g.filterQuery(r.URL.Query(), threadParams, q.sc.ch)
		if !ok {
			writeError(w, http.StatusNotFound)
			return
		}
		var l PostList
		if err := g.up.getJSON(q.ctx, "/api/v4/posts/"+parts[1]+"/thread", params, &l); err != nil {
			q.fail(err)
			return
		}
		out := q.postList(&l, parts[1])
		if out == nil {
			writeError(w, http.StatusNotFound)
			return
		}
		q.json(out)

	case n == 4 && parts[0] == "posts" && parts[2] == "files" && parts[3] == "info" && boundPost(parts[1]):
		sp, err := q.livePost(parts[1])
		if err != nil {
			q.fail(err)
			return
		}
		files := []*FileInfo{}
		if sp.DeleteAt == 0 {
			files = append(files, sp.Metadata.Files...)
		}
		q.json(files)

	case (n == 2 || (n == 3 && (parts[2] == "thumbnail" || parts[2] == "preview"))) && parts[0] == "files":
		variant := ""
		if n == 3 {
			variant = parts[2]
		}
		q.serveFile(parts[1], variant, streams)

	case n == 2 && parts[0] == "users" && q.bindBits(g.seen.userBits(parts[1])):
		var u User
		if err := g.up.getJSON(q.ctx, "/api/v4/users/"+parts[1], nil, &u); err != nil {
			q.fail(err)
			return
		}
		su := sanitizeUser(&u)
		if su == nil || su.ID != parts[1] {
			writeError(w, http.StatusNotFound)
			return
		}
		q.json(su)

	case n == 3 && parts[0] == "users" && parts[2] == "image" && q.bindBits(g.seen.userBits(parts[1])):
		q.serveImage("/api/v4/users/" + parts[1] + "/image")

	case n == 2 && parts[0] == "emoji" && q.bindBits(g.seen.emojiBits(parts[1])):
		q.serveEmoji(parts[1])

	case n == 3 && parts[0] == "emoji" && parts[1] == "name":
		id, ok := g.seen.emojiName(parts[2])
		if !ok || !q.bindBits(g.seen.emojiBits(id)) {
			writeError(w, http.StatusNotFound)
			return
		}
		q.serveEmoji(id)

	case n == 3 && parts[0] == "emoji" && parts[2] == "image" && q.bindBits(g.seen.emojiBits(parts[1])):
		q.serveImage("/api/v4/emoji/" + parts[1] + "/image")

	default:
		writeError(w, http.StatusNotFound)
	}
}

const maxAdvance = 5 // extra upstream pages read past an all-hidden page

// channelPosts serves a channel page. A page (initial, before or after) whose posts are all
// hidden would stall the client, so the gateway reads up to maxAdvance further pages in the
// same direction itself, from the far-end post of upstream's own page, never repeating a
// cursor, within a budget shared by all browsers. The cursors returned are visible ids, or
// empty when nothing is visible (the client only tests them for emptiness, and an empty one
// ends its paging there): hidden ids never reach browsers.
func (q *req) channelPosts(params url.Values) (*PostList, error) {
	path := "/api/v4/channels/" + q.sc.ch + "/posts"
	get := func(v url.Values, out *PostList) error {
		err := q.g.up.getJSON(q.ctx, path, v, out)
		if s, ok := err.(statusError); ok && (s == http.StatusForbidden || s == http.StatusNotFound) {
			// History refused: withhold Web, or stop mirroring and revalidate General.
			if q.sc.web {
				q.g.revokeWeb()
			} else {
				q.g.accessRefused()
			}
		}
		return err
	}
	var first PostList
	if err := get(params, &first); err != nil {
		return nil, err
	}
	out := q.postList(&first, "")
	last := &first
	firstPage := params.Get("page") == "" || params.Get("page") == "0"
	forward := params.Get("after") != "" && params.Get("before") == "" && params.Get("since") == "" && firstPage
	backwards := params.Get("after") == "" && params.Get("since") == "" && (params.Get("before") != "" || firstPage)
	if forward || backwards {
		key := "before"
		if forward {
			key = "after"
		}
		used := map[string]bool{params.Get(key): true}
		// more: upstream's prev/next_post_id only says more exists; it names the next post
		// outside the page and upstream's before/after are strict, so it is never a cursor.
		more := func(l *PostList) bool {
			if forward {
				return validID(l.NextPostID)
			}
			return validID(l.PrevPostID)
		}
		for i := 0; i < maxAdvance && len(out.Order) == 0 && more(last) && q.g.advance.take(); i++ {
			// Continue from this page's far-end raw post, validated as a Town Square post of
			// upstream's own listing.
			cursor := edgeRaw(last, q.sc.ch, forward)
			if cursor == "" || used[cursor] {
				break
			}
			used[cursor] = true
			next := url.Values{key: {cursor}, "page": {"0"}, "per_page": {"200"}}
			for _, k := range []string{"skipFetchThreads", "collapsedThreads", "collapsedThreadsExtended"} {
				if v := params.Get(k); v != "" {
					next.Set(k, v)
				}
			}
			var l PostList
			if err := get(next, &l); err != nil {
				return nil, err
			}
			last, out = &l, q.postList(&l, "")
		}
	}
	older, newer := &first, &first // the raw pages at each end of what was read
	if backwards {
		older = last
	} else if forward {
		newer = last
	}
	// With nothing visible both cursors stay empty, even if upstream has more: handing back
	// the anchor would make the client repeat the identical request indefinitely.
	if len(out.Order) > 0 {
		if validID(older.PrevPostID) {
			out.PrevPostID = out.Order[len(out.Order)-1]
		}
		if validID(newer.NextPostID) {
			out.NextPostID = out.Order[0]
		}
	}
	return out, nil
}

// edgeRaw returns the newest (forward) or oldest id of an upstream page's order (newest first)
// if it is a valid Town Square post present in that page, else "". It is used only as an
// upstream cursor, never sent to browsers.
func edgeRaw(l *PostList, channelID string, forward bool) string {
	if len(l.Order) == 0 {
		return ""
	}
	id := l.Order[len(l.Order)-1]
	if forward {
		id = l.Order[0]
	}
	if p := l.Posts[id]; validID(id) && p != nil && p.ID == id && p.ChannelID == channelID {
		return id
	}
	return ""
}

// budget is a non-blocking token bucket bounding auto-advance reads across all browsers.
type budget struct {
	mu     sync.Mutex
	tokens float64
	last   time.Time
}

const (
	advancePerSec = 1.0
	advanceBurst  = 30.0
)

func (b *budget) take() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	if b.last.IsZero() {
		b.tokens = advanceBurst
	} else {
		b.tokens = min(advanceBurst, b.tokens+now.Sub(b.last).Seconds()*advancePerSec)
	}
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// postList sanitizes and records a list. With root set, the list must contain that post (a
// thread); otherwise nil.
func (q *req) postList(l *PostList, root string) *PostList {
	r := &refs{}
	out := sanitizePostList(l, q.sc.ch, r)
	if root != "" {
		asked := out.Posts[root]
		if asked == nil {
			return nil
		}
		if asked.RootID != "" {
			root = asked.RootID
		}
		if sp, raw := out.Posts[root], l.Posts[root]; sp != nil && raw != nil {
			sp.Participants = visibleParticipants(raw.Participants, out)
		}
	}
	posts := make([]*Post, 0, len(out.Posts))
	for _, p := range out.Posts {
		posts = append(posts, p)
	}
	q.record(posts, r)
	return out
}

// livePost re-reads a seen post from upstream and returns it sanitized, or a not-found error.
func (q *req) livePost(id string) (*Post, error) {
	var raw Post
	if err := q.g.up.getJSON(q.ctx, "/api/v4/posts/"+id, nil, &raw); err != nil {
		return nil, err
	}
	rf := &refs{}
	sp := sanitizePost(&raw, q.sc.ch, rf)
	if sp == nil || sp.ID != id {
		return nil, statusError(http.StatusNotFound)
	}
	q.record([]*Post{sp}, rf)
	return sp, nil
}

func (q *req) serveEmoji(id string) {
	var e Emoji
	if err := q.g.up.getJSON(q.ctx, "/api/v4/emoji/"+id, nil, &e); err != nil {
		q.fail(err)
		return
	}
	se := sanitizeEmoji(&e)
	if se == nil || se.ID != id {
		writeError(q.w, http.StatusNotFound)
		return
	}
	q.json(se)
}

// rasterTypes are served inline; nothing scriptable (SVG, HTML) ever is.
var rasterTypes = map[string]bool{"image/png": true, "image/jpeg": true, "image/gif": true, "image/webp": true, "image/bmp": true}

func baseType(ct string) string {
	t, _, err := mime.ParseMediaType(ct)
	if err != nil {
		return ""
	}
	return strings.ToLower(t)
}

// assetHeaders: sandboxed, and never stored by browsers, so a deletion or access loss takes
// effect on the next view.
func assetHeaders(h http.Header) {
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("Cache-Control", "no-store")
}

func (q *req) serveImage(upPath string) {
	res, err := q.g.up.getImage(q.ctx, upPath)
	if err != nil {
		q.fail(err)
		return
	}
	ct := baseType(res.ctype)
	if !rasterTypes[ct] {
		writeError(q.w, http.StatusNotFound)
		return
	}
	if s := q.dead(); s != 0 {
		writeError(q.w, s)
		return
	}
	h := q.w.Header()
	h.Set("Content-Type", ct)
	assetHeaders(h)
	h.Set("Content-Length", strconv.Itoa(len(res.body)))
	q.w.WriteHeader(http.StatusOK)
	if q.r.Method != http.MethodHead {
		q.w.Write(res.body)
	}
}

// serveFile re-checks on every request that the file belongs to a live, showable Town Square
// post, then serves it: thumbnails via the small-image cache, previews and originals streamed.
func (q *req) serveFile(fileID, variant string, streams chan struct{}) {
	postID, ok := q.g.seen.filePost(fileID)
	ch, chOK := q.g.seen.postChannel(postID)
	if !ok || !chOK || !q.bind(ch) {
		writeError(q.w, http.StatusNotFound)
		return
	}
	sp, err := q.livePost(postID)
	if err != nil {
		q.fail(err)
		return
	}
	var info *FileInfo
	for _, f := range sp.Metadata.Files {
		if f.ID == fileID {
			info = f
		}
	}
	if sp.DeleteAt != 0 || info == nil {
		writeError(q.w, http.StatusNotFound)
		return
	}
	upPath := "/api/v4/files/" + fileID
	if variant != "" {
		upPath += "/" + variant
	}
	if variant == "thumbnail" {
		q.serveImage(upPath)
		return
	}
	select {
	case streams <- struct{}{}:
		defer func() { <-streams }()
	default:
		writeError(q.w, http.StatusServiceUnavailable)
		return
	}
	res, err := q.g.up.open(q.ctx, upPath, nil, false)
	if err != nil {
		q.fail(err)
		return
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		q.fail(statusError(res.StatusCode))
		return
	}
	if s := q.dead(); s != 0 {
		writeError(q.w, s)
		return
	}
	ct := baseType(res.Header.Get("Content-Type"))
	h := q.w.Header()
	if rasterTypes[ct] && q.r.URL.Query().Get("download") == "" {
		h.Set("Content-Type", ct)
		h.Set("Content-Disposition", "inline")
	} else {
		h.Set("Content-Type", "application/octet-stream")
		name := info.Name
		if variant == "preview" {
			name = strings.TrimSuffix(name, filepath.Ext(name)) + "_preview.jpg"
		}
		h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	}
	assetHeaders(h)
	if res.ContentLength >= 0 {
		h.Set("Content-Length", strconv.FormatInt(res.ContentLength, 10))
	}
	q.w.WriteHeader(http.StatusOK)
	if q.r.Method != http.MethodHead {
		io.Copy(q.w, res.Body) // aborted by ctx if the mirror goes down mid-stream
	}
}

// fail maps upstream errors to the mirror's own statuses; upstream bodies are never forwarded.
func (q *req) fail(err error) {
	var s statusError
	if errors.As(err, &s) && s == http.StatusForbidden && q.sc.web {
		q.g.kickWeb() // one Web item refused: recheck Web itself
	}
	switch {
	case q.dead() != 0:
		writeError(q.w, q.dead())
	case errors.As(err, &s) && (s == http.StatusNotFound || s == http.StatusForbidden || s == http.StatusBadRequest):
		writeError(q.w, http.StatusNotFound)
	case errors.As(err, &s) && s == http.StatusTooManyRequests, errors.Is(err, errBusy), errors.Is(err, errUnauthorized):
		writeError(q.w, http.StatusServiceUnavailable)
	default:
		log.Printf("upstream error: %v", err)
		writeError(q.w, http.StatusBadGateway)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write(mustJSON(v))
}

func writeError(w http.ResponseWriter, status int) {
	writeJSON(w, status, map[string]any{
		"id": "mirror.error", "message": http.StatusText(status), "status_code": status,
	})
}

// ---- webapp ----

// documentExts are never served as static files: an HTML (or XML, which can carry XHTML)
// document is the page only through rootHTML, with its CSP and no-cache.
var documentExts = map[string]bool{".html": true, ".htm": true, ".xhtml": true, ".xht": true, ".shtml": true,
	".xml": true, ".xsl": true, ".xslt": true}

// staticTypes covers what the webapp build emits; anything else is application/octet-stream.
var staticTypes = map[string]string{
	".js": "text/javascript; charset=utf-8", ".mjs": "text/javascript; charset=utf-8",
	".css": "text/css; charset=utf-8", ".json": "application/json", ".map": "application/json",
	".txt": "text/plain; charset=utf-8", ".wasm": "application/wasm",
	".svg": "image/svg+xml", ".png": "image/png", ".apng": "image/apng", ".gif": "image/gif",
	".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".webp": "image/webp", ".ico": "image/x-icon",
	".tiff": "image/tiff", ".woff": "font/woff", ".woff2": "font/woff2", ".ttf": "font/ttf", ".otf": "font/otf",
	".eot": "application/vnd.ms-fontobject", ".mp3": "audio/mpeg", ".wav": "audio/wav", ".ogg": "audio/ogg",
}

func (g *gateway) static(w http.ResponseWriter, r *http.Request, rel string) {
	clean := path.Clean("/" + rel)
	ext := strings.ToLower(path.Ext(clean))
	for _, seg := range strings.Split(clean, "/") {
		if strings.HasPrefix(seg, ".") || documentExts[ext] {
			http.NotFound(w, r)
			return
		}
	}
	// A type from the extension only, never sniffed from content (which could yield HTML),
	// and never from the host's mime.types, which differ per machine.
	ctype := staticTypes[ext]
	if ctype == "" {
		ctype = "application/octet-stream"
	}
	f, err := os.Open(filepath.Join(g.cfg.WebappDir, filepath.FromSlash(clean)))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.IsDir() {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Cache-Control", "public, max-age=31556926")
	http.ServeContent(w, r, st.Name(), st.ModTime(), f)
}

// pageCSP keeps the page same-origin only: no external scripts, images, frames or sockets, and
// nothing not listed. The socket is named explicitly for browsers whose 'self' does not cover wss.
func pageCSP(host string) string {
	return "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
		"img-src 'self' data: blob:; font-src 'self' data:; media-src 'self' blob:; worker-src 'self' blob:; " +
		"connect-src 'self' wss://" + host + "; object-src 'none'; frame-src 'none'; frame-ancestors 'self'; " +
		"base-uri 'none'; form-action 'none'"
}

var hostRe = regexp.MustCompile(`^[a-zA-Z0-9.\-]+(:[0-9]{1,5})?$`)

func (g *gateway) rootHTML(w http.ResponseWriter, r *http.Request) {
	f, err := os.Open(filepath.Join(g.cfg.WebappDir, "root.html"))
	if err != nil {
		writeError(w, http.StatusServiceUnavailable)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-cache")
	host := r.Host
	if !hostRe.MatchString(host) {
		host = "invalid.invalid"
	}
	h.Set("Content-Security-Policy", pageCSP(host))
	http.ServeContent(w, r, "root.html", st.ModTime(), f)
}
