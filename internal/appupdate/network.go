package appupdate

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/hostproxy"
)

// Application maintenance goes through the environment's 前置 first when its
// route has one (user, 2026-12-01: in China the update source is reached the
// way Ferry is), then host proxy settings, and opens the whole route only
// after both failed to connect. HTTP errors retain their original meaning,
// including release absence and update-source rate limits, except those that
// may only mean the 前置 (refusedRelay).
func updateClient(configPath string) *http.Client {
	return updateHTTPClient(&updateTransport{
		host: hostproxy.NewTransport(), hostTimeout: 12 * time.Second,
		openRelay:   func(ctx context.Context) (*http.Client, error) { return relayClient(ctx, configPath) },
		openManaged: func(ctx context.Context) (*http.Client, error) { return managedClient(ctx, configPath) },
	})
}

func updateHTTPClient(transport http.RoundTripper) *http.Client {
	// No overall deadline: metadata requests carry a context deadline and the
	// archive transfer is bounded by its stall watchdog instead.
	return &http.Client{Transport: transport, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) >= 5 || !allowedURL(r.URL, true) {
			return errors.New("更新下载重定向被拒绝")
		}
		return nil
	}}
}

type updateTransport struct {
	host        http.RoundTripper
	hostTimeout time.Duration
	// openRelay is the route's 前置 alone; errNoRelay when it has none.
	openRelay   func(context.Context) (*http.Client, error)
	relayOnce   sync.Once
	relay       *http.Client
	relayFailed atomic.Bool
	openManaged func(context.Context) (*http.Client, error)
	once        sync.Once
	managed     *http.Client
	managedErr  error
}

// errNoRelay: the environment's route has no 前置 (one node, or no proxy
// applied); the update goes over this computer's network as before.
var errNoRelay = errors.New("no relay hop")

func (t *updateTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	if t.openRelay != nil && !t.relayFailed.Load() {
		t.relayOnce.Do(func() {
			if t.relay, _ = t.openRelay(req.Context()); t.relay == nil {
				t.relayFailed.Store(true)
			}
		})
		if !t.relayFailed.Load() {
			resp, err := t.bounded(req, t.relay.Transport)
			if err == nil && !refusedRelay(resp.StatusCode) {
				return resp, nil
			}
			if err == nil {
				resp.Body.Close()
			}
			if err := req.Context().Err(); err != nil {
				return nil, err
			}
			// Later requests of this operation go straight to the next route.
			t.relayFailed.Store(true)
		}
	}
	if resp, err := t.bounded(req, t.host); err == nil {
		return resp, nil
	}
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	t.once.Do(func() { t.managed, t.managedErr = t.openManaged(req.Context()) })
	if t.managedErr != nil {
		return nil, &networkUnavailableError{t.managedErr}
	}
	return t.managed.Transport.RoundTrip(req)
}

// refusedRelay says the answer may only be about the 前置's address, which
// many people share and the update source can limit or refuse: this
// computer's own network asks again. A 404 is about the release.
func refusedRelay(status int) bool {
	return status == http.StatusForbidden || status == http.StatusTooManyRequests || status >= 500
}

// bounded sends req on route, bounding connection and response-header time
// without limiting a healthy archive transfer. Cancelling the caller must
// never start a second route.
func (t *updateTransport) bounded(req *http.Request, route http.RoundTripper) (*http.Response, error) {
	ctx, cancel := context.WithCancel(req.Context())
	timer := time.AfterFunc(t.hostTimeout, cancel)
	resp, err := route.RoundTrip(req.Clone(ctx))
	stopped := timer.Stop()
	if err == nil && stopped && ctx.Err() == nil {
		resp.Body = &routeBody{ReadCloser: resp.Body, cancel: cancel}
		return resp, nil
	}
	cancel()
	if resp != nil && resp.Body != nil {
		resp.Body.Close()
	}
	if err == nil {
		err = context.DeadlineExceeded
	}
	return nil, err
}

func (t *updateTransport) CloseIdleConnections() {
	if closer, ok := t.host.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
	if t.relay != nil {
		t.relay.CloseIdleConnections()
	}
	if t.managed != nil {
		t.managed.CloseIdleConnections()
	}
}

type routeBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

type networkUnavailableError struct{ cause error }

func (e *networkUnavailableError) Error() string {
	return "主机网络无法连接更新源，代理也不可用：" + e.cause.Error()
}
func (e *networkUnavailableError) Unwrap() error { return e.cause }

func (b *routeBody) Close() error {
	defer b.cancel()
	return b.ReadCloser.Close()
}
