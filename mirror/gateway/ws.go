package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

const (
	maxClients     = 128 // matches the nginx connection cap in front
	clientQueue    = 256
	pingEvery      = 30 * time.Second
	readDeadline   = 90 * time.Second
	writeDeadline  = 10 * time.Second
	maxInboundSize = 4 << 10
	maxUpstreamMsg = 4 << 20
)

// ---- upstream socket ----

type upEvent struct {
	Event     string                     `json:"event"`
	Data      map[string]json.RawMessage `json:"data"`
	Broadcast struct {
		ChannelID             string   `json:"channel_id"`
		UserID                string   `json:"user_id"`
		TeamID                string   `json:"team_id"`
		ConnectionID          string   `json:"connection_id"`
		ContainsSensitiveData bool     `json:"contains_sensitive_data"`
		RequiredPermissions   []string `json:"required_permissions"`
	} `json:"broadcast"`
}

var errAccessChange = errors.New("upstream signalled an access change")

const (
	checkWindow = 10 * time.Second // one deadline for a whole periodic check, retry included
	retryDelay  = 2 * time.Second  // before retrying a 5xx or network failure
)

// revalidate is the periodic check while serving, bounded as a whole by checkWindow from the
// tick: every rate-limit wait, request, retry and config refresh. A transient failure (5xx,
// 429, network) gets one retry, after the 429 pause if any, only if the retry can start
// before the deadline; anything else, including definitive access loss or token rejection,
// fails at once.
// Web is then checked in a window of its own (updateWeb).
func (g *gateway) revalidate(ctx context.Context) error {
	gctx, cancel := context.WithTimeout(ctx, checkWindow)
	defer cancel()
	err := g.retryOnce(gctx, g.kick, func() error { return g.validate(gctx, false) })
	if err == nil {
		g.updateWeb(ctx)
	}
	return err
}

// retryOnce runs check, and once more after a transient failure if the retry can start before
// ctx's deadline (after any 429 pause). A signal on kick during the wait ends it as an access
// change.
func (g *gateway) retryOnce(ctx context.Context, kick chan struct{}, check func() error) error {
	err := check()
	if err == nil || !transient(err) {
		return err
	}
	delay := max(retryDelay, g.up.limit.paused())
	if deadline, _ := ctx.Deadline(); !time.Now().Add(delay).Before(deadline) {
		return err
	}
	t := time.NewTimer(delay)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return err
	case <-kick: // nil: never
		return errAccessChange
	case <-t.C:
	}
	return check()
}

// runUpstreamWS holds the reader's socket, forwarding filtered Town Square events, and
// revalidates access periodically. It returns why it stopped.
func (g *gateway) runUpstreamWS(ctx context.Context) error {
	tok, err := g.up.sessionToken()
	if err != nil {
		return err
	}
	dialer := websocket.Dialer{HandshakeTimeout: 20 * time.Second}
	h := http.Header{"Authorization": {"Bearer " + tok}}
	target := strings.TrimRight(g.cfg.UpstreamWSURL, "/") + "/api/v4/websocket"
	conn, r, err := dialer.DialContext(ctx, target, h)
	if r != nil && r.Body != nil {
		r.Body.Close()
	}
	if err != nil {
		if r != nil && r.StatusCode == http.StatusUnauthorized {
			g.up.reject()
			return errUnauthorized
		}
		if r != nil {
			return fmt.Errorf("upstream websocket: status %d", r.StatusCode)
		}
		return fmt.Errorf("upstream websocket: %w", scrubErr(err))
	}
	defer conn.Close()
	conn.SetReadLimit(maxUpstreamMsg)

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := make(chan error, 1)
	go func() {
		// Keepalive and periodic revalidation; any failure closes the socket.
		ping := time.NewTicker(pingEvery)
		reval := time.NewTicker(g.cfg.revalidate())
		defer ping.Stop()
		defer reval.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ping.C:
				if err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(writeDeadline)); err != nil {
					conn.Close()
					return
				}
			case <-reval.C:
				if err := g.revalidate(ctx); err != nil {
					stop <- err
					conn.Close()
					return
				}
			case <-g.kick:
				stop <- errAccessChange
				conn.Close()
				return
			case <-g.webKick:
				g.updateWeb(ctx)
			}
		}
	}()

	conn.SetPongHandler(func(string) error { return conn.SetReadDeadline(time.Now().Add(readDeadline)) })
	helloSeen := false
	for {
		conn.SetReadDeadline(time.Now().Add(readDeadline))
		_, msg, err := conn.ReadMessage()
		if err != nil {
			select {
			case e := <-stop:
				return e
			default:
			}
			return fmt.Errorf("upstream websocket read: %w", err)
		}
		var ev upEvent
		if json.Unmarshal(msg, &ev) != nil {
			continue
		}
		if !helloSeen {
			if ev.Event != "hello" {
				return errors.New("upstream websocket: no hello")
			}
			helloSeen = true
			g.setReady()
			continue
		}
		g.touch()
		// Access changes are checked before any data filtering.
		switch g.accessAction(&ev) {
		case actDown:
			log.Printf("upstream: access event %s", ev.Event)
			return errAccessChange
		case actRevokeWeb:
			g.revokeWeb()
			continue
		case actRecheckWeb:
			g.kickWeb()
			continue
		case actWithholdRecheckWeb:
			g.withholdWeb(false, nil)
			g.kickWeb()
			continue
		}
		out, sc, err := g.filterEvent(&ev)
		if err != nil {
			return err
		}
		if out != nil {
			// Cached reads predating this event must not be served to later browsers.
			g.up.cache.invalidate("j ")
			g.hub.broadcast(frame{body: out, event: true, web: sc.web, wepoch: sc.wepoch})
		}
	}
}

// accessEvents may change what the reader can see (see accessAction).
var accessEvents = map[string]bool{
	"channel_converted": true, "channel_deleted": true, "channel_restored": true,
	"channel_scheme_updated": true, "channel_member_updated": true, "user_removed": true,
	"update_team": true, "delete_team": true, "update_team_scheme": true, "leave_team": true,
	"role_updated": true, "memberrole_updated": true, "user_role_updated": true,
	"channel_access_control_updated": true, "team_access_control_updated": true,
	"received_group_associated_to_channel": true, "received_group_not_associated_to_channel": true,
	"received_group_associated_to_team": true, "received_group_not_associated_to_team": true,
	"group_member_deleted": true, "permission_policy_updated": true, "custom_profile_attributes_values_updated": true,
	"config_changed": true, "license_changed": true,
}

type action int

const (
	actNone action = iota
	actDown
	actRevokeWeb
	actRecheckWeb
	actWithholdRecheckWeb // withhold until a recheck (no strict gate)
)

// accessAction decides what an access event means. Events about General, the team as a whole
// or the reader's roles take the mirror down to revalidate from scratch. Direct visibility
// changes of Web (conversion, archiving, the reader's removal) withhold it at once; ambiguous
// ones (member or scheme updates, a restore) recheck it. Events about other channels, and
// removals of users other than the reader, change nothing.
func (g *gateway) accessAction(ev *upEvent) action {
	if !accessEvents[ev.Event] {
		// channel_updated for a mirrored channel is checked field by field in filterEvent.
		return actNone
	}
	switch ev.Event {
	case "role_updated", "memberrole_updated", "user_role_updated",
		// Global changes that may alter what anyone can read: revalidate from scratch.
		"permission_policy_updated", "config_changed", "license_changed":
		return actDown
	case "custom_profile_attributes_values_updated":
		// The reader's attributes may feed access policies; only a valid other user's are ignored.
		var u string
		if json.Unmarshal(ev.Data["user_id"], &u) == nil && validID(u) && u != g.readerID {
			return actNone
		}
		return actDown
	case "user_removed", "leave_team":
		// Broadcast to the channel or team when anyone leaves; the reader's own removal also
		// comes addressed to it, and a removal naming no valid user is taken as the reader's.
		var u string
		if ev.Broadcast.UserID == "" && json.Unmarshal(ev.Data["user_id"], &u) == nil && validID(u) && u != g.readerID {
			return actNone
		}
	case "group_member_deleted":
		// The reader left a group, which may have granted its team or channel memberships:
		// revalidate everything. Only a valid other user's record is ignored.
		var m struct {
			UserID string `json:"user_id"`
		}
		if decodeStringField(ev.Data, "group_member", &m) && validID(m.UserID) && m.UserID != g.readerID {
			return actNone
		}
		return actDown
	}
	chans := map[string]bool{ev.Broadcast.ChannelID: true}
	teamHit := ev.Broadcast.TeamID == g.teamID
	var s string
	if json.Unmarshal(ev.Data["channel_id"], &s) == nil {
		chans[s] = true
	}
	if json.Unmarshal(ev.Data["team_id"], &s) == nil && s == g.teamID {
		teamHit = true
	}
	var obj struct {
		ID string `json:"id"`
	}
	if decodeStringField(ev.Data, "channel", &obj) {
		chans[obj.ID] = true
	}
	if decodeStringField(ev.Data, "team", &obj) && obj.ID == g.teamID {
		teamHit = true
	}
	// channel_member_updated carries the member record as a JSON string (app/channel.go).
	var m member
	if decodeStringField(ev.Data, "channelMember", &m) {
		chans[m.ChannelID] = true
	}
	delete(chans, "")
	switch {
	case chans[g.channelID]:
		return actDown
	case g.webID != "" && chans[g.webID]:
		switch ev.Event {
		case "channel_access_control_updated":
			// Carries the channel after a policy change: ineligible withholds at once, eligible
			// is rechecked, unreadable withholds until the recheck.
			var c upChannel
			switch {
			case !decodeStringField(ev.Data, "channel", &c) || c.ID != g.webID:
				return actWithholdRecheckWeb
			case !g.webOK(&c):
				return actRevokeWeb
			}
			return actRecheckWeb
		case "channel_member_updated", "channel_scheme_updated", "channel_restored",
			"received_group_associated_to_channel", "received_group_not_associated_to_channel":
			return actRecheckWeb
		}
		return actRevokeWeb
	case len(chans) > 0:
		return actNone
	case teamHit:
		return actDown
	}
	return actNone
}

// filterEvent returns the sanitized downstream event (without seq) and the channel scope it
// belongs to, nil to drop, or an error when the event contradicts General's validated access.
func (g *gateway) filterEvent(ev *upEvent) ([]byte, scope, error) {
	b := &ev.Broadcast
	// Only plain channel broadcasts: nothing addressed to one user or connection, nothing
	// gated on permissions, and sensitive (admin) variants only as post_deleted tombstones.
	if b.UserID != "" || b.ConnectionID != "" || len(b.RequiredPermissions) > 0 {
		return nil, scope{}, nil
	}
	sc, ok := g.scopeFor(b.ChannelID)
	if !ok || (b.ContainsSensitiveData && ev.Event != "post_deleted") {
		return nil, scope{}, nil
	}
	// lost handles an event showing the channel is no longer eligible.
	lost := func() ([]byte, scope, error) {
		if sc.web {
			g.revokeWeb()
			return nil, scope{}, nil
		}
		return nil, scope{}, errAccessLost
	}
	c := sc.ch
	name := g.cfg.ChannelName
	if sc.web {
		name = g.cfg.WebChannelName
	}
	data := map[string]any{}
	switch ev.Event {
	case "posted", "post_edited", "post_deleted":
		var post Post
		if !decodeStringField(ev.Data, "post", &post) {
			return nil, scope{}, nil
		}
		if ev.Event == "posted" {
			var ctype, tid, cname string
			json.Unmarshal(ev.Data["channel_type"], &ctype)
			json.Unmarshal(ev.Data["team_id"], &tid)
			json.Unmarshal(ev.Data["channel_name"], &cname)
			if ctype != "O" || tid != g.teamID || cname != name {
				return lost()
			}
			data["channel_type"], data["team_id"], data["channel_name"] = ctype, tid, cname
			data["channel_display_name"] = sc.channel.DisplayName
			data["set_online"] = false
		}
		if ev.Event == "post_deleted" {
			post = Post{ID: post.ID, ChannelID: post.ChannelID, RootID: post.RootID, UserID: post.UserID,
				CreateAt: post.CreateAt, UpdateAt: post.UpdateAt, IsPinned: post.IsPinned, Type: post.Type,
				DeleteAt: max(post.DeleteAt, post.UpdateAt, time.Now().UnixMilli())}
		}
		r := &refs{}
		sp := sanitizePost(&post, c, r)
		if sp == nil {
			return nil, scope{}, nil
		}
		g.recordLive(sc, []*Post{sp}, r)
		data["post"] = string(mustJSON(sp))
	case "reaction_added", "reaction_removed":
		var x Reaction
		if !decodeStringField(ev.Data, "reaction", &x) || !g.seen.postIn(x.PostID, c) {
			return nil, scope{}, nil
		}
		x.DeleteAt = 0
		sr := sanitizeReaction(&x, x.PostID, c)
		if sr == nil {
			return nil, scope{}, nil
		}
		g.recordLive(sc, nil, &refs{users: []string{sr.UserID}})
		data["reaction"] = string(mustJSON(sr))
	case "channel_updated":
		var ch upChannel
		if !decodeStringField(ev.Data, "channel", &ch) || ch.ID != c {
			return nil, scope{}, nil
		}
		if (sc.web && !g.webOK(&ch)) || (!sc.web && !g.channelOK(&ch, g.teamID)) {
			return lost()
		}
		// Forwarded, with a new catalog, only when something but activity timestamps changed.
		sch := sanitizeChannel(&ch)
		if !g.updateChannel(sc, sch) {
			return nil, scope{}, nil
		}
		data["channel"] = string(mustJSON(sch))
	default:
		return nil, scope{}, nil
	}
	return mustJSON(map[string]any{
		"event":     ev.Event,
		"data":      data,
		"broadcast": map[string]any{"omit_users": nil, "user_id": "", "channel_id": c, "team_id": ""},
	}), sc, nil
}

// updateChannel stores a mirrored channel's new public fields if its scope is still live,
// reporting whether anything but activity timestamps changed.
func (g *gateway) updateChannel(sc scope, ch *Channel) bool {
	changed := false
	g.changeCatalog(func() bool {
		if !g.ready || g.epoch != sc.epoch || (sc.web && (!g.web.admitted || g.web.epoch != sc.wepoch)) {
			return false
		}
		if sc.web {
			changed = !sameChannel(g.web.ch, ch)
			g.web.ch = ch
		} else {
			changed = !sameChannel(g.cur.channel, ch)
			p := *g.cur
			p.channel = ch
			g.cur = &p
		}
		return changed
	})
	return changed
}

// decodeStringField decodes a field Mattermost sends as a JSON string holding JSON.
func decodeStringField(data map[string]json.RawMessage, key string, out any) bool {
	raw, ok := data[key]
	if !ok {
		return false
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return false
	}
	return json.Unmarshal([]byte(s), out) == nil
}

// ---- downstream sockets ----

// frame is one queued downstream message. Events get their seq when written, so a Web frame
// dropped after a revocation leaves no gap.
type frame struct {
	body   []byte // an event object without seq, or a complete non-event frame
	event  bool
	web    bool   // valid only while Web is still admitted in wepoch
	wepoch uint64 //
}

type client struct {
	conn *websocket.Conn
	send chan frame
	quit chan struct{} // closed on removal: queued frames are discarded, not drained
	seq  int64         // next event seq, owned by the writer
	once sync.Once
}

func (c *client) stop() { c.once.Do(func() { close(c.quit) }) }

type hub struct {
	mu      sync.Mutex
	clients map[*client]struct{}
}

func newHub() *hub { return &hub{clients: map[*client]struct{}{}} }

// add registers a client with its first frames, built under the hub lock so that no broadcast
// (a catalog change in particular) can fall between them and registration.
func (h *hub) add(c *client, first func() []frame) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.clients) >= maxClients {
		return false
	}
	for _, f := range first() {
		c.send <- f
	}
	h.clients[c] = struct{}{}
	return true
}

func (h *hub) remove(c *client) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.clients, c)
	c.stop()
}

// broadcast queues a frame for every client. A client that cannot keep up is disconnected;
// it reconnects and resyncs natively.
func (h *hub) broadcast(f frame) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.clients {
		select {
		case c.send <- f:
		default:
			delete(h.clients, c)
			c.stop()
		}
	}
}

// send queues a non-event frame (a ping reply) for a still-registered client.
func (h *hub) send(c *client, body []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.clients[c]; ok {
		select {
		case c.send <- frame{body: body}:
		default:
		}
	}
}

func (h *hub) closeAll() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.clients {
		delete(h.clients, c)
		c.stop()
	}
}

func (h *hub) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.clients)
}

var upgrader = websocket.Upgrader{
	ReadBufferSize:  1024,
	WriteBufferSize: 4096,
	CheckOrigin:     sameOrigin,
}

// sameOrigin accepts browsers on the mirror's own host (and non-browser clients without Origin).
func sameOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" {
		return true
	}
	u, err := url.Parse(o)
	return err == nil && strings.EqualFold(u.Host, r.Host)
}

func newConnectionID() string {
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, 26)
	rand.Read(b)
	for i := range b {
		b[i] = alphabet[int(b[i])%len(alphabet)]
	}
	return string(b)
}

// serveWS gives each browser socket a fresh hello (new connection_id, seq 0), then the shared
// filtered event stream. Pings are answered locally; every other inbound action is ignored.
func (g *gateway) serveWS(w http.ResponseWriter, r *http.Request) {
	p, epoch := g.state()
	if p == nil {
		writeError(w, http.StatusServiceUnavailable)
		return
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return // the upgrader already answered
	}
	c := &client{conn: conn, send: make(chan frame, clientQueue), quit: make(chan struct{}), seq: 1}
	hello := mustJSON(map[string]any{
		"event": "hello",
		"data": map[string]any{
			"connection_id":   newConnectionID(),
			"server_version":  p.config["Version"],
			"server_hostname": "",
		},
		"broadcast": map[string]any{"omit_users": nil, "user_id": "", "channel_id": "", "team_id": ""},
		"seq":       0,
	})
	// The catalog follows hello as seq 1, snapshotted atomically with registration.
	if !g.hub.add(c, func() []frame { return []frame{{body: hello}, g.catalogFrame()} }) {
		conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseTryAgainLater, ""), time.Now().Add(time.Second))
		conn.Close()
		return
	}
	// setDown bumps the epoch before closing all clients, so a join racing it is caught here.
	if !g.live(epoch) {
		g.hub.remove(c)
	}
	go g.wsWriter(c)
	g.wsReader(c, p.config["Version"])
}

func (g *gateway) wsWriter(c *client) {
	ping := time.NewTicker(pingEvery)
	defer ping.Stop()
	defer c.conn.Close()
	closing := func() {
		c.conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseGoingAway, ""), time.Now().Add(time.Second))
	}
	for {
		select {
		case <-c.quit:
			closing()
			return
		case f := <-c.send:
			select {
			case <-c.quit:
				closing()
				return
			default:
			}
			if f.web && !g.webLive(f.wepoch) {
				continue // queued before Web was withheld
			}
			b := f.body
			if f.event {
				b = append(b[:len(b)-1:len(b)-1], `,"seq":`+strconv.FormatInt(c.seq, 10)+`}`...)
				c.seq++
			}
			c.conn.SetWriteDeadline(time.Now().Add(writeDeadline))
			if c.conn.WriteMessage(websocket.TextMessage, b) != nil {
				g.hub.remove(c)
				return
			}
		case <-ping.C:
			if c.conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(writeDeadline)) != nil {
				g.hub.remove(c)
				return
			}
		}
	}
}

func (g *gateway) wsReader(c *client, version string) {
	defer g.hub.remove(c)
	c.conn.SetReadLimit(maxInboundSize)
	c.conn.SetPongHandler(func(string) error { return c.conn.SetReadDeadline(time.Now().Add(readDeadline)) })
	for {
		c.conn.SetReadDeadline(time.Now().Add(readDeadline))
		_, msg, err := c.conn.ReadMessage()
		if err != nil {
			return
		}
		var in struct {
			Action string `json:"action"`
			Seq    int64  `json:"seq"`
		}
		if json.Unmarshal(msg, &in) != nil || in.Action != "ping" || in.Seq <= 0 {
			continue
		}
		g.hub.send(c, mustJSON(map[string]any{
			"status":    "OK",
			"seq_reply": in.Seq,
			"data":      map[string]any{"text": "pong", "version": version, "server_time": time.Now().UnixMilli(), "node_id": ""},
		}))
	}
}
