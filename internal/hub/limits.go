package hub

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"
)

// limiter counts tries in memory. A restart forgets them, which is fine: a restart is not something a guesser controls.
type limiter struct {
	mu sync.Mutex
	m  map[string]*window
}

type window struct {
	n    int
	ends time.Time
}

type limit struct {
	key string
	n   int
	per time.Duration
}

func (l *limiter) take(key string, n int, per time.Duration) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.m == nil {
		l.m = map[string]*window{}
	}
	w := l.m[key]
	if w == nil || time.Now().After(w.ends) {
		w = &window{ends: time.Now().Add(per)}
		l.m[key] = w
	}
	if w.n >= n {
		return false
	}
	w.n++
	return true
}

func (l *limiter) giveBack(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if w := l.m[key]; w != nil && w.n > 0 {
		w.n--
	}
}

func (l *limiter) sweep() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for k, w := range l.m {
		if time.Now().After(w.ends) {
			delete(l.m, k)
		}
	}
}

func (c *call) ip() string { return c.h.ip(c.r) }

// ip is who to count tries against. One IPv6 home has billions of addresses, so those count by network.
func (h *Hub) ip(r *http.Request) string {
	s, _, _ := net.SplitHostPort(r.RemoteAddr)
	if h.c.TrustProxy {
		if f := r.Header.Values("X-Forwarded-For"); len(f) > 0 {
			parts := strings.Split(f[len(f)-1], ",")
			s = strings.TrimSpace(parts[len(parts)-1])
		}
	}
	a, err := netip.ParseAddr(s)
	if err != nil {
		return s
	}
	a = a.Unmap()
	if a.Is6() {
		p, _ := a.WithZone("").Prefix(64)
		return p.String()
	}
	return a.String()
}
