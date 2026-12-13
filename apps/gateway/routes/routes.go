// Package routes holds the gateway's route table: host and path prefix to an
// upstream, read from labelled ConfigMaps the platform renders (ADR-0013).
package routes

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"sort"
	"strings"
)

const DataKey = "routes.json"

// "/items" matches "/items/1" but not "/itemsx"; "/" matches every path.
type Route struct {
	Host     string
	Prefix   string
	Upstream *url.URL
}

type Table struct {
	byHost map[string][]Route
}

type entry struct {
	Host     string `json:"host"`
	Prefix   string `json:"prefix"`
	Upstream string `json:"upstream"`
}

var hostRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$`)

// Parse builds a table from route lists keyed by their ConfigMap. A bad entry is
// left out; a host and prefix listed by two ConfigMaps is left out of both.
func Parse(sources map[string][]byte) (*Table, []error) {
	var errs []error
	owners := map[[2]string][]string{}
	found := map[[2]string]Route{}

	names := make([]string, 0, len(sources))
	for name := range sources {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		var entries []entry
		if err := json.Unmarshal(sources[name], &entries); err != nil {
			errs = append(errs, fmt.Errorf("configmap %s: %w", name, err))
			continue
		}
		for _, e := range entries {
			r, err := parseEntry(e)
			if err != nil {
				errs = append(errs, fmt.Errorf("configmap %s: %w", name, err))
				continue
			}
			key := [2]string{r.Host, r.Prefix}
			owners[key] = append(owners[key], name)
			found[key] = r
		}
	}

	t := &Table{byHost: map[string][]Route{}}
	for key, r := range found {
		if len(owners[key]) > 1 {
			errs = append(errs, fmt.Errorf("host %s prefix %s is listed by %v: left out", key[0], key[1], owners[key]))
			continue
		}
		t.byHost[r.Host] = append(t.byHost[r.Host], r)
	}
	for _, rs := range t.byHost {
		// Longest prefix first, so "/items/archive" wins over "/items".
		sort.Slice(rs, func(i, j int) bool { return len(rs[i].Prefix) > len(rs[j].Prefix) })
	}
	return t, errs
}

func parseEntry(e entry) (Route, error) {
	if !hostRe.MatchString(e.Host) {
		return Route{}, fmt.Errorf("host %q: want a lowercase DNS name without port or wildcard", e.Host)
	}
	if !strings.HasPrefix(e.Prefix, "/") {
		return Route{}, fmt.Errorf("host %s prefix %q: want an absolute path", e.Host, e.Prefix)
	}
	u, err := url.Parse(e.Upstream)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return Route{}, fmt.Errorf("host %s upstream %q: want http(s)://service:port with no path", e.Host, e.Upstream)
	}
	u.Path = ""
	return Route{Host: e.Host, Prefix: strings.TrimSuffix(e.Prefix, "/"), Upstream: u}, nil
}

func (t *Table) Match(host, path string) *Route {
	if t == nil {
		return nil
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	rs := t.byHost[strings.TrimSuffix(strings.ToLower(host), ".")]
	for i := range rs {
		p := rs[i].Prefix
		if p == "" || path == p || strings.HasPrefix(path, p+"/") {
			return &rs[i]
		}
	}
	return nil
}
