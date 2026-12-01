package appupdate

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/appupdate/catalog"
	"github.com/Lee-xeo/Claude-Cage/internal/version"
)

func TestHostUpdateUsesProxyWithoutCageProfile(t *testing.T) {
	var connects atomic.Int32
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.UserAgent(), "Cage") {
			t.Error("product identity in request")
		}
		if strings.HasSuffix(r.URL.Path, "/"+catalog.ManifestName) {
			io.WriteString(w, `{"tag_name":"v0.2.0"}`)
		} else {
			io.WriteString(w, `[{"tag_name":"v0.2.0-rc.1","prerelease":true}]`)
		}
	}))
	defer origin.Close()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "CONNECT" || (r.Host != "github.com:443" && r.Host != "api.github.com:443") {
			t.Errorf("unexpected proxy request: %s %s", r.Method, r.Host)
			http.Error(w, "bad target", 400)
			return
		}
		connects.Add(1)
		upstream, err := net.Dial("tcp", strings.TrimPrefix(origin.URL, "https://"))
		if err != nil {
			t.Error(err)
			return
		}
		defer upstream.Close()
		downstream, buffer, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer downstream.Close()
		buffer.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n")
		buffer.Flush()
		go io.Copy(upstream, buffer)
		io.Copy(downstream, upstream)
	}))
	defer proxy.Close()
	t.Setenv("HTTPS_PROXY", proxy.URL)
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")
	client := updateClient(filepath.Join(t.TempDir(), "not-configured.json"))
	defer client.CloseIdleConnections()
	tr := client.Transport.(*updateTransport).host.(*http.Transport)
	tr.TLSClientConfig = origin.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	tr.TLSClientConfig.ServerName = "example.com"
	got := checkAbout(context.Background(), client, version.Build{Version: "0.1.0", Commit: strings.Repeat("a", 40)})
	if connects.Load() == 0 || got.Release.Status != "available" || got.Release.Version != "0.2.0" {
		t.Fatalf("CONNECTs=%d result=%+v", connects.Load(), got)
	}
}

func TestUpdateTransportFallsBackOnlyOnConnectionFailure(t *testing.T) {
	for _, status := range []int{200, 403, 404, 429, 503} {
		fallbacks := 0
		tr := &updateTransport{host: responseClient("[]", status).Transport, hostTimeout: time.Second, openManaged: func(context.Context) (*http.Client, error) { fallbacks++; return responseClient("[]", 200), nil }}
		client := updateHTTPClient(tr)
		resp, err := client.Get(releasesURL)
		if err != nil || resp.StatusCode != status || fallbacks != 0 {
			t.Fatalf("status=%d fallback=%d error=%v", status, fallbacks, err)
		}
		resp.Body.Close()
		client.CloseIdleConnections()
	}
	var fallbacks atomic.Int32
	tr := &updateTransport{
		host: roundTrip(func(*http.Request) (*http.Response, error) { return nil, errors.New("host network unavailable") }), hostTimeout: time.Second,
		openManaged: func(ctx context.Context) (*http.Client, error) {
			fallbacks.Add(1)
			return aboutClient(t, func(r *http.Request) (int, any) {
				if strings.HasSuffix(r.URL.Path, "/"+catalog.ManifestName) {
					return 200, release{Tag: "v0.2.0"}
				}
				return 200, []release{{Tag: "v0.2.0"}}
			}), nil
		},
	}
	client := updateHTTPClient(tr)
	defer client.CloseIdleConnections()
	got := checkAbout(context.Background(), client, version.Build{Version: "0.1.0"})
	if fallbacks.Load() != 1 || got.Release.Status != "available" {
		t.Fatalf("fallbacks=%d result=%+v", fallbacks.Load(), got)
	}
}

func TestUpdateHostTimeoutAndCancellation(t *testing.T) {
	for _, cancelCaller := range []bool{false, true} {
		fallbacks := 0
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		tr := &updateTransport{hostTimeout: 10 * time.Millisecond, host: roundTrip(func(r *http.Request) (*http.Response, error) {
			if cancelCaller {
				cancel()
			}
			<-r.Context().Done()
			return nil, r.Context().Err()
		}), openManaged: func(ctx context.Context) (*http.Client, error) {
			fallbacks++
			if ctx.Err() != nil {
				t.Error("fallback inherited host attempt timeout")
			}
			return responseClient("[]", 200), nil
		}}
		req, _ := http.NewRequestWithContext(ctx, "GET", releasesURL, nil)
		resp, err := tr.RoundTrip(req)
		if cancelCaller {
			if !errors.Is(err, context.Canceled) || fallbacks != 0 {
				t.Fatalf("cancel: %d %v", fallbacks, err)
			}
		} else {
			if err != nil || fallbacks != 1 {
				t.Fatalf("timeout: %d %v", fallbacks, err)
			}
			resp.Body.Close()
		}
	}
}

func TestUpdateHostDeadlineStopsAfterHeaders(t *testing.T) {
	var transfer context.Context
	tr := &updateTransport{hostTimeout: 20 * time.Millisecond, host: roundTrip(func(r *http.Request) (*http.Response, error) {
		transfer = r.Context()
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("archive"))}, nil
	}), openManaged: func(context.Context) (*http.Client, error) {
		t.Fatal("healthy host must not use fallback")
		return nil, nil
	}}
	req, _ := http.NewRequest("GET", releasesURL, nil)
	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-transfer.Done():
		t.Fatal("host deadline cancelled body transfer")
	case <-time.After(60 * time.Millisecond):
	}
	if data, err := io.ReadAll(resp.Body); err != nil || string(data) != "archive" {
		t.Fatalf("%q %v", data, err)
	}
	resp.Body.Close()
	if transfer.Err() != context.Canceled {
		t.Fatal("closing response did not release request context")
	}
}

func TestLiveAboutWithStoppedCageProxy(t *testing.T) {
	if os.Getenv("CAGE_TEST_APP_UPDATE_LIVE") == "" {
		t.Skip("set CAGE_TEST_APP_UPDATE_LIVE=1 for host network verification")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	got := CheckAbout(ctx, filepath.Join(t.TempDir(), "not-configured.json"))
	if got.Release.Status == "failed" || got.Release.Version == "" {
		t.Fatalf("host-only check: %+v", got)
	}
	t.Logf("Host-only update check succeeded with no Cage profile: release=%s prerelease=%t", got.Release.Version, got.Release.Prerelease)
}

// With a 前置 on the environment's route the update goes through it first,
// then this computer's network, then the whole route (user, 2026-12-01).
func TestUpdateTriesRelayThenHostThenWholeRoute(t *testing.T) {
	type counts struct{ relay, host, managed int }
	ok := func(n *int) http.RoundTripper {
		return roundTrip(func(r *http.Request) (*http.Response, error) {
			*n++
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("[]")), Request: r}, nil
		})
	}
	down := func(n *int) http.RoundTripper {
		return roundTrip(func(*http.Request) (*http.Response, error) { *n++; return nil, errors.New("unreachable") })
	}
	for _, tc := range []struct {
		name        string
		relay, host bool // reachable
		noRelay     bool
		want        counts // after two requests
	}{
		{name: "relay works", relay: true, host: true, want: counts{relay: 2}},
		{name: "relay down", relay: false, host: true, want: counts{relay: 1, host: 2}},
		{name: "no relay", noRelay: true, host: true, want: counts{host: 2}},
		{name: "relay and host down", relay: false, host: false, want: counts{relay: 1, host: 2, managed: 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var c counts
			relay, host := down(&c.relay), down(&c.host)
			if tc.relay {
				relay = ok(&c.relay)
			}
			if tc.host {
				host = ok(&c.host)
			}
			tr := &updateTransport{host: host, hostTimeout: time.Second,
				openRelay: func(context.Context) (*http.Client, error) {
					if tc.noRelay {
						return nil, errNoRelay
					}
					return &http.Client{Transport: relay}, nil
				},
				openManaged: func(context.Context) (*http.Client, error) { return &http.Client{Transport: ok(&c.managed)}, nil },
			}
			client := updateHTTPClient(tr)
			for range 2 {
				resp, err := client.Get(releasesURL)
				if err != nil {
					t.Fatal(err)
				}
				resp.Body.Close()
			}
			if c != tc.want {
				t.Fatalf("routes used %+v, want %+v", c, tc.want)
			}
		})
	}
}

// closedBody says whether the answer it belongs to was closed.
type closedBody struct {
	io.Reader
	closed *bool
}

func (b closedBody) Close() error { *b.closed = true; return nil }

// The 前置's address is shared and can be limited or refused. Then this
// request and the later ones of the same update go over this computer's
// network. Every other answer, a 404 above all, stays the answer.
func TestUpdateLeavesARefusedRelay(t *testing.T) {
	for _, tc := range []struct {
		status  int
		refused bool
	}{{200, false}, {206, false}, {304, false}, {404, false}, {410, false}, {403, true}, {429, true}, {500, true}, {502, true}, {503, true}} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			relay, host, managed, closed := 0, 0, 0, false
			tr := &updateTransport{hostTimeout: time.Second,
				openRelay: func(context.Context) (*http.Client, error) {
					return &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
						relay++
						return &http.Response{StatusCode: tc.status, Body: closedBody{strings.NewReader("relay"), &closed}, Request: r}, nil
					})}, nil
				},
				host: roundTrip(func(r *http.Request) (*http.Response, error) {
					if host++; host == 1 && !closed {
						t.Error("the refused answer was still open when the next route started")
					}
					return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("host")), Request: r}, nil
				}),
				openManaged: func(context.Context) (*http.Client, error) {
					managed++
					return responseClient("managed", 200), nil
				},
			}
			client := updateHTTPClient(tr)
			for range 2 {
				resp, err := client.Get(releasesURL)
				if err != nil {
					t.Fatal(err)
				}
				status, from := tc.status, "relay"
				if tc.refused {
					status, from = 200, "host"
				}
				if body, _ := io.ReadAll(resp.Body); resp.StatusCode != status || string(body) != from {
					t.Fatalf("HTTP %d from %q", resp.StatusCode, body)
				}
				resp.Body.Close()
			}
			if want := map[bool][2]int{false: {2, 0}, true: {1, 2}}[tc.refused]; relay != want[0] || host != want[1] || managed != 0 {
				t.Fatalf("relay %d, host %d, managed %d requests", relay, host, managed)
			}
		})
	}
}

// This computer's network and the whole route keep their rules: an HTTP error
// is the answer, and only a failed connection starts the whole route.
func TestRefusedRelayKeepsTheOtherRoutesRules(t *testing.T) {
	refused := func(context.Context) (*http.Client, error) { return responseClient("", 429), nil }
	managed := 0
	open := func(context.Context) (*http.Client, error) { managed++; return responseClient("", 503), nil }
	get := func(host http.RoundTripper) int {
		t.Helper()
		resp, err := updateHTTPClient(&updateTransport{hostTimeout: time.Second, openRelay: refused, host: host, openManaged: open}).Get(releasesURL)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if status := get(responseClient("", 403).Transport); status != 403 || managed != 0 {
		t.Fatalf("host refused: HTTP %d, whole route opened %d times", status, managed)
	}
	down := roundTrip(func(*http.Request) (*http.Response, error) { return nil, errors.New("unreachable") })
	if status := get(down); status != 503 || managed != 1 {
		t.Fatalf("host down: HTTP %d, whole route opened %d times", status, managed)
	}
}

// Cancelled while the 前置 answers: no other route starts, and the answer is
// still closed.
func TestCancelledRequestStartsNoRouteAfterARefusedRelay(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	closed := false
	other := func(*http.Request) (*http.Response, error) {
		t.Error("another route was started")
		return nil, errors.New("unexpected")
	}
	tr := &updateTransport{hostTimeout: time.Second, host: roundTrip(other),
		openRelay: func(context.Context) (*http.Client, error) {
			return &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
				cancel()
				return &http.Response{StatusCode: 429, Body: closedBody{strings.NewReader(""), &closed}, Request: r}, nil
			})}, nil
		},
		openManaged: func(context.Context) (*http.Client, error) { _, err := other(nil); return nil, err },
	}
	req, _ := http.NewRequestWithContext(ctx, "GET", releasesURL, nil)
	if _, err := tr.RoundTrip(req); !errors.Is(err, context.Canceled) || !closed {
		t.Fatalf("err=%v, closed=%v", err, closed)
	}
}

// A download refused partway goes on over this computer's network from the
// bytes it has, also where the release's link redirects to its storage. A
// redirect away from the trusted hosts is still refused.
func TestRefusedRelayDownloadGoesOnWhereItStopped(t *testing.T) {
	a, content, digest, path := resumeFixture(t)
	const storage = "https://release-assets.githubusercontent.com/asset?sig=test"
	redirect := func(r *http.Request, to string) *http.Response {
		return &http.Response{StatusCode: 302, Header: http.Header{"Location": {to}}, Body: http.NoBody, Request: r}
	}
	relay := &rangeSource{content: content, limit: func(int) int { return 100 }}
	refusing, host := false, &rangeSource{content: content}
	var routes []string
	client := updateHTTPClient(&updateTransport{hostTimeout: time.Second,
		openRelay: func(context.Context) (*http.Client, error) {
			return &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
				routes = append(routes, "relay "+r.URL.Host)
				if r.URL.Host == "github.com" {
					return redirect(r, storage), nil
				}
				if refusing {
					return &http.Response{StatusCode: 403, Body: http.NoBody, Request: r}, nil
				}
				refusing = true
				return relay.RoundTrip(r)
			})}, nil
		},
		host: roundTrip(func(r *http.Request) (*http.Response, error) {
			routes = append(routes, "host "+r.URL.Host)
			if r.URL.String() != storage {
				t.Errorf("the host was asked for %s", r.URL.Host)
			}
			return host.RoundTrip(r)
		}),
		openManaged: func(context.Context) (*http.Client, error) { return nil, errors.New("not needed") },
	})
	if err := download(context.Background(), client, a, digest, path, func(int64) {}, func() {}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != content {
		t.Fatal("the archive differs")
	}
	if got := strings.Join(host.requests, ","); got != "bytes=100-" {
		t.Fatalf("the host was asked for %q", got)
	}
	want := "relay github.com,relay release-assets.githubusercontent.com,relay github.com,relay release-assets.githubusercontent.com,host release-assets.githubusercontent.com"
	if got := strings.Join(routes, ","); got != want {
		t.Fatalf("routes %s", got)
	}

	client = updateHTTPClient(&updateTransport{hostTimeout: time.Second,
		openRelay: func(context.Context) (*http.Client, error) { return responseClient("", 503), nil },
		host: roundTrip(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host != "github.com" {
				t.Errorf("followed a redirect to %s", r.URL.Host)
			}
			return redirect(r, "https://example.com/asset"), nil
		}),
		openManaged: func(context.Context) (*http.Client, error) { return nil, errors.New("not needed") },
	})
	if resp, err := request(context.Background(), client, a.URL); err == nil {
		resp.Body.Close()
		t.Fatal("followed a redirect away from the trusted hosts")
	}
}
