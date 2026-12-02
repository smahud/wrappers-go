// Parity: dashboard/app.py:41-63,563-598 | DASHBOARD-023, DASHBOARD-024

package dashboardd

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// forwardedAuth copies only Authorization and X-API-Key (non-empty) from the request, keyed lower-case
// (DASHBOARD-023). Nothing else, and never the query string, reaches a probe.
func forwardedAuth(r *http.Request) map[string]string {
	out := map[string]string{}
	for _, name := range []string{"Authorization", "X-Api-Key"} {
		// `{key.lower(): value for ... if value}` over every header line: the last non-empty line wins.
		for _, v := range r.Header.Values(name) {
			if v != "" {
				out[strings.ToLower(name)] = v
			}
		}
	}
	return out
}

// authScope is "anonymous" or the first 24 hex characters of sha256 over "key:value" joined with NUL, sorted by
// key: a non-secret cache namespace.
func authScope(h map[string]string) string {
	if len(h) == 0 {
		return "anonymous"
	}
	keys := make([]string, 0, len(h))
	for k := range h {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = k + ":" + h[k]
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])[:24]
}

type flightKey struct{ signature, scope string }

// flight is one shared refresh: waiters block on done and then read result/err.
type flight struct {
	done   context.Context
	finish context.CancelFunc
	result []byte
	err    error
}

type cachedStatus struct {
	signature, scope string
	at               time.Time
	result           []byte
}

// statusCache is the single cache slot with a hand-rolled single-flight (DASHBOARD-024): the mutex guards only
// the slot and the flight table; probe I/O always runs outside it, in the refresh goroutine.
type statusCache struct {
	mu      sync.Mutex
	cached  *cachedStatus
	flights map[flightKey]*flight
}

// collect returns the snapshot for the current wrappers.json and the caller's credential scope. A hit needs the
// same signature, the same scope and an age below the TTL; concurrent misses share one refresh whose lifetime
// does not depend on any caller (a cancelled caller just stops waiting).
func (s *Server) collect(ctx context.Context, fwd map[string]string) ([]byte, error) {
	m, herr := s.metadata()
	if herr != nil {
		return nil, herr
	}
	sig, scopeName := m.all.Signature(), authScope(fwd)
	key := flightKey{sig, scopeName}

	c := &s.cache
	c.mu.Lock()
	if cs := c.cached; cs != nil && cs.signature == sig && cs.scope == scopeName && s.cfg.Now().Sub(cs.at) < s.cfg.CacheTTL {
		res := cs.result
		c.mu.Unlock()
		return res, nil
	}
	fl := c.flights[key]
	if fl == nil {
		if s.closing.Err() != nil {
			c.mu.Unlock()
			return nil, context.Canceled
		}
		fl = &flight{}
		fl.done, fl.finish = context.WithCancel(context.Background())
		if c.flights == nil {
			c.flights = map[flightKey]*flight{}
		}
		c.flights[key] = fl
		s.refreshes.Add(1)
		go s.refresh(key, fl, m, fwd)
	}
	c.mu.Unlock()

	select {
	case <-fl.done.Done():
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if fl.err != nil {
		return nil, fl.err
	}
	return fl.result, nil
}

// refresh runs one probe set (outside the mutex), then publishes the result to the cache slot and the waiters.
func (s *Server) refresh(key flightKey, fl *flight, m *snapshotScope, fwd map[string]string) {
	defer s.refreshes.Done()
	res, err := s.buildStatus(s.closing, m, fwd)
	c := &s.cache
	c.mu.Lock()
	if c.flights[key] == fl {
		delete(c.flights, key)
	}
	fl.result, fl.err = res, err
	if err == nil {
		c.cached = &cachedStatus{signature: key.signature, scope: key.scope, at: s.cfg.Now(), result: res}
	}
	c.mu.Unlock()
	fl.finish()
}
