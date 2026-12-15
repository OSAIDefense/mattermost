package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	jsonTTL       = 2 * time.Second
	imageTTL      = 5 * time.Minute
	configTTL     = 5 * time.Minute // license, between periodic checks
	maxJSONBytes  = 8 << 20
	maxImageBytes = 1 << 20  // avatars, emoji, thumbnails, previews: buffered and cached
	cacheTotal    = 64 << 20 // hard cap on all cached bytes
	maxQueue      = 256      // requests allowed to wait for the upstream rate limit
	backoff429Min = 5 * time.Second
	backoff429Max = 60 * time.Second
)

var (
	errUnauthorized = errors.New("upstream rejected the session token")
	errBusy         = errors.New("upstream request queue full")
	errNetwork      = errors.New("network error")
)

// transient reports a failure worth one quick retry: upstream 5xx or 429, or the network.
func transient(err error) bool {
	var s statusError
	if errors.As(err, &s) {
		return s >= 500 || s == http.StatusTooManyRequests
	}
	return errors.Is(err, errNetwork)
}

// resp is an upstream answer. Only status, body and content type are kept: upstream headers,
// cookies and error bodies never reach browsers.
type resp struct {
	status int
	body   []byte
	ctype  string
}

type upstream struct {
	base   string // e.g. https://chat.example.org
	client *http.Client
	limit  *rateLimiter
	cache  *respCache

	// onUnauthorized is called (outside locks) whenever upstream answers 401: the gateway
	// fails closed.
	onUnauthorized func()

	mu       sync.Mutex
	token    string
	rejected bool
}

func newUpstream(cfg *Config, token string) *upstream {
	return &upstream{
		base:  strings.TrimRight(cfg.UpstreamURL, "/"),
		token: token,
		client: &http.Client{
			Timeout: 30 * time.Second,
			// Never follow redirects: the token goes only to the configured host.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		limit:          newRateLimiter(cfg.UpstreamRPS),
		cache:          newRespCache(),
		onUnauthorized: func() {},
	}
}

// sessionToken returns the token read at startup. Once upstream rejects it the gateway fails
// closed for the rest of the process: systemd credentials are fixed for the service lifetime,
// so a new token means a restart.
func (u *upstream) sessionToken() (string, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.rejected {
		return "", errUnauthorized
	}
	return u.token, nil
}

func (u *upstream) isRejected() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.rejected
}

// reject records that upstream refused the token and fails the gateway closed.
func (u *upstream) reject() {
	u.mu.Lock()
	u.rejected = true
	u.mu.Unlock()
	u.onUnauthorized()
}

// open sends an authenticated GET and returns the live response; the caller closes the body.
// 401 and 429 are handled here and returned as errors.
func (u *upstream) open(ctx context.Context, path string, q url.Values, prio bool) (*http.Response, error) {
	tok, err := u.sessionToken()
	if err != nil {
		return nil, err
	}
	if err := u.limit.wait(ctx, prio); err != nil {
		return nil, err
	}
	target := u.base + path
	if len(q) > 0 {
		target += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	r, err := u.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("upstream GET %s: %w: %w", path, errNetwork, scrubErr(err))
	}
	switch r.StatusCode {
	case http.StatusUnauthorized:
		r.Body.Close()
		u.reject()
		return nil, errUnauthorized
	case http.StatusTooManyRequests:
		r.Body.Close()
		u.limit.throttle(r.Header.Get("Retry-After"))
		return nil, statusError(http.StatusTooManyRequests)
	}
	u.limit.ok()
	return r, nil
}

func (u *upstream) fetch(ctx context.Context, path string, q url.Values, maxBody int64, prio bool) (*resp, error) {
	r, err := u.open(ctx, path, q, prio)
	if err != nil {
		return nil, err
	}
	defer r.Body.Close()
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil {
		return nil, fmt.Errorf("upstream GET %s: read: %w", path, err)
	}
	if int64(len(body)) > maxBody {
		return nil, fmt.Errorf("upstream GET %s: body over %d bytes", path, maxBody)
	}
	return &resp{status: r.StatusCode, body: body, ctype: r.Header.Get("Content-Type")}, nil
}

// getJSON is a coalesced, briefly cached GET that must answer 200 with JSON. Other statuses
// come back as statusError so callers map them without forwarding upstream bodies.
func (u *upstream) getJSON(ctx context.Context, path string, q url.Values, out any) error {
	r, err := u.cache.get(ctx, "j "+path+"?"+q.Encode(), jsonTTL, func(ctx context.Context) (*resp, error) {
		return u.fetch(ctx, path, q, maxJSONBytes, false)
	})
	if err != nil {
		return err
	}
	if r.status != http.StatusOK {
		return statusError(r.status)
	}
	if err := json.Unmarshal(r.body, out); err != nil {
		return fmt.Errorf("upstream GET %s: bad JSON", path)
	}
	return nil
}

// fetchJSON is an uncached GET that must answer 200 with JSON, for validation only: it runs
// under the caller's context (so its deadline holds) and goes ahead of browser reads in the
// rate limiter.
func (u *upstream) fetchJSON(ctx context.Context, path string, q url.Values, out any) error {
	r, err := u.fetch(ctx, path, q, maxJSONBytes, true)
	if err != nil {
		return err
	}
	if r.status != http.StatusOK {
		return statusError(r.status)
	}
	if err := json.Unmarshal(r.body, out); err != nil {
		return fmt.Errorf("upstream GET %s: bad JSON", path)
	}
	return nil
}

// getImage is a coalesced, cached GET for small images (at most maxImageBytes).
func (u *upstream) getImage(ctx context.Context, path string) (*resp, error) {
	r, err := u.cache.get(ctx, "i "+path, imageTTL, func(ctx context.Context) (*resp, error) {
		return u.fetch(ctx, path, nil, maxImageBytes, false)
	})
	if err != nil {
		return nil, err
	}
	if r.status != http.StatusOK {
		return nil, statusError(r.status)
	}
	return r, nil
}

type statusError int

func (s statusError) Error() string { return fmt.Sprintf("upstream status %d", int(s)) }

func scrubErr(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

// rateLimiter is a token bucket with a bounded wait queue and a global pause after 429s.
type rateLimiter struct {
	mu         sync.Mutex
	rate       float64
	burst      float64
	tokens     float64
	last       time.Time
	waiting    int
	prio       int // priority waiters; browser reads hold back while any wait
	pauseUntil time.Time
	backoff    time.Duration
}

func newRateLimiter(rps int) *rateLimiter {
	return &rateLimiter{rate: float64(rps), burst: float64(2 * rps), tokens: float64(2 * rps), last: time.Now()}
}

// wait takes a token. Priority waiters (validation, one at a time) bypass the queue cap and
// are served before browser reads, but still honour the rate and any 429 pause.
func (l *rateLimiter) wait(ctx context.Context, prio bool) error {
	l.mu.Lock()
	if prio {
		l.prio++
	} else if l.waiting >= maxQueue {
		l.mu.Unlock()
		return errBusy
	} else {
		l.waiting++
	}
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		if prio {
			l.prio--
		} else {
			l.waiting--
		}
		l.mu.Unlock()
	}()
	for {
		l.mu.Lock()
		now := time.Now()
		var need time.Duration
		if now.Before(l.pauseUntil) {
			need = l.pauseUntil.Sub(now)
		} else {
			l.tokens = min(l.burst, l.tokens+now.Sub(l.last).Seconds()*l.rate)
			l.last = now
			if l.tokens >= 1 && (prio || l.prio == 0) {
				l.tokens--
				l.mu.Unlock()
				return nil
			}
			need = time.Duration((1 - l.tokens) / l.rate * float64(time.Second))
		}
		l.mu.Unlock()
		t := time.NewTimer(need)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
}

// throttle pauses all upstream requests after a 429: until upstream's Retry-After (seconds or
// HTTP date) in full when given, else an exponential fallback capped at backoff429Max. A
// pause already running is never shortened.
func (l *rateLimiter) throttle(retryAfter string) {
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.backoff = min(max(2*l.backoff, backoff429Min), backoff429Max)
	until := now.Add(l.backoff)
	ra := strings.TrimSpace(retryAfter)
	if s, err := strconv.ParseInt(ra, 10, 64); err == nil && s >= 0 {
		until = now.Add(time.Duration(min(s, math.MaxInt64/int64(time.Second))) * time.Second)
	} else if t, err := http.ParseTime(ra); err == nil {
		until = t
	}
	if until.After(l.pauseUntil) {
		l.pauseUntil = until
	}
	l.tokens = 0
}

// paused returns how long the 429 pause still has to run.
func (l *rateLimiter) paused() time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	return max(0, time.Until(l.pauseUntil))
}

func (l *rateLimiter) ok() {
	l.mu.Lock()
	l.backoff = 0
	l.mu.Unlock()
}

// respCache coalesces concurrent identical upstream GETs and keeps successful answers for a
// TTL, within a hard byte cap.
// A generation counter makes invalidation complete: entries (even in-flight ones) are dropped
// from the map so later callers fetch afresh, and a fetch that started before the
// invalidation is never stored.
type respCache struct {
	mu      sync.Mutex
	entries map[string]*cacheEntry
	bytes   int
	gen     uint64
}

type cacheEntry struct {
	done    chan struct{}
	r       *resp
	err     error
	expires time.Time
	gen     uint64
	stored  bool
}

func newRespCache() *respCache { return &respCache{entries: map[string]*cacheEntry{}} }

// fillGuard ties shared upstream reads to the browser scope that starts them: no new fill
// starts once the scope is over (checked under the cache lock, so a revocation's invalidation
// either precedes the check or voids the fill), and a running fill is cancelled when any of
// ends is done. Browser cancellation alone does not stop a fill others may be waiting on.
type fillGuard struct {
	live func() bool
	ends []context.Context
}

type guardKey struct{}

var errScopeOver = errors.New("request scope ended")

func (c *respCache) get(ctx context.Context, key string, ttl time.Duration, fetch func(context.Context) (*resp, error)) (*resp, error) {
	c.mu.Lock()
	if e, ok := c.entries[key]; ok {
		select {
		case <-e.done:
			if time.Now().Before(e.expires) {
				c.mu.Unlock()
				return e.r, e.err
			}
			c.remove(key, e)
		default:
			c.mu.Unlock()
			select {
			case <-e.done:
				return e.r, e.err
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}
	guard, _ := ctx.Value(guardKey{}).(*fillGuard)
	if guard != nil && !guard.live() {
		c.mu.Unlock()
		return nil, errScopeOver
	}
	e := &cacheEntry{done: make(chan struct{}), gen: c.gen}
	c.entries[key] = e
	c.mu.Unlock()

	// The fetch must not die with the first caller's request; others may be waiting on it.
	fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 45*time.Second)
	if guard != nil {
		for _, end := range guard.ends {
			defer context.AfterFunc(end, cancel)()
		}
	}
	r, err := fetch(fctx)
	cancel()

	c.mu.Lock()
	e.r, e.err = r, err
	current := c.entries[key] == e
	if current && e.gen == c.gen && err == nil && r.status < 500 && c.bytes+len(r.body) <= cacheTotal {
		c.bytes += len(r.body)
		e.stored = true
		e.expires = time.Now().Add(ttl)
	} else if current {
		delete(c.entries, key)
	}
	close(e.done)
	c.mu.Unlock()
	return r, err
}

// remove must be called with c.mu held.
func (c *respCache) remove(key string, e *cacheEntry) {
	if e.stored {
		c.bytes -= len(e.r.body)
	}
	delete(c.entries, key)
}

// invalidate drops every entry whose key has the prefix ("" for all), in-flight included,
// and stops any fetch already under way from being stored.
func (c *respCache) invalidate(prefix string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gen++
	for k, e := range c.entries {
		if strings.HasPrefix(k, prefix) {
			c.remove(k, e)
		}
	}
}

// sweep drops expired entries.
func (c *respCache) sweep() {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	for k, e := range c.entries {
		if e.stored && now.After(e.expires) {
			c.remove(k, e)
		}
	}
}
