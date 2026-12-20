package main

import (
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Protections for a public sandbox, around the whole app:
//   - request bodies are capped (imports included);
//   - each client IP gets a request budget per minute, smaller for writes;
//   - nothing is indexed by search engines.
//
// There is no mail (no password reset or sign-up) and no payment gateway
// but golaravel's test driver; data resets every hour.

const (
	maxBody       = 1 << 20 // 1 MB per request
	readsPerMin   = 300
	writesPerMin  = 40
	limiterWindow = time.Minute
)

func sandbox(next http.Handler) http.Handler {
	lim := &limiter{hits: map[string]*bucket{}}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
		write := r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions
		if !lim.allow(clientIP(r), write, time.Now()) {
			w.Header().Set("Retry-After", "60")
			http.Error(w, "Too many requests from your address. The demo allows "+fmt.Sprint(readsPerMin)+" requests a minute; try again shortly.", http.StatusTooManyRequests)
			return
		}
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		}
		next.ServeHTTP(w, r)
	})
}

// clientIP is the address goplesk's proxy saw: the last X-Forwarded-For
// entry (the one the proxy appended), else the connection's address.
func clientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		parts := strings.Split(xff, ",")
		return strings.TrimSpace(parts[len(parts)-1])
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

type bucket struct {
	start         time.Time
	reads, writes int
}

type limiter struct {
	mu    sync.Mutex
	hits  map[string]*bucket
	swept time.Time
}

func (l *limiter) allow(ip string, write bool, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Sub(l.swept) > limiterWindow {
		for k, b := range l.hits {
			if now.Sub(b.start) > limiterWindow {
				delete(l.hits, k)
			}
		}
		l.swept = now
	}
	b := l.hits[ip]
	if b == nil || now.Sub(b.start) > limiterWindow {
		b = &bucket{start: now}
		l.hits[ip] = b
	}
	b.reads++
	if write {
		b.writes++
	}
	return b.reads <= readsPerMin && b.writes <= writesPerMin
}
