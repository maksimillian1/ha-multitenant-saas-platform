package routes

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func mustParse(t *testing.T, sources map[string]string) (*Table, []error) {
	t.Helper()
	raw := map[string][]byte{}
	for k, v := range sources {
		raw[k] = []byte(v)
	}
	return Parse(raw)
}

func upstreamOf(r *Route) string {
	if r == nil {
		return ""
	}
	return r.Upstream.String()
}

// Verifies: gateway-routing AC-1
func TestMatchByHostThenLongestPrefix(t *testing.T) {
	table, errs := mustParse(t, map[string]string{
		"platform": `[{"host":"api.localtest.me","prefix":"/items","upstream":"http://exampleapp:8080"},
		              {"host":"api.localtest.me","prefix":"/items/archive","upstream":"http://archive:8080"}]`,
		"kantor": `[{"host":"kantor.localtest.me","prefix":"/","upstream":"http://kantor:8080"}]`,
		"other":  `[{"host":"other.localtest.me","prefix":"/api/v1","upstream":"http://other:8080"}]`,
	})
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	for _, tc := range []struct{ host, path, want string }{
		{"api.localtest.me", "/items/1", "http://exampleapp:8080"},
		{"api.localtest.me:30080", "/items/archive/2", "http://archive:8080"},
		{"API.LocalTest.me.", "/items", "http://exampleapp:8080"},
		{"api.localtest.me", "/itemsx", ""},
		{"api.localtest.me", "/api/v1/x", ""},
		{"kantor.localtest.me:30080", "/api/v1/x", "http://kantor:8080"},
		{"other.localtest.me", "/api/v1/x", "http://other:8080"},
		{"other.localtest.me", "/api/v2", ""},
		{"unknown.localtest.me", "/items", ""},
		{"", "/items", ""},
	} {
		if got := upstreamOf(table.Match(tc.host, tc.path)); got != tc.want {
			t.Errorf("%s%s: upstream %q, want %q", tc.host, tc.path, got, tc.want)
		}
	}
}

// Verifies: gateway-routing AC-2; T-12
func TestHostClaimedTwiceIsDropped(t *testing.T) {
	table, errs := mustParse(t, map[string]string{
		"app-a":  `[{"host":"shared.localtest.me","prefix":"/","upstream":"http://a:8080"}]`,
		"app-b":  `[{"host":"shared.localtest.me","prefix":"/","upstream":"http://b:8080"}]`,
		"app-ok": `[{"host":"ok.localtest.me","prefix":"/","upstream":"http://ok:8080"}]`,
	})
	if len(errs) == 0 {
		t.Fatal("no error for a host claimed by two ConfigMaps")
	}
	if r := table.Match("shared.localtest.me", "/"); r != nil {
		t.Fatalf("shared host routed to %s, want no route", r.Upstream)
	}
	if upstreamOf(table.Match("ok.localtest.me", "/x")) != "http://ok:8080" {
		t.Fatal("a conflict elsewhere removed an unrelated route")
	}
}

func TestBadEntriesAreRejected(t *testing.T) {
	for name, entry := range map[string]string{
		"no host":           `{"prefix":"/","upstream":"http://a:8080"}`,
		"wildcard host":     `{"host":"*.localtest.me","prefix":"/","upstream":"http://a:8080"}`,
		"host with port":    `{"host":"a.localtest.me:30080","prefix":"/","upstream":"http://a:8080"}`,
		"host with path":    `{"host":"a.localtest.me/x","prefix":"/","upstream":"http://a:8080"}`,
		"relative prefix":   `{"host":"a.localtest.me","prefix":"items","upstream":"http://a:8080"}`,
		"no upstream":       `{"host":"a.localtest.me","prefix":"/"}`,
		"upstream scheme":   `{"host":"a.localtest.me","prefix":"/","upstream":"ftp://a:8080"}`,
		"upstream path":     `{"host":"a.localtest.me","prefix":"/","upstream":"http://a:8080/base"}`,
		"upstream userinfo": `{"host":"a.localtest.me","prefix":"/","upstream":"http://u:p@a:8080"}`,
	} {
		table, errs := mustParse(t, map[string]string{"cm": "[" + entry + "]"})
		if len(errs) == 0 {
			t.Errorf("%s: accepted", name)
		}
		if table.Match("a.localtest.me", "/") != nil {
			t.Errorf("%s: routed", name)
		}
	}
	if _, errs := mustParse(t, map[string]string{"cm": "not json"}); len(errs) == 0 {
		t.Error("broken JSON accepted")
	}
}

type fakeLister struct {
	mu      sync.Mutex
	sources map[string][]byte
	err     error
}

func (f *fakeLister) set(sources map[string]string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sources = map[string][]byte{}
	for k, v := range sources {
		f.sources[k] = []byte(v)
	}
	f.err = err
}

func (f *fakeLister) List(context.Context) (map[string][]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sources, f.err
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Verifies: gateway-routing AC-3
func TestLoaderAppliesChangesAndKeepsLastTableOnError(t *testing.T) {
	lister := &fakeLister{}
	lister.set(nil, errors.New("api server down"))
	l := NewLoader(lister, 10*time.Millisecond, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go l.Run(ctx)

	time.Sleep(50 * time.Millisecond)
	if l.Ready() || l.Table().Match("a.localtest.me", "/") != nil {
		t.Fatal("ready or routing before the first successful load")
	}

	lister.set(map[string]string{"a": `[{"host":"a.localtest.me","prefix":"/","upstream":"http://a:8080"}]`}, nil)
	waitFor(t, "the first table", func() bool { return l.Ready() && l.Table().Match("a.localtest.me", "/") != nil })

	lister.set(map[string]string{"b": `[{"host":"b.localtest.me","prefix":"/","upstream":"http://b:8080"}]`}, nil)
	waitFor(t, "the changed table", func() bool {
		return l.Table().Match("b.localtest.me", "/") != nil && l.Table().Match("a.localtest.me", "/") == nil
	})

	lister.set(nil, errors.New("api server down"))
	time.Sleep(50 * time.Millisecond)
	if l.Table().Match("b.localtest.me", "/") == nil || !l.Ready() {
		t.Fatal("a failed list dropped the last table")
	}
}

func TestAPIListerAsksForLabelledConfigMaps(t *testing.T) {
	var query, auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/namespaces/gateway/configmaps" {
			http.NotFound(w, r)
			return
		}
		query, auth = r.URL.Query().Get("labelSelector"), r.Header.Get("Authorization")
		_, _ = io.WriteString(w, `{"items":[
			{"metadata":{"name":"kantor"},"data":{"routes.json":"[]"}},
			{"metadata":{"name":"empty"},"data":{}}]}`)
	}))
	defer srv.Close()
	l := NewAPILister(srv.URL, "gateway", Selector, func() (string, error) { return "tok", nil }, srv.Client())
	got, err := l.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if query != Selector || auth != "Bearer tok" {
		t.Fatalf("labelSelector %q, Authorization %q", query, auth)
	}
	if string(got["kantor"]) != "[]" || len(got) != 2 || !strings.Contains(Selector, "gateway-routes") {
		t.Fatalf("sources = %q", got)
	}
}
