package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/maksimillian1/ha-multitenant-saas-platform/apps/gateway/auth"
	"github.com/maksimillian1/ha-multitenant-saas-platform/apps/gateway/core"
	"github.com/maksimillian1/ha-multitenant-saas-platform/apps/gateway/routes"
)

const apiHost = "api.test"

func table(t *testing.T, entries ...string) func() *routes.Table {
	t.Helper()
	tbl, errs := routes.Parse(map[string][]byte{"test": []byte("[" + strings.Join(entries, ",") + "]")})
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	return func() *routes.Table { return tbl }
}

func entry(host, prefix string, u *url.URL) string {
	return `{"host":"` + host + `","prefix":"` + prefix + `","upstream":"` + u.String() + `"}`
}

type fakeAuth struct{}

func (fakeAuth) Identify(_ context.Context, token string) (tenant, user string, err error) {
	if token == "token-suspended" {
		return "", "", auth.ErrTenantBlocked
	}
	tenant, ok := strings.CutPrefix(token, "token-")
	if !ok {
		return "", "", errors.New("bad token")
	}
	return tenant, "user-of-" + tenant, nil
}

type seen struct {
	calls  int
	path   string
	header http.Header
}

func upstream(t *testing.T, name string, s *seen) *url.URL {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.calls++
		s.path = r.URL.Path
		s.header = r.Header.Clone()
		_, _ = io.WriteString(w, name)
	}))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	return u
}

func newGateway(t *testing.T) (http.Handler, *seen, *seen) {
	t.Helper()
	items, archive := &seen{}, &seen{}
	s := NewService(fakeAuth{}, table(t,
		entry(apiHost, "/items", upstream(t, "items", items)),
		entry(apiHost, "/items/archive", upstream(t, "archive", archive)),
	), nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return http.HandlerFunc(s.Handler), items, archive
}

func send(g http.Handler, path, auth string, headers ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, path, nil)
	r.Host = apiHost
	if auth != "" {
		r.Header.Set("Authorization", auth)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		if headers[i] == "Host" {
			r.Host = headers[i+1]
			continue
		}
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	g.ServeHTTP(w, r)
	return w
}

func TestRequestsWithoutValidTokenNeverReachUpstream(t *testing.T) {
	g, items, _ := newGateway(t)
	for _, auth := range []string{"", "Bearer wrong", "Basic token-a"} {
		if w := send(g, "/items", auth); w.Code != http.StatusUnauthorized {
			t.Errorf("auth %q: status %d, want 401", auth, w.Code)
		}
	}
	if w := send(g, "/nope", ""); w.Code != http.StatusUnauthorized {
		t.Errorf("unknown path without token: status %d, want 401", w.Code)
	}
	if items.calls != 0 {
		t.Fatalf("upstream called %d times", items.calls)
	}
}

func TestTenantHeaderComesFromTokenOnly(t *testing.T) {
	g, items, _ := newGateway(t)
	w := send(g, "/items/42", "Bearer token-a", core.TenantHeader, "b")
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	if got := items.header.Values(core.TenantHeader); len(got) != 1 || got[0] != "a" {
		t.Fatalf("upstream %s = %v, want [a]", core.TenantHeader, got)
	}
	if items.header.Get("Authorization") != "" {
		t.Fatal("the token was forwarded upstream")
	}
	if items.path != "/items/42" {
		t.Fatalf("upstream path = %q, want /items/42", items.path)
	}
}

// Verifies: gateway-tenant-header AC-2; T-01, T-04, T-12
func TestUserHeaderComesFromTokenOnly(t *testing.T) {
	g, items, _ := newGateway(t)
	w := send(g, "/items", "Bearer token-a",
		"X-User-Id", "user-of-b", "X-User-Email", "boss@b.test", "X-User-Roles", "admin", "x-user-anything", "1",
		"Connection", "X-User-Id")
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	if got := items.header.Values(core.UserHeader); len(got) != 1 || got[0] != "user-of-a" {
		t.Fatalf("upstream %s = %v, want [user-of-a]", core.UserHeader, got)
	}
	for name := range items.header {
		if strings.HasPrefix(strings.ToLower(name), core.UserHeaderPrefix) && name != http.CanonicalHeaderKey(core.UserHeader) {
			t.Errorf("client header %s reached the upstream", name)
		}
	}
}

func TestRoutesMatchByLongestPrefixOnPathBoundaries(t *testing.T) {
	g, _, _ := newGateway(t)
	for path, want := range map[string]string{
		"/items":           "items",
		"/items/1":         "items",
		"/items/archive":   "archive",
		"/items/archive/2": "archive",
		"/itemsx":          "",
		"/other":           "",
	} {
		w := send(g, path, "Bearer token-a")
		if want == "" {
			if w.Code != http.StatusNotFound {
				t.Errorf("%s: status %d, want 404", path, w.Code)
			}
			continue
		}
		if w.Body.String() != want {
			t.Errorf("%s: routed to %q, want %q", path, w.Body, want)
		}
	}
}

// Verifies: gateway-routing AC-4; T-12
func TestUnknownHostGets404AndReachesNoUpstream(t *testing.T) {
	g, items, archive := newGateway(t)
	for _, host := range []string{"unknown.test", "api.test.evil.test", "", "127.0.0.1"} {
		if w := send(g, "/items", "Bearer token-a", "Host", host); w.Code != http.StatusNotFound {
			t.Errorf("host %q: status %d, want 404", host, w.Code)
		}
	}
	if w := send(g, "/items", "", "Host", "unknown.test"); w.Code != http.StatusUnauthorized {
		t.Errorf("unknown host without a token: status %d, want 401", w.Code)
	}
	if items.calls+archive.calls != 0 {
		t.Fatalf("an unknown host reached an upstream %d times", items.calls+archive.calls)
	}
}

// Verifies: gateway-routing AC-1; T-01
func TestSamePathsOnTwoHostsReachTheirOwnApp(t *testing.T) {
	a, b := &seen{}, &seen{}
	s := NewService(fakeAuth{}, table(t,
		entry("a.test", "/", upstream(t, "app-a", a)),
		entry("b.test", "/", upstream(t, "app-b", b)),
	), nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	g := http.HandlerFunc(s.Handler)
	for host, want := range map[string]string{"a.test": "app-a", "b.test:30080": "app-b"} {
		w := send(g, "/api/v1/tasks?x=1", "Bearer token-t", "Host", host)
		if w.Code != http.StatusOK || w.Body.String() != want {
			t.Errorf("%s: status %d, body %q; want %s", host, w.Code, w.Body, want)
		}
	}
	for name, got := range map[string]*seen{"a": a, "b": b} {
		if got.calls != 1 || got.path != "/api/v1/tasks" || got.header.Get(core.TenantHeader) != "t" || got.header.Get(core.UserHeader) != "user-of-t" {
			t.Errorf("app %s: calls %d, path %q, headers %v", name, got.calls, got.path, got.header)
		}
	}
}

func TestUnreachableUpstreamIs502(t *testing.T) {
	down, _ := url.Parse("http://127.0.0.1:1")
	s := NewService(fakeAuth{}, table(t, entry(apiHost, "/items", down)), nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if w := send(http.HandlerFunc(s.Handler), "/items", "Bearer token-a"); w.Code != http.StatusBadGateway {
		t.Fatalf("status %d, want 502", w.Code)
	}
}

type fakeReporter struct {
	mu     sync.Mutex
	events []core.UsageEvent
}

func (f *fakeReporter) Report(e core.UsageEvent) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, e)
}

func reportingGateway(t *testing.T) (http.Handler, *fakeReporter) {
	t.Helper()
	rep := &fakeReporter{}
	down, _ := url.Parse("http://127.0.0.1:1")
	s := NewService(fakeAuth{}, table(t,
		entry(apiHost, "/items", upstream(t, "items", &seen{})),
		entry(apiHost, "/down", down),
	), rep, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return http.HandlerFunc(s.Handler), rep
}

func TestUsageEventDescribesTheRequest(t *testing.T) {
	g, rep := reportingGateway(t)
	r := httptest.NewRequest(http.MethodPost, "/items/42?secret=s3cr3t", strings.NewReader("hello"))
	r.Host = apiHost
	r.Header.Set("Authorization", "Bearer token-a")
	w := httptest.NewRecorder()
	g.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d", w.Code)
	}
	if len(rep.events) != 1 {
		t.Fatalf("%d usage events, want 1", len(rep.events))
	}
	e := rep.events[0]
	if e.TenantID != "a" || e.Metric != "api_calls" || e.Quantity != 1 || e.ID == "" || e.Time.IsZero() {
		t.Fatalf("event = %+v", e)
	}
	a := e.Attributes
	if a["method"] != "POST" || a["path"] != "/items/42" || a["status"] != 200 ||
		a["request_bytes"] != int64(5) || a["response_bytes"] != int64(len("items")) {
		t.Fatalf("attributes = %v", a)
	}
	if _, ok := a["duration_ms"]; !ok {
		t.Fatal("no duration_ms")
	}
	if raw, _ := json.Marshal(e); strings.Contains(string(raw), "s3cr3t") || strings.Contains(string(raw), "token-a") {
		t.Fatalf("the event leaks the query string or the token: %s", raw)
	}
}

func TestUsageEventKeepsErrorStatus(t *testing.T) {
	g, rep := reportingGateway(t)
	send(g, "/nope", "Bearer token-a")
	send(g, "/down/1", "Bearer token-b")
	if len(rep.events) != 2 {
		t.Fatalf("%d usage events, want 2", len(rep.events))
	}
	if rep.events[0].Attributes["status"] != http.StatusNotFound || rep.events[1].Attributes["status"] != http.StatusBadGateway ||
		rep.events[1].TenantID != "b" {
		t.Fatalf("events = %+v", rep.events)
	}
}

func TestRejectedRequestsAreNotReported(t *testing.T) {
	g, rep := reportingGateway(t)
	for _, auth := range []string{"", "Bearer wrong", "Basic token-a"} {
		if w := send(g, "/items", auth); w.Code != http.StatusUnauthorized {
			t.Fatalf("auth %q: status %d", auth, w.Code)
		}
	}
	if len(rep.events) != 0 {
		t.Fatalf("rejected requests produced usage events: %+v", rep.events)
	}
}

// Verifies: gateway-auth AC-2
func TestBlockedTenantGets403(t *testing.T) {
	g, items, _ := newGateway(t)
	rec := send(g, "/items", "Bearer token-suspended")
	if rec.Code != http.StatusForbidden || items.calls != 0 {
		t.Fatalf("status %d, upstream calls %d; want 403 and none", rec.Code, items.calls)
	}
}

// Verifies: gateway-tenant-header AC-1
func TestUpstreamTimeoutOutlastsQueryLimit(t *testing.T) {
	const poolerQueryTimeout = 30 * time.Second
	s := NewService(fakeAuth{}, table(t), nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if got := s.proxy.Transport.(*http.Transport).ResponseHeaderTimeout; got <= poolerQueryTimeout {
		t.Fatalf("the gateway gives up on an upstream after %s, before the pooler's %s query limit", got, poolerQueryTimeout)
	}
}
