package proxy

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"github.com/maksimillian1/ha-multitenant-saas-platform/apps/gateway/auth"
	"github.com/maksimillian1/ha-multitenant-saas-platform/apps/gateway/core"
	"github.com/maksimillian1/ha-multitenant-saas-platform/apps/gateway/routes"
)

type Service struct {
	Auth   core.Authenticator
	Routes func() *routes.Table
	Usage  core.UsageReporter
	Log    *slog.Logger
	proxy  *httputil.ReverseProxy
}

type upstreamKey struct{}

// A nil reporter disables usage reporting.
// Longer than the pooler's 30 s query_timeout, so an app's own timeout answer reaches the client.
const UpstreamTimeout = 40 * time.Second

func NewService(authn core.Authenticator, table func() *routes.Table, reporter core.UsageReporter, log *slog.Logger) *Service {
	s := &Service{Auth: authn, Routes: table, Usage: reporter, Log: log}
	s.proxy = &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(pr.In.Context().Value(upstreamKey{}).(*url.URL))
			pr.SetXForwarded()
			// The JWT stays at the gateway; services get only the tenant and the user.
			pr.Out.Header.Del("Authorization")
			pr.Out.Header.Set(core.TenantHeader, pr.In.Header.Get(core.TenantHeader))
			pr.Out.Header.Set(core.UserHeader, pr.In.Header.Get(core.UserHeader))
		},
		Transport: &http.Transport{
			Proxy:                 nil,
			MaxIdleConnsPerHost:   256,
			IdleConnTimeout:       90 * time.Second,
			ResponseHeaderTimeout: UpstreamTimeout,
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			log.ErrorContext(r.Context(), "upstream failed", "path", r.URL.Path, "err", err)
			core.WriteError(w, http.StatusBadGateway, "upstream unavailable")
		},
	}
	return s
}

func (s *Service) Handler(w http.ResponseWriter, r *http.Request) {
	// Never trust a tenant header from the client.
	r.Header.Del(core.TenantHeader)
	for name := range r.Header {
		if strings.HasPrefix(strings.ToLower(name), core.UserHeaderPrefix) {
			r.Header.Del(name)
		}
	}

	token, err := auth.BearerToken(r)
	if err != nil {
		core.WriteError(w, http.StatusUnauthorized, "missing bearer token")
		return
	}
	tenant, user, err := s.Auth.Identify(r.Context(), token)
	if errors.Is(err, auth.ErrTenantBlocked) {
		s.Log.InfoContext(r.Context(), "rejected suspended tenant", "path", r.URL.Path)
		core.WriteError(w, http.StatusForbidden, "tenant suspended")
		return
	}
	if err != nil {
		s.Log.InfoContext(r.Context(), "rejected token", "path", r.URL.Path, "err", err)
		core.WriteError(w, http.StatusUnauthorized, "invalid token")
		return
	}

	// Every request served for a tenant is billed, whatever its status.
	if s.Usage != nil {
		start := time.Now()
		rec := &usageRecorder{ResponseWriter: w, status: http.StatusOK}
		body := &countingBody{ReadCloser: r.Body}
		r.Body, w = body, rec
		defer func() {
			// Headers, bodies and query strings are never reported.
			s.Usage.Report(core.APICallEvent(tenant, start, r.Method, r.URL.Path, rec.status,
				time.Since(start), body.n, rec.bytes))
		}()
	}

	// Routes are matched only after authentication, so unknown paths do not reveal which services exist.
	route := s.Routes().Match(r.Host, r.URL.Path)
	if route == nil {
		core.WriteError(w, http.StatusNotFound, "no such route")
		return
	}
	r.Header.Set(core.TenantHeader, tenant)
	r.Header.Set(core.UserHeader, user)
	s.proxy.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), upstreamKey{}, route.Upstream)))
}

type usageRecorder struct {
	http.ResponseWriter
	status      int
	bytes       int64
	wroteHeader bool
}

func (u *usageRecorder) WriteHeader(code int) {
	if !u.wroteHeader {
		u.status, u.wroteHeader = code, true
	}
	u.ResponseWriter.WriteHeader(code)
}

func (u *usageRecorder) Write(b []byte) (int, error) {
	u.wroteHeader = true
	n, err := u.ResponseWriter.Write(b)
	u.bytes += int64(n)
	return n, err
}

// Lets ReverseProxy's http.ResponseController reach the real writer to flush.
func (u *usageRecorder) Unwrap() http.ResponseWriter { return u.ResponseWriter }

type countingBody struct {
	io.ReadCloser
	n int64
}

func (c *countingBody) Read(p []byte) (int, error) {
	n, err := c.ReadCloser.Read(p)
	c.n += int64(n)
	return n, err
}
