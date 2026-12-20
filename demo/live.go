package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// resetEvery is how often the demo's data is rebuilt from the seed. The
// hourly rebuild is the only time-driven process: nothing runs the billing
// or partner schedules, which would cancel the seeded past-due customers.
const resetEvery = time.Hour

// nextReset is the next whole hour after now.
func nextReset(now time.Time) time.Time { return now.Truncate(resetEvery).Add(resetEvery) }

// Live serves the current App and swaps in a fresh one on Reset.
type Live struct {
	build func(time.Time) (*App, error)
	app   atomic.Pointer[App]
	mu    sync.Mutex // one Reset at a time
}

// NewLive builds the first App.
func NewLive(build func(time.Time) (*App, error)) (*Live, error) {
	l := &Live{build: build}
	a, err := build(time.Now())
	if err != nil {
		return nil, err
	}
	l.app.Store(a)
	return l, nil
}

// ServeHTTP loads the App once, so a request finishes on the App it began
// on even if a Reset swaps in a new one meanwhile.
func (l *Live) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	l.app.Load().Handler.ServeHTTP(w, r)
}

// Reset builds a new App outside any request path and swaps it in. A
// failed build keeps the old App.
func (l *Live) Reset(now time.Time) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	a, err := l.build(now)
	if err != nil {
		return err
	}
	l.app.Store(a)
	return nil
}

func (l *Live) loop(ctx context.Context) {
	for {
		wait := time.Until(nextReset(time.Now()))
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		if err := l.Reset(time.Now()); err != nil {
			log.Printf("demo reset failed, keeping the old data: %v", err)
		} else {
			log.Printf("demo reset")
		}
	}
}

func main() {
	flutter, _ := flutterBuild() // nil FS when not built
	live, err := NewLive(func(t time.Time) (*App, error) { return Build(t, flutter) })
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go live.loop(ctx)

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	srv := &http.Server{
		Addr:              ":" + port,
		Handler:           live,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
	}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	log.Printf("Cloudly demo on http://localhost:%s/", port)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}
