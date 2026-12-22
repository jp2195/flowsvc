package api

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// newLimiters returns each token's limiter, or nil when rps is 0, no limit.
func newLimiters(tokens []Token, rps float64, burst int) (map[string]*rate.Limiter, error) {
	if rps == 0 {
		return nil, nil
	}
	if rps < 0 || math.IsNaN(rps) || burst < 1 {
		return nil, errors.New("requests per second must be positive and burst at least 1")
	}
	out := make(map[string]*rate.Limiter, len(tokens))
	for _, t := range tokens {
		out[t.Name] = rate.NewLimiter(rate.Limit(rps), burst)
	}
	return out, nil
}

// limit admits a query request if its token's limiter allows one now, and
// otherwise answers 429 with Retry-After, the whole seconds until it would.
// The limit is each token's own, so a busy dashboard does not slow anyone
// else. It costs nothing to refuse, so it runs before the body is read.
func (s *Server) limit(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token := Caller(r.Context())
		lim := s.limiters[token]
		if lim == nil {
			next(w, r)
			return
		}
		res := lim.Reserve()
		if delay := res.Delay(); delay > 0 {
			res.Cancel()
			secs := int(math.Ceil(delay.Seconds()))
			w.Header().Set("Retry-After", strconv.Itoa(secs))
			s.metrics.rejected.WithLabelValues(token).Inc()
			writeError(w, http.StatusTooManyRequests, ErrRateLimited,
				fmt.Sprintf("this token is sending queries faster than its limit of %g a second; retry in %d s",
					float64(lim.Limit()), secs))
			return
		}
		next(w, r)
	}
}

// responseCache holds query answers for a short while, so the same query
// asked again, by a dashboard refreshing or several viewers of one, is
// answered without ClickHouse. Every token reads the same flows, so they
// share it.
type responseCache struct {
	ttl time.Duration
	// max bounds the entries, maxBytes their keys and bodies together.
	max, maxBytes int
	now           func() time.Time

	mu      sync.Mutex
	entries map[string]cacheEntry
	bytes   int
}

type cacheEntry struct {
	body    []byte
	expires time.Time
}

func newResponseCache(ttl time.Duration, max, maxBytes int) *responseCache {
	return &responseCache{ttl: ttl, max: max, maxBytes: maxBytes, now: time.Now, entries: map[string]cacheEntry{}}
}

func (c *responseCache) get(key string) ([]byte, bool) {
	if c == nil {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok {
		return nil, false
	}
	if !c.now().Before(e.expires) {
		c.drop(key)
		return nil, false
	}
	return e.body, true
}

// drop forgets key, if it is held. Call it with mu held.
func (c *responseCache) drop(key string) {
	if e, ok := c.entries[key]; ok {
		c.bytes -= len(key) + len(e.body)
		delete(c.entries, key)
	}
}

// put stores body under key. When the cache is full of live answers it
// stores nothing rather than evict one: a full cache is already serving.
func (c *responseCache) put(key string, body []byte) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	c.drop(key)
	size := len(key) + len(body)
	full := func() bool { return len(c.entries) >= c.max || c.bytes+size > c.maxBytes }
	if full() {
		for k, e := range c.entries {
			if !now.Before(e.expires) {
				c.drop(k)
			}
		}
		if full() {
			return
		}
	}
	c.entries[key] = cacheEntry{body: body, expires: now.Add(c.ttl)}
	c.bytes += size
}
