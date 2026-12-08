package routes

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"time"
)

const Selector = "hamsp.io/gateway-routes=true"

const (
	saDir    = "/var/run/secrets/kubernetes.io/serviceaccount"
	maxReply = 4 << 20
)

type Lister interface {
	List(ctx context.Context) (map[string][]byte, error)
}

type Loader struct {
	lister Lister
	every  time.Duration
	log    *slog.Logger
	table  atomic.Pointer[Table]
	last   string
}

func NewLoader(lister Lister, every time.Duration, log *slog.Logger) *Loader {
	return &Loader{lister: lister, every: every, log: log}
}

// Table is nil, and routes nothing, until the first list succeeds.
func (l *Loader) Table() *Table { return l.table.Load() }

func (l *Loader) Ready() bool { return l.table.Load() != nil }

// Load keeps the last table when the list fails.
func (l *Loader) Load(ctx context.Context) error {
	sources, err := l.lister.List(ctx)
	if err != nil {
		return err
	}
	t, errs := Parse(sources)
	sig := signature(sources)
	if sig != l.last {
		for _, e := range errs {
			l.log.ErrorContext(ctx, "route left out", "err", e)
		}
		l.log.InfoContext(ctx, "route table loaded", "configmaps", len(sources), "hosts", len(t.byHost))
		l.last = sig
	}
	l.table.Store(t)
	return nil
}

func (l *Loader) Run(ctx context.Context) {
	tick := time.NewTicker(l.every)
	defer tick.Stop()
	for {
		if err := l.Load(ctx); err != nil && ctx.Err() == nil {
			l.log.ErrorContext(ctx, "listing route ConfigMaps failed; keeping the last table", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func signature(sources map[string][]byte) string {
	b, _ := json.Marshal(sources)
	return string(b)
}

type APILister struct {
	baseURL, namespace, selector string
	token                        func() (string, error)
	http                         *http.Client
}

func NewAPILister(baseURL, namespace, selector string, token func() (string, error), httpClient *http.Client) *APILister {
	return &APILister{baseURL: strings.TrimSuffix(baseURL, "/"), namespace: namespace, selector: selector, token: token, http: httpClient}
}

func InClusterLister(namespace string) (*APILister, error) {
	host, port := os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT")
	if host == "" || port == "" {
		return nil, errors.New("routes: not in a cluster")
	}
	ca, err := os.ReadFile(saDir + "/ca.crt")
	if err != nil {
		return nil, fmt.Errorf("routes: reading the cluster CA: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return nil, errors.New("routes: no certificate in the cluster CA file")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	token := func() (string, error) {
		b, err := os.ReadFile(saDir + "/token")
		return strings.TrimSpace(string(b)), err
	}
	return NewAPILister("https://"+net.JoinHostPort(host, port), namespace, Selector, token,
		&http.Client{Timeout: 10 * time.Second, Transport: transport}), nil
}

func (a *APILister) List(ctx context.Context) (map[string][]byte, error) {
	tok, err := a.token()
	if err != nil {
		return nil, fmt.Errorf("routes: service account token: %w", err)
	}
	u := a.baseURL + "/api/v1/namespaces/" + url.PathEscape(a.namespace) + "/configmaps?labelSelector=" + url.QueryEscape(a.selector)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := a.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxReply))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("routes: listing ConfigMaps: %s", resp.Status)
	}
	var list struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Data map[string]string `json:"data"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, fmt.Errorf("routes: listing ConfigMaps: %w", err)
	}
	out := make(map[string][]byte, len(list.Items))
	for _, item := range list.Items {
		out[item.Metadata.Name] = []byte(item.Data[DataKey])
	}
	return out, nil
}
