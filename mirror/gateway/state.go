package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// maxSeen bounds each seen-id set; past it new ids are not admitted (they then 404).
const maxSeen = 200_000

// Channel bits: which mirrored channels' data referenced a user or emoji.
const (
	bitTS  uint8 = 1
	bitWeb uint8 = 2
)

// seen holds every id the gateway has received inside mirrored channel data, with the channel
// that proved it. Only these ids may be sent to upstream on a browser's behalf, and only within
// their own channel: requester-chosen ids never reach Rocky.
type seen struct {
	mu     sync.RWMutex
	posts  map[string]string // post id -> channel id
	files  map[string]string // file id -> post id
	users  map[string]uint8  // user id -> channel bits
	emojis map[string]seenEmoji
	names  map[string]string // custom emoji name -> id
}

type seenEmoji struct {
	name string
	bits uint8
}

func newSeen() *seen {
	s := &seen{}
	s.clear()
	return s
}

func (s *seen) clear() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.posts = map[string]string{}
	s.files = map[string]string{}
	s.users = map[string]uint8{}
	s.emojis = map[string]seenEmoji{}
	s.names = map[string]string{}
}

// record admits the ids of sanitized posts of channel ch (bit) and what they reference.
func (s *seen) record(bit uint8, ch string, posts []*Post, r *refs) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range posts {
		if len(s.posts) < maxSeen {
			s.posts[p.ID] = ch
			// A validated reply proves its root is in the same channel.
			if validID(p.RootID) {
				s.posts[p.RootID] = ch
			}
		}
		for _, f := range p.FileIDs {
			if len(s.files) < maxSeen {
				s.files[f] = p.ID
			}
		}
	}
	if r == nil {
		return
	}
	for _, u := range r.users {
		if validID(u) && (len(s.users) < maxSeen || s.users[u] != 0) {
			s.users[u] |= bit
		}
	}
	for _, e := range r.emojis {
		if len(s.emojis) < maxSeen || s.emojis[e.ID].bits != 0 {
			s.emojis[e.ID] = seenEmoji{name: e.Name, bits: s.emojis[e.ID].bits | bit}
			s.names[e.Name] = e.ID
		}
	}
}

// purge forgets everything only channel ch (bit) proved.
func (s *seen) purge(bit uint8, ch string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, c := range s.posts {
		if c == ch {
			delete(s.posts, id)
		}
	}
	for f, p := range s.files {
		if _, ok := s.posts[p]; !ok {
			delete(s.files, f)
		}
	}
	for u, b := range s.users {
		if b &^= bit; b == 0 {
			delete(s.users, u)
		} else {
			s.users[u] = b
		}
	}
	for id, e := range s.emojis {
		if e.bits &^= bit; e.bits == 0 {
			delete(s.emojis, id)
			if s.names[e.name] == id {
				delete(s.names, e.name)
			}
		} else {
			s.emojis[id] = e
		}
	}
}

// postChannel returns the channel a seen post belongs to.
func (s *seen) postChannel(id string) (string, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	c, ok := s.posts[id]
	return c, ok
}

func (s *seen) postIn(id, ch string) bool {
	c, ok := s.postChannel(id)
	return ok && c == ch
}

func (s *seen) filePost(id string) (string, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	p, ok := s.files[id]
	return p, ok
}

func (s *seen) userBits(id string) uint8 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.users[id]
}

func (s *seen) emojiBits(id string) uint8 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.emojis[id].bits
}

func (s *seen) emojiName(name string) (string, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	id, ok := s.names[name]
	return id, ok
}

// pin is the validated upstream world: the immutable team and channel and their public data.
type pin struct {
	team    *Team
	channel *Channel
	config  map[string]string
	license map[string]string
}

// webState is the second channel's admission. It is withheld at once on any definitive sign of
// ineligibility; after that (or a definitive failure at startup) it returns only after two good
// checks at least web_readmit_s apart.
type webState struct {
	admitted  bool
	strict    bool      // a definitive failure happened: re-admission needs two spaced checks
	goodSince time.Time // first good check since the last failure, while strict and withheld
	ch        *Channel
	epoch     uint64 // bumped on every revocation: Web work from an older epoch is void
	ctx       context.Context
	cancel    context.CancelFunc
}

type gateway struct {
	cfg  *Config
	up   *upstream
	hub  *hub
	seen *seen

	teamID, channelID, webID string // pinned on first successful validation, never changed
	readerID                 string // the token's user, from its membership records; never served

	mu        sync.RWMutex
	cur       *pin
	web       webState
	gen       uint64 // channel catalog generation
	configAt  time.Time
	ready     bool
	epoch     uint64 // bumped on every loss of availability; work from an older epoch is void
	epochCtx  context.Context
	endEpoch  context.CancelFunc
	reason    string
	lastEvent time.Time

	seenMu sync.Mutex // orders request-side recording against clears and purges
	catMu  sync.Mutex // serializes catalog changes with their broadcast, so generations arrive in order

	advance budget // shared cap on auto-advance page reads

	kick    chan struct{} // a read saw General refused: go down and revalidate now
	webKick chan struct{} // an ambiguous Web signal: recheck Web now (coalesced)
}

// scope binds work to one mirrored channel as admitted when the work started.
type scope struct {
	ch      string
	bit     uint8
	web     bool
	epoch   uint64          // global
	wepoch  uint64          // Web's, when web
	ctx     context.Context // Web's, cancelled on revocation; nil for General
	channel *Channel
}

// scopeFor returns the live scope of a mirrored channel, false for anything else.
func (g *gateway) scopeFor(ch string) (scope, bool) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	if !g.ready || g.up.isRejected() || g.cur == nil || ch == "" {
		return scope{}, false
	}
	switch {
	case ch == g.channelID:
		return scope{ch: ch, bit: bitTS, epoch: g.epoch, channel: g.cur.channel}, true
	case ch == g.webID && g.web.admitted:
		w := &g.web
		return scope{ch: ch, bit: bitWeb, web: true, epoch: g.epoch, wepoch: w.epoch, ctx: w.ctx, channel: w.ch}, true
	}
	return scope{}, false
}

// liveScope reports whether work started in sc may still reach a browser.
func (g *gateway) liveScope(sc scope) bool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.ready && g.epoch == sc.epoch && !g.up.isRejected() && (!sc.web || (g.web.admitted && g.web.epoch == sc.wepoch))
}

func (g *gateway) webLive(wepoch uint64) bool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.web.admitted && g.web.epoch == wepoch
}

// accessRefused is called when a General read is refused (403): the mirror stops at once and
// the supervisor revalidates before any further live updates.
func (g *gateway) accessRefused() {
	g.setDown("access_lost")
	select {
	case g.kick <- struct{}{}:
	default:
	}
}

func (g *gateway) kickWeb() {
	select {
	case g.webKick <- struct{}{}:
	default:
	}
}

// recordLive admits ids only while their scope is live; holding seenMu excludes clears and
// purges, so ids fetched before a loss are never admitted after it.
func (g *gateway) recordLive(sc scope, posts []*Post, r *refs) {
	g.seenMu.Lock()
	defer g.seenMu.Unlock()
	if g.liveScope(sc) {
		g.seen.record(sc.bit, sc.ch, posts, r)
	}
}

// stateCtx is state plus a context cancelled when the epoch ends.
func (g *gateway) stateCtx() (*pin, uint64, context.Context) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	if !g.ready || g.up.isRejected() {
		return nil, 0, nil
	}
	return g.cur, g.epoch, g.epochCtx
}

func newGateway(cfg *Config, token string) *gateway {
	g := &gateway{cfg: cfg, up: newUpstream(cfg, token), hub: newHub(), seen: newSeen(), reason: "starting",
		webID: cfg.WebChannelID, gen: 1, kick: make(chan struct{}, 1), webKick: make(chan struct{}, 1)}
	g.web.ctx, g.web.cancel = context.WithCancel(context.Background())
	g.up.onUnauthorized = func() { g.setDown("token_rejected") }
	return g
}

// state returns the pin and epoch when the mirror may serve, else nil.
func (g *gateway) state() (*pin, uint64) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	if !g.ready || g.up.isRejected() {
		return nil, 0
	}
	return g.cur, g.epoch
}

// live reports whether work started in epoch may still reach a browser.
func (g *gateway) live(epoch uint64) bool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.ready && g.epoch == epoch && !g.up.isRejected()
}

// setDown fails closed: the epoch moves on (in-flight reads are discarded), browser sockets
// close without draining queued events, and cached data is dropped.
func (g *gateway) setDown(reason string) {
	g.seenMu.Lock()
	g.mu.Lock()
	was := g.ready
	g.ready = false
	g.epoch++
	if g.endEpoch != nil {
		g.endEpoch()
	}
	if g.reason != "token_rejected" {
		g.reason = reason
	}
	g.mu.Unlock()
	if reason == "access_lost" || reason == "token_rejected" || reason == "abac_active" {
		g.seen.clear()
	}
	g.seenMu.Unlock()
	g.hub.closeAll()
	g.up.cache.invalidate("")
	if was {
		log.Printf("mirror unavailable: %s", reason)
	}
}

func (g *gateway) setReady() {
	g.mu.Lock()
	g.ready = true
	g.epochCtx, g.endEpoch = context.WithCancel(context.Background())
	g.reason = ""
	g.lastEvent = time.Now()
	g.mu.Unlock()
	log.Printf("mirror available")
}

func (g *gateway) touch() {
	g.mu.Lock()
	g.lastEvent = time.Now()
	g.mu.Unlock()
}

// ---- channel catalog ----

// catalogLocked is the mirror_channels event (without seq) for the current catalog; g.mu held.
func (g *gateway) catalogLocked() []byte {
	return mustJSON(map[string]any{
		"event":     "mirror_channels",
		"data":      map[string]any{"generation": g.gen, "channels": g.channelsLocked()},
		"broadcast": map[string]any{"omit_users": nil, "user_id": "", "channel_id": "", "team_id": g.teamID},
	})
}

// channelsLocked lists the channels browsers may see: General, then Web while admitted.
func (g *gateway) channelsLocked() []*Channel {
	out := []*Channel{}
	if g.cur != nil {
		out = append(out, g.cur.channel)
	}
	if g.web.admitted {
		out = append(out, g.web.ch)
	}
	return out
}

// catalogFrameLocked is the catalog as a socket frame; g.mu held. One that lists Web is tagged
// with Web's epoch, so a copy still queued when Web is withheld is never written.
func (g *gateway) catalogFrameLocked() frame {
	return frame{body: g.catalogLocked(), event: true, web: g.web.admitted, wepoch: g.web.epoch}
}

func (g *gateway) catalogFrame() frame {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.catalogFrameLocked()
}

// changeCatalog applies change under the catalog order; when it reports a visible change the
// generation moves on and every browser gets the new catalog.
func (g *gateway) changeCatalog(change func() bool) {
	g.catMu.Lock()
	defer g.catMu.Unlock()
	g.mu.Lock()
	var f *frame
	if change() {
		g.gen++
		c := g.catalogFrameLocked()
		f = &c
	}
	g.mu.Unlock()
	if f != nil {
		g.hub.broadcast(*f)
	}
}

// revokeWeb withholds Web at once on a definitive loss (see withholdWeb).
func (g *gateway) revokeWeb() { g.withholdWeb(true, nil) }

// withholdWeb withholds Web: its in-flight reads are cancelled and voided, its seen ids and all
// cached reads are dropped, its queued socket frames are discarded, and browsers get a catalog
// without it. strict (a definitive loss) makes re-admission need two spaced good checks; a
// strict gate already set stays. With onlyEpoch set, nothing happens if Web's epoch has moved
// on since (the check that failed is stale).
func (g *gateway) withholdWeb(strict bool, onlyEpoch *uint64) {
	g.catMu.Lock()
	defer g.catMu.Unlock()
	g.seenMu.Lock()
	g.mu.Lock()
	w := &g.web
	if onlyEpoch != nil && w.epoch != *onlyEpoch {
		g.mu.Unlock()
		g.seenMu.Unlock()
		return
	}
	was := w.admitted
	w.admitted, w.goodSince = false, time.Time{}
	w.strict = w.strict || strict
	w.epoch++
	w.cancel()
	w.ctx, w.cancel = context.WithCancel(context.Background())
	var f frame
	if was {
		g.gen++
		f = g.catalogFrameLocked()
	}
	g.mu.Unlock()
	if g.webID != "" {
		g.seen.purge(bitWeb, g.webID)
	}
	g.seenMu.Unlock()
	g.up.cache.invalidate("")
	if was {
		g.hub.broadcast(f)
		log.Printf("web channel withheld")
	}
}

// webGood records a good Web check started in Web epoch e0 (ignored if Web was withheld since):
// admits it (at once unless a definitive loss set the strict gate, else on a second good check
// at least web_readmit_s after the first), or refreshes it.
func (g *gateway) webGood(ch *Channel, e0 uint64) {
	admitted := false
	g.changeCatalog(func() bool {
		w := &g.web
		if w.epoch != e0 {
			return false
		}
		switch {
		case w.admitted:
			same := sameChannel(w.ch, ch)
			w.ch = ch
			return !same
		case !w.strict || (!w.goodSince.IsZero() && time.Since(w.goodSince) >= g.cfg.webReadmit()):
			// Admission satisfies the strict gate: only a new definitive loss sets it again.
			w.admitted, w.ch, w.goodSince, w.strict = true, ch, time.Time{}, false
			admitted = true
			return true
		case w.goodSince.IsZero():
			w.goodSince = time.Now()
		}
		return false
	})
	if admitted {
		log.Printf("web channel available")
	}
}

// updateWeb checks Web within its own checkWindow, with one retry after a transient failure,
// and applies the outcome unless Web's epoch moved on meanwhile. Any failure withholds Web: a
// definitive one (403/404, ineligible) strictly, anything else (timeout, 5xx, bad response)
// until the next good check.
func (g *gateway) updateWeb(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, checkWindow)
	defer cancel()
	g.mu.RLock()
	e0 := g.web.epoch
	g.mu.RUnlock()
	var ch *Channel
	err := g.retryOnce(ctx, nil, func() (err error) {
		ch, err = g.checkWeb(ctx)
		return err
	})
	if err == nil {
		g.webGood(ch, e0)
		return
	}
	g.withholdWeb(errors.Is(err, errAccessLost), &e0)
}

var (
	errAccessLost = errors.New("pinned team or channel no longer open")
	errABACActive = errors.New("upstream attribute-based access control not explicitly off")
)

// validate checks, uncached, that the team and channel are public and open, that their names
// still resolve to the configured immutable ids, and that the reader is positively a member of
// both; then loads public config. Member records are only checked, never kept or served.
// initial is true when the mirror is not yet serving (startup, recovery, -check).
func (g *gateway) validate(ctx context.Context, initial bool) error {
	// Upstream permission policies can deny reads and downloads to other users without marking
	// the team or channel, so a qualifying reader proves nothing for an anonymous audience. They
	// are inert only while attribute-based access control is off: require that, fresh, every time.
	var cfg map[string]string
	if err := g.up.fetchJSON(ctx, "/api/v4/config/client", url.Values{"format": {"old"}}, &cfg); err != nil {
		return classify(err)
	}
	if cfg["EnableAttributeBasedAccessControl"] != "false" {
		return errABACActive
	}
	var t upTeam
	var c upChannel
	if err := g.up.fetchJSON(ctx, "/api/v4/teams/name/"+url.PathEscape(g.cfg.TeamName), nil, &t); err != nil {
		return classify(err)
	}
	if !g.teamOK(&t) {
		return errAccessLost
	}
	if err := g.up.fetchJSON(ctx, "/api/v4/teams/"+t.ID+"/channels/name/"+url.PathEscape(g.cfg.ChannelName), nil, &c); err != nil {
		return classify(err)
	}
	if !g.channelOK(&c, t.ID) {
		return errAccessLost
	}
	// Immutable pins: from config, or (in -check only) from the first resolution.
	if (g.cfg.TeamID != "" && t.ID != g.cfg.TeamID) || (g.cfg.ChannelID != "" && c.ID != g.cfg.ChannelID) ||
		(g.teamID != "" && (t.ID != g.teamID || c.ID != g.channelID)) {
		return errAccessLost
	}
	var tm struct {
		TeamID   string `json:"team_id"`
		UserID   string `json:"user_id"`
		DeleteAt int64  `json:"delete_at"`
	}
	if err := g.up.fetchJSON(ctx, "/api/v4/teams/"+t.ID+"/members/me", nil, &tm); err != nil {
		return classify(err)
	}
	var cm member
	if err := g.up.fetchJSON(ctx, "/api/v4/channels/"+c.ID+"/members/me", nil, &cm); err != nil {
		return classify(err)
	}
	if tm.TeamID != t.ID || tm.DeleteAt != 0 || cm.ChannelID != c.ID || !validID(tm.UserID) || cm.UserID != tm.UserID ||
		(g.readerID != "" && tm.UserID != g.readerID) {
		return errAccessLost
	}
	// Membership is read_channel; history needs read_channel_content, so prove it directly.
	// Only the status matters; the content is discarded.
	var probe PostList
	if err := g.up.fetchJSON(ctx, "/api/v4/channels/"+c.ID+"/posts", url.Values{"page": {"0"}, "per_page": {"1"}}, &probe); err != nil {
		return classify(err)
	}
	if g.teamID == "" {
		// First discovery only, before anything reads them; later runs matched them above.
		g.teamID, g.channelID, g.readerID = t.ID, c.ID, tm.UserID
	}
	// The license gates nothing: fetched fresh on initial validation, then reused by periodic
	// checks for configTTL. Fetched like the checks: under the caller's deadline.
	g.mu.RLock()
	old, fetched := g.cur, g.configAt
	g.mu.RUnlock()
	p := &pin{team: sanitizeTeam(&t), channel: sanitizeChannel(&c), config: sanitizeClientConfig(cfg)}
	if !initial && old != nil && time.Since(fetched) < configTTL {
		p.license = old.license
	} else {
		var lic map[string]string
		if err := g.up.fetchJSON(ctx, "/api/v4/license/client", url.Values{"format": {"old"}}, &lic); err != nil {
			return classify(err)
		}
		p.license, fetched = sanitizeLicense(lic), time.Now()
	}
	g.changeCatalog(func() bool {
		changed := g.cur != nil && !sameChannel(g.cur.channel, p.channel)
		g.cur, g.configAt = p, fetched
		return changed
	})
	return nil
}

type member struct {
	ChannelID string `json:"channel_id"`
	UserID    string `json:"user_id"`
}

// checkWeb checks, uncached, that the Web channel is an open, plain, unarchived channel of the
// pinned team under its fixed name and display name, at its pinned id, and that the reader is a
// member who may read its history. Only by name in the pinned team: no listing, no guessing.
func (g *gateway) checkWeb(ctx context.Context) (*Channel, error) {
	var c upChannel
	if err := g.up.fetchJSON(ctx, "/api/v4/teams/"+g.teamID+"/channels/name/"+url.PathEscape(g.cfg.WebChannelName), nil, &c); err != nil {
		return nil, classify(err)
	}
	if !g.webOK(&c) {
		return nil, errAccessLost
	}
	var cm member
	if err := g.up.fetchJSON(ctx, "/api/v4/channels/"+c.ID+"/members/me", nil, &cm); err != nil {
		return nil, classify(err)
	}
	if cm.ChannelID != c.ID || cm.UserID != g.readerID {
		return nil, errAccessLost
	}
	var probe PostList
	if err := g.up.fetchJSON(ctx, "/api/v4/channels/"+c.ID+"/posts", url.Values{"page": {"0"}, "per_page": {"1"}}, &probe); err != nil {
		return nil, classify(err)
	}
	if g.webID == "" {
		g.webID = c.ID // -check only: serving always starts from the configured pin
	}
	return sanitizeChannel(&c), nil
}

func (g *gateway) teamOK(t *upTeam) bool {
	// Public team per upstream model.Team.IsOpenToAllUsers, plus open type.
	return validID(t.ID) && t.Name == g.cfg.TeamName && t.Type == "O" && t.AllowOpenInvite && t.DeleteAt == 0 &&
		!t.GroupConstrained && !t.PolicyEnforced && t.AllowedDomains != nil && *t.AllowedDomains == ""
}

// openOK: an open, unarchived, plain channel of the team.
func openOK(c *upChannel, teamID string) bool {
	return validID(c.ID) && c.Type == "O" && c.DeleteAt == 0 && c.TeamID == teamID && !c.GroupConstrained && !c.PolicyEnforced
}

func (g *gateway) channelOK(c *upChannel, teamID string) bool {
	return openOK(c, teamID) && c.Name == g.cfg.ChannelName
}

func (g *gateway) webOK(c *upChannel) bool {
	return openOK(c, g.teamID) && c.ID != g.channelID && (g.webID == "" || c.ID == g.webID) &&
		c.Name == g.cfg.WebChannelName && strings.EqualFold(c.DisplayName, g.cfg.WebChannelName)
}

// classify maps an upstream failure to access loss (403/404) or a transient outage.
func classify(err error) error {
	var s statusError
	if errors.As(err, &s) && (s == http.StatusForbidden || s == http.StatusNotFound) {
		return errAccessLost
	}
	return err
}

func reasonFor(err error) string {
	switch {
	case errors.Is(err, errUnauthorized):
		return "token_rejected"
	case errors.Is(err, errABACActive):
		return "abac_active"
	case errors.Is(err, errAccessLost), errors.Is(err, errAccessChange):
		return "access_lost"
	default:
		return "upstream_down"
	}
}

// run supervises validation and the upstream socket until ctx ends.
func (g *gateway) run(ctx context.Context) {
	delay := g.cfg.reconnectMin()
	for ctx.Err() == nil {
		if g.up.isRejected() {
			g.setDown("token_rejected")
			log.Printf("upstream token rejected: restart with a new token to resume")
			<-ctx.Done()
			return
		}
		started := time.Now()
		err := g.validate(ctx, true)
		if err == nil {
			g.updateWeb(ctx)
			err = g.runUpstreamWS(ctx)
		}
		if ctx.Err() != nil {
			return
		}
		g.setDown(reasonFor(err))
		log.Printf("upstream: %s (%v)", reasonFor(err), err)
		if time.Since(started) > time.Minute {
			delay = g.cfg.reconnectMin()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		delay = min(2*delay, g.cfg.reconnectMax())
	}
}
