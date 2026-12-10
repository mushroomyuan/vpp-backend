package token

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// craftJWT builds a token whose payload carries the given exp, with a dummy
// signature. Source only decodes exp for refresh scheduling; it never verifies.
func craftJWT(exp time.Time) string {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	payload := base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(`{"exp":%d}`, exp.Unix())))
	return header + "." + payload + ".sig"
}

func tokenServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return srv
}

func okHandler(tokens []string, idx *int32) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		i := int(atomic.AddInt32(idx, 1)) - 1
		if i >= len(tokens) {
			i = len(tokens) - 1
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"access_token":%q,"expires_in":3600}`, tokens[i])
	}
}

func TestTokenCachesWithinLifetime(t *testing.T) {
	var calls int32
	exp := time.Now().Add(time.Hour)
	srv := tokenServer(t, okHandler([]string{craftJWT(exp)}, &calls))

	src, err := NewSource(Config{
		TokenURL: srv.URL, ClientID: "c", ClientSecret: "s",
		RefreshMargin: 30 * time.Second,
	}, nil)
	if err != nil {
		t.Fatalf("NewSource: %v", err)
	}

	first, err := src.Token(context.Background())
	if err != nil {
		t.Fatalf("Token: %v", err)
	}
	second, err := src.Token(context.Background())
	if err != nil {
		t.Fatalf("Token: %v", err)
	}
	if first != second {
		t.Fatal("cached token should be returned on second call")
	}
	if atomic.LoadInt32(&calls) != 1 {
		t.Fatalf("expected 1 fetch, got %d", calls)
	}
}

func TestTokenRequestOmitsScope(t *testing.T) {
	scopeCh := make(chan string, 1)
	srv := tokenServer(t, func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		scopeCh <- r.PostForm.Get("scope")
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"access_token":%q,"expires_in":3600}`, craftJWT(time.Now().Add(time.Hour)))
	})

	src, err := NewSource(Config{
		TokenURL: srv.URL, ClientID: "c", ClientSecret: "s",
		RefreshMargin: 30 * time.Second,
	}, nil)
	if err != nil {
		t.Fatalf("NewSource: %v", err)
	}
	if _, err := src.Token(context.Background()); err != nil {
		t.Fatalf("Token: %v", err)
	}
	if got := <-scopeCh; got != "" {
		t.Fatalf("scope = %q, want empty", got)
	}
}

func TestTokenRefreshesWhenNearExpiry(t *testing.T) {
	base := time.Now()
	var calls int32
	firstToken := craftJWT(base.Add(time.Hour))
	secondToken := craftJWT(base.Add(2 * time.Hour))
	srv := tokenServer(t, okHandler([]string{firstToken, secondToken}, &calls))

	src, err := NewSource(Config{
		TokenURL: srv.URL, ClientID: "c", ClientSecret: "s",
		RefreshMargin: 30 * time.Second,
	}, nil)
	if err != nil {
		t.Fatalf("NewSource: %v", err)
	}

	now := base
	src.now = func() time.Time { return now }

	first, err := src.Token(context.Background())
	if err != nil {
		t.Fatalf("Token: %v", err)
	}

	// Just before the refresh window: still cached.
	now = base.Add(59 * time.Minute)
	cached, err := src.Token(context.Background())
	if err != nil {
		t.Fatalf("Token: %v", err)
	}
	if cached != first {
		t.Fatal("expected cached token before refresh window")
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("expected 1 fetch, got %d", got)
	}

	// Inside the refresh window: re-fetch.
	now = base.Add(59*time.Minute + 31*time.Second)
	second, err := src.Token(context.Background())
	if err != nil {
		t.Fatalf("Token: %v", err)
	}
	if second == first {
		t.Fatal("expected refresh to produce a new token")
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Fatalf("expected 2 fetches, got %d", got)
	}
}

func TestTokenKeepsStaleOnFailure(t *testing.T) {
	base := time.Now()
	var failing int32
	srv := tokenServer(t, func(w http.ResponseWriter, r *http.Request) {
		if atomic.LoadInt32(&failing) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"access_token":%q,"expires_in":3600}`, craftJWT(base.Add(20*time.Second)))
	})

	src, err := NewSource(Config{
		TokenURL: srv.URL, ClientID: "c", ClientSecret: "s",
		RefreshMargin: 30 * time.Second,
	}, nil)
	if err != nil {
		t.Fatalf("NewSource: %v", err)
	}

	now := base
	src.now = func() time.Time { return now }

	first, err := src.Token(context.Background())
	if err != nil {
		t.Fatalf("Token: %v", err)
	}

	atomic.StoreInt32(&failing, 1)
	// Margin is clamped to half of the 20s lifetime (10s); move past that
	// window but keep the token unexpired.
	now = base.Add(11 * time.Second)

	second, err := src.Token(context.Background())
	if err != nil {
		t.Fatalf("expected stale token, got error: %v", err)
	}
	if second != first {
		t.Fatal("expected stale token to be reused")
	}
}

func TestTokenErrorsWhenHardExpiredAndServerFails(t *testing.T) {
	srv := tokenServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})

	src, err := NewSource(Config{
		TokenURL: srv.URL, ClientID: "c", ClientSecret: "s",
		RefreshMargin: time.Second,
	}, nil)
	if err != nil {
		t.Fatalf("NewSource: %v", err)
	}

	if _, err := src.Token(context.Background()); err == nil {
		t.Fatal("expected error when server fails and no token cached")
	}
}

func TestTokenSingleflight(t *testing.T) {
	var calls int32
	entered := make(chan struct{})
	proceed := make(chan struct{})
	release := make(chan struct{})
	exp := time.Now().Add(time.Hour)

	srv := tokenServer(t, func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		<-release
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"access_token":%q,"expires_in":3600}`, craftJWT(exp))
	})

	src, err := NewSource(Config{
		TokenURL: srv.URL, ClientID: "c", ClientSecret: "s",
		RefreshMargin: time.Second,
	}, nil)
	if err != nil {
		t.Fatalf("NewSource: %v", err)
	}

	const n = 8
	results := make([]string, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			entered <- struct{}{}
			<-proceed
			results[i], errs[i] = src.Token(context.Background())
		}(i)
	}
	for i := 0; i < n; i++ {
		<-entered
	}
	close(proceed)
	time.Sleep(100 * time.Millisecond) // let all callers reach the in-flight fetch
	close(release)
	wg.Wait()

	if atomic.LoadInt32(&calls) != 1 {
		t.Fatalf("expected 1 deduplicated fetch, got %d", calls)
	}
	for i := 0; i < n; i++ {
		if errs[i] != nil {
			t.Fatalf("Token[%d]: %v", i, errs[i])
		}
		if results[i] == "" {
			t.Fatalf("Token[%d] empty", i)
		}
	}
}

func TestTokenClampsRefreshMargin(t *testing.T) {
	base := time.Now()
	var calls int32
	srv := tokenServer(t, okHandler([]string{
		craftJWT(base.Add(20 * time.Second)),
		craftJWT(base.Add(time.Hour)),
	}, &calls))

	src, err := NewSource(Config{
		TokenURL: srv.URL, ClientID: "c", ClientSecret: "s",
		RefreshMargin: time.Minute,
	}, nil)
	if err != nil {
		t.Fatalf("NewSource: %v", err)
	}

	now := base
	src.now = func() time.Time { return now }

	first, err := src.Token(context.Background())
	if err != nil {
		t.Fatalf("Token: %v", err)
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("expected 1 fetch, got %d", got)
	}

	// The 1m margin exceeds the 20s lifetime, so it is clamped to 10s:
	// immediately after the fetch the token is still cached.
	now = base.Add(time.Second)
	cached, err := src.Token(context.Background())
	if err != nil {
		t.Fatalf("Token: %v", err)
	}
	if cached != first {
		t.Fatal("expected cached token inside clamped margin")
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("expected cached token, got %d fetches", got)
	}

	// Past the clamped refreshAt, the next call must re-fetch.
	now = base.Add(11 * time.Second)
	second, err := src.Token(context.Background())
	if err != nil {
		t.Fatalf("Token: %v", err)
	}
	if second == first {
		t.Fatal("expected refresh after clamped margin")
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Fatalf("expected 2 fetches, got %d", got)
	}
}

func TestTokenCanceledCallerDoesNotCancelSharedFetch(t *testing.T) {
	var calls int32
	entered := make(chan struct{}, 8)
	release := make(chan struct{})

	srv := tokenServer(t, func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"access_token":%q,"expires_in":3600}`, craftJWT(time.Now().Add(time.Hour)))
	})

	src, err := NewSource(Config{
		TokenURL: srv.URL, ClientID: "c", ClientSecret: "s",
		RefreshMargin: time.Second,
	}, nil)
	if err != nil {
		t.Fatalf("NewSource: %v", err)
	}

	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()

	type result struct {
		token string
		err   error
	}

	res1 := make(chan result, 1)
	go func() {
		token, err := src.Token(ctx1)
		res1 <- result{token: token, err: err}
	}()

	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("fetch did not start")
	}

	// A second caller joins the in-flight refresh.
	res2 := make(chan result, 1)
	go func() {
		token, err := src.Token(context.Background())
		res2 <- result{token: token, err: err}
	}()
	time.Sleep(100 * time.Millisecond) // let the second caller join the flight

	cancel1()

	select {
	case got := <-res1:
		if !errors.Is(got.err, context.Canceled) {
			t.Fatalf("first caller err = %v, want context.Canceled", got.err)
		}
	case <-time.After(time.Second):
		t.Fatal("first caller did not return after cancel")
	}

	close(release)

	select {
	case got := <-res2:
		if got.err != nil {
			t.Fatalf("second caller: %v", got.err)
		}
		if got.token == "" {
			t.Fatal("second caller got empty token")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("second caller did not return")
	}

	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("expected 1 shared fetch, got %d", got)
	}
}
