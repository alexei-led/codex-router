package proxy

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/alexei-led/codex-router/internal/catalog"
	"github.com/alexei-led/codex-router/internal/responses"
)

// Upstream is the only backend the proxy talks to.
const Upstream = "https://chatgpt.com/backend-api/codex"

// Paths the listener serves; anything else is 404.
const (
	PathResponses = "/v1/responses"
	PathModels    = "/v1/models"
	PathHealth    = "/healthz"
)

// HeaderToken carries the per-session secret that Options.Token checks. It
// never goes upstream.
const HeaderToken = "X-Codex-Router-Token"

// ProviderID and ProviderName name the model provider Codex is pointed at
// the proxy with.
const (
	ProviderID   = "router"
	ProviderName = "router"
)

// MaxBodyBytes caps a request body; larger bodies get 413.
const MaxBodyBytes = 32 << 20

// LoopbackHost is the only host the listener binds; DefaultAddr picks an
// ephemeral port on it.
const (
	LoopbackHost = "127.0.0.1"
	DefaultAddr  = LoopbackHost + ":0"
)

// DefaultDecideTimeout bounds Decide when Options.DecideTimeout is zero: the
// default classifier deadline (1500 ms) plus 200 ms, as config.DecideTimeout
// computes for a classifier without a timeout.
const DefaultDecideTimeout = 1700 * time.Millisecond

const (
	readHeaderTimeout = 10 * time.Second
	shutdownGrace     = 5 * time.Second
)

// Decider returns the rewrite for a user step, or false to forward the
// original. It must respect ctx's deadline; the proxy forwards the original
// once the deadline passes, whatever Decide returns later.
type Decider interface {
	Decide(ctx context.Context, req *responses.Request, meta responses.Meta) (responses.Rewrite, bool)
}

// PassthroughNotifier is optionally implemented by a Decider that must clear
// any pending routed reply when metadata proves the request passes through.
type PassthroughNotifier interface {
	PassThrough(meta responses.Meta)
}

// Observer learns the served model, usage and status once per upstream
// attempt. Meta.Receipt records the outcome, including attempts without an
// HTTP response or a completed stream. Receipt is nil for requests that are
// not user steps. Status is zero when no upstream response arrived.
type Observer interface {
	Observe(meta responses.Meta, served string, usage responses.Usage, status int)
}

// Options configure a Server. Upstream overrides the backend in tests only.
// Addr must be on LoopbackHost; empty means DefaultAddr. Client's
// CheckRedirect is always replaced with one that refuses redirects.
// OnCatalog receives every /models 200 body that parses (launcher passes
// catalog.Store.Set). DecideTimeout bounds each Decide call. Token, when set,
// must arrive in HeaderToken on /v1/responses and /v1/models, or the request
// gets 401 unread: any local uid can reach the loopback port. Empty disables
// the check. Listener, when set, is served instead of binding Addr: a
// socket from the service manager, which must be TCP on LoopbackHost.
// Health, when set, adds one line to the /healthz body.
type Options struct {
	Addr             string
	Listener         net.Listener
	Health           func(context.Context) string
	Token            string
	Upstream         string
	Client           *http.Client
	Decider          Decider
	Observer         Observer
	OnCatalog        func(catalog.Catalog)
	Logger           *slog.Logger
	DecideTimeout    time.Duration
	CacheDiagnostics bool
	maxBody          int64 // tests only; 0 means MaxBodyBytes
}

// Server is the loopback proxy. Call Listen, then Serve.
type Server struct {
	opts     Options
	log      *slog.Logger
	client   *http.Client
	timeout  time.Duration
	upstream *url.URL
	ln       net.Listener
	maxBody  int64
	cache    cacheDiagnostics
}

// New returns a Server; nothing is bound until Listen.
func New(o Options) *Server {
	log := o.Logger
	if log == nil {
		log = slog.Default()
	}
	timeout := o.DecideTimeout
	if timeout <= 0 {
		timeout = DefaultDecideTimeout
	}
	maxBody := o.maxBody
	if maxBody <= 0 {
		maxBody = MaxBodyBytes
	}
	return &Server{opts: o, log: log, client: upstreamClient(o.Client), timeout: timeout, maxBody: maxBody}
}

var errRedirect = errors.New("proxy: upstream redirect refused")

func refuseRedirect(*http.Request, []*http.Request) error { return errRedirect }

func upstreamClient(c *http.Client) *http.Client {
	var out http.Client
	if c != nil {
		out = *c
	} else {
		t := http.DefaultTransport.(*http.Transport).Clone()
		// Plain bytes from upstream: no transparent gzip buffering in the
		// stream, and the SSE tee and catalog parse read the body as is.
		t.DisableCompression = true
		out.Transport = t
	}
	out.CheckRedirect = refuseRedirect
	return &out
}

// Listen validates the options and binds the loopback listener, or checks
// Options.Listener. It returns the port.
func (s *Server) Listen() (int, error) {
	if s.ln != nil {
		return 0, errors.New("proxy: already listening")
	}
	up, err := parseUpstream(s.opts.Upstream)
	if err != nil {
		return 0, err
	}
	ln := s.opts.Listener
	if ln == nil {
		if ln, err = bind(s.opts.Addr); err != nil {
			return 0, err
		}
	}
	a, ok := ln.Addr().(*net.TCPAddr)
	if !ok || !a.IP.Equal(net.ParseIP(LoopbackHost)) {
		return 0, fmt.Errorf("proxy: listener on %s: only %s may be served", ln.Addr(), LoopbackHost)
	}
	s.upstream, s.ln = up, ln
	return a.Port, nil
}

func bind(addr string) (net.Listener, error) {
	if addr == "" {
		addr = DefaultAddr
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("proxy: addr %q: %w", addr, err)
	}
	if host != LoopbackHost {
		return nil, fmt.Errorf("proxy: addr %q: only %s may be bound", addr, LoopbackHost)
	}
	ln, err := net.Listen("tcp4", addr)
	if err != nil {
		return nil, fmt.Errorf("proxy: listen: %w", err)
	}
	return ln, nil
}

func parseUpstream(raw string) (*url.URL, error) {
	if raw == "" {
		raw = Upstream
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("proxy: upstream: %w", err)
	}
	if (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.RawQuery != "" {
		return nil, fmt.Errorf("proxy: upstream %q: want scheme://host/path", raw)
	}
	return u, nil
}

// Serve serves until ctx is done, then shuts down: in-flight requests see
// ctx cancelled, which cancels their upstream calls.
func (s *Server) Serve(ctx context.Context) error {
	if s.ln == nil {
		return errors.New("proxy: Serve before Listen")
	}
	srv := &http.Server{
		Handler:           s.routes(),
		ReadHeaderTimeout: readHeaderTimeout,
		ErrorLog:          slog.NewLogLogger(s.log.Handler(), slog.LevelWarn),
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(s.ln) }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	sctx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil {
		_ = srv.Close()
	}
	if err := <-errc; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc(http.MethodPost+" "+PathResponses, s.authorized(s.handleResponses))
	mux.HandleFunc(http.MethodGet+" "+PathModels, s.authorized(s.handleModels))
	mux.HandleFunc(http.MethodGet+" "+PathHealth, func(w http.ResponseWriter, r *http.Request) {
		body := "ok\n"
		if s.opts.Health != nil {
			body += s.opts.Health(r.Context()) + "\n"
		}
		_, _ = io.WriteString(w, body)
	})
	return mux
}

// authorized answers 401 before h reads anything when the token is set and
// the request does not carry it.
func (s *Server) authorized(h http.HandlerFunc) http.HandlerFunc {
	if s.opts.Token == "" {
		return h
	}
	want := []byte(s.opts.Token)
	return func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get(HeaderToken)), want) != 1 {
			s.log.Warn("unauthorized", "path", r.URL.Path)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		h(w, r)
	}
}
