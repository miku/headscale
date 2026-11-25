package command

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	gotypes "go/types"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	clientv0 "github.com/juanfont/headscale/gen/client/headscale/v0"
	"github.com/juanfont/headscale/hscontrol/types"
	"github.com/stretchr/testify/require"
	"tailscale.com/net/memnet"
)

// versioned is h, but a success that h gives GET /version is the 200 and
// the body of that operation, with h's headers: a fake that only sets the
// version headers passes the probe of a first write, and one that fails
// the probe still does.
func versioned(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/api/headscale/v0/version") {
			h(w, r)

			return
		}

		rec := httptest.NewRecorder()
		h(rec, r)

		maps.Copy(w.Header(), rec.Header())

		code, body := rec.Code, rec.Body.Bytes()
		if code/100 == 2 {
			w.Header().Set("Content-Type", "application/json")

			code, body = http.StatusOK, []byte(
				versionJSON(rec.Header().Get("Headscale-Version")),
			)
		}

		w.WriteHeader(code)
		_, _ = w.Write(body)
	}
}

// rowOf is the object members with every member that T requires and
// members leaves out at a zero value, as a server sends a row.
func rowOf[T any](
	members string,
) string {
	return rowOfType(reflect.TypeFor[T](), members)
}

func rowOfType(t reflect.Type, members string) string {
	var m any

	err := json.Unmarshal([]byte(members), &m)
	if err != nil {
		panic(err)
	}

	b, err := json.Marshal(merged(goodOf(t), m))
	if err != nil {
		panic(err)
	}

	return string(b)
}

// goodOf is an answer of type t with every member it requires at every
// depth, as a server sends it; a list or a map holds one item, a member
// that may be null is not.
func goodOf(t reflect.Type) any {
	if t.Kind() == reflect.Pointer ||
		t.Kind() == reflect.Map && t.Key().Kind() == reflect.Bool &&
			strings.HasPrefix(t.Name(), "Nullable[") {
		t = t.Elem()
	}

	switch {
	case t == reflect.TypeFor[time.Time]():
		return "2026-01-01T00:00:00Z"
	case t.Kind() == reflect.Struct:
		obj := map[string]any{}

		for f := range t.Fields() {
			name, opts, _ := strings.Cut(f.Tag.Get("json"), ",")
			if name != "" && name != "-" && f.IsExported() &&
				!strings.Contains(opts, "omitempty") {
				obj[name] = goodOf(f.Type)
			}
		}

		return obj
	case t.Kind() == reflect.Slice:
		return []any{goodOf(t.Elem())}
	case t.Kind() == reflect.Map:
		return map[string]any{"k": goodOf(t.Elem())}
	case t.Kind() == reflect.String:
		return "x"
	case t.Kind() == reflect.Bool:
		return false
	case t.Kind() == reflect.Interface:
		return "x"
	}

	return 0
}

// merged is good with the members of over put in, object by object.
func merged(good, over any) any {
	g, gok := good.(map[string]any)
	o, ook := over.(map[string]any)

	if !gok || !ook {
		return over
	}

	for k, v := range o {
		g[k] = merged(g[k], v)
	}

	return g
}

// versionJSON is the body of GET /version of a server of version.
func versionJSON(version string) string {
	return `{"version": "` + version + `", "commit": "", "buildTime": "", "dirty": false, "go": {"version": "go", "os": "linux", "arch": "amd64"}}`
}

// server answers every request with the given version headers and status.
func server(t *testing.T, version, commit string, status int) string {
	t.Helper()

	s := httptest.NewServer(versioned(func(w http.ResponseWriter, _ *http.Request) {
		if version != "" {
			w.Header().Set("Headscale-Version", version)
		}

		if commit != "" {
			w.Header().Set("Headscale-Commit", commit)
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write(
			[]byte(
				`{"healthy": true, "databaseConnectivity": true, "warnings": [], "new": 1}`,
			),
		)
	}))
	t.Cleanup(s.Close)

	return s.URL
}

// probeTransport answers every request at once and notes each request and
// the close of each answer.
type probeTransport struct{ events []string }

type noted struct {
	io.Reader

	close func()
}

func (n noted) Close() error { n.close(); return nil }

func (p *probeTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	p.events = append(p.events, r.Method)
	body := noted{
		Reader: strings.NewReader(versionJSON("0.30.1")),
		close:  func() { p.events = append(p.events, "close "+r.Method) },
	}

	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Headscale-Version": {"0.30.1"}},
		Body:       body,
		Request:    r,
	}, nil
}

// TestFirstWriteClosesTheProbe: the answer of GET /version is closed before
// the write goes out, which then has the connection.
func TestFirstWriteClosesTheProbe(t *testing.T) {
	t.Parallel()

	p := &probeTransport{}
	c := &http.Client{
		Transport: &versionCheck{
			next:   p,
			own:    &types.VersionInfo{Version: "0.30.1"},
			server: "http://hs.example.com",
			warn:   io.Discard,
		},
	}

	req, err := http.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		"http://hs.example.com/x",
		nil,
	)
	require.NoError(t, err)

	resp, err := c.Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(
		t,
		[]string{
			http.MethodGet,
			"close " + http.MethodGet,
			http.MethodPost,
			"close " + http.MethodPost,
		},
		p.events,
	)
}

// TestAnswerFieldNames: an answer is read by the exact member names, also
// inside a nullable object; one that differs in case only is no field.
func TestAnswerFieldNames(t *testing.T) {
	t.Parallel()

	s := httptest.NewServer(versioned(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(
			w,
			rowOf[clientv0.Me](
				`{"credential":{"id":"7","Id":"8","kind":"api_key"},"principal":{"kind":"user","Kind":"node"}}`,
			),
		)
	}))
	t.Cleanup(s.Close)

	c, err := clientv0.NewClient(s.URL)
	require.NoError(t, err)

	me, err := (&API{c: c}).Me(t.Context())
	require.NoError(t, err)

	cred, err := me.Credential.Get()
	require.NoError(t, err)
	require.Equal(
		t,
		[]string{"7", "user"},
		[]string{cred.Id, string(me.Principal.Kind)},
	)
}

// TestPageFieldNames: a row of a walk is read by the exact member names.
func TestPageFieldNames(t *testing.T) {
	t.Parallel()

	s := httptest.NewServer(versioned(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(
			w,
			`{"users":[`+rowOf[clientv0.User](
				`{"id":"1","name":"alpha","Name":"beta","ID":"2"}`,
			)+`]}`,
		)
	}))
	t.Cleanup(s.Close)

	c, err := clientv0.NewClient(s.URL)
	require.NoError(t, err)

	users, err := (&API{c: c, pageSize: 1}).ListUsers(t.Context())
	require.NoError(t, err)
	require.Len(t, users, 1)
	require.Equal(t, []string{"1", "alpha"}, []string{users[0].Id, users[0].Name})
}

func TestVersionCheck(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name                string
		own, ownCommit      string
		server, commit      string
		status              int
		wantErr, wantStderr string
	}{
		{name: "same release", own: "0.30.1", server: "0.30.1", status: 200},
		{name: "another patch release", own: "0.30.1", server: "v0.30.4", status: 200},
		{
			name: "another minor release", own: "0.31.2", ownCommit: "3f2a9c1d", server: "0.30.4", commit: "a491228", status: 200,
			wantErr: "this headscale is 0.31.2 (3f2a9c1), the server is 0.30.4 (a491228).\n" +
				"The CLI and the server must have the same major and minor version.\n" +
				"If you just upgraded, restart the server.",
		},
		{
			name: "another major release, no commits", own: "1.0.0", server: "0.30.4", status: 200,
			wantErr: "this headscale is 1.0.0, the server is 0.30.4.\n" +
				"The CLI and the server must have the same major and minor version.\n" +
				"If you just upgraded, restart the server.",
		},
		{
			name: "builds that are not releases warn on other commits", own: "dev", ownCommit: "3f2a9c1", server: "dev", commit: "a491228", status: 200,
			wantStderr: "warning: this headscale is dev (3f2a9c1), the server is dev (a491228).\n",
		},
		{name: "a release and a dev build are not stopped", own: "0.30.1", ownCommit: "unknown", server: "v0.29.1-0.20261119195522-9eefa579283e", status: 200},
		{name: "dev builds with no commit say nothing", own: "dev", ownCommit: "unknown", server: "dev", status: 200},
		{
			name: "a server with no v0", own: "0.30.1", status: 404,
			wantErr: "the server at hs.example.com is too old for this CLI.\nIt has no /api/headscale/v0.",
		},
		{
			name: "an answer that is not from headscale", own: "0.30.1", status: 502,
			wantErr: "the server at hs.example.com answered 502 Bad Gateway without Headscale-Version.\nIs it headscale?",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var stderr bytes.Buffer

			check := &versionCheck{
				next:   http.DefaultTransport,
				own:    &types.VersionInfo{Version: tt.own, Commit: tt.ownCommit},
				target: "hs.example.com",
				warn:   &stderr,
			}

			c, err := clientv0.NewClient(
				server(t, tt.server, tt.commit, tt.status),
				clientv0.WithHTTPClient(&http.Client{Transport: check}),
			)
			require.NoError(t, err)

			a := &API{c: c, target: "hs.example.com"}

			// Twice: a warning is printed once per run.
			for range 2 {
				h, err := a.Health(context.Background())
				if tt.wantErr != "" {
					require.EqualError(t, err, tt.wantErr)

					continue
				}

				require.NoError(t, err)
				require.True(t, h.Healthy)
				// A field this build does not know survives for -o json.
				raw, ok := a.answerOf(h)
				require.True(t, ok)
				require.Contains(t, string(raw), `"new": 1`)
			}

			require.Equal(t, tt.wantStderr, stderr.String())
		})
	}
}

// TestEmptyAnswer: an answer with no body is NoOutput, as a 204 is, and
// no answer of v0 for a call that reads an object: a create through a
// proxy that answers 204 made its credential, and its secret is lost.
func TestEmptyAnswer(t *testing.T) {
	t.Parallel()

	s := httptest.NewServer(versioned(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Headscale-Version", "dev")
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(s.Close)

	check := &versionCheck{
		next:   http.DefaultTransport,
		own:    &types.VersionInfo{Version: "dev"},
		server: s.URL,
		warn:   io.Discard,
	}
	c, err := clientv0.NewClient(
		s.URL,
		clientv0.WithHTTPClient(&http.Client{Transport: check}),
	)
	require.NoError(t, err)

	a := &API{c: c, target: "hs.example.com"}

	_, err = callOf[NoOutput, anySuccess](
		a,
		func(c *clientv0.Client) (*http.Response, error) { return c.GetMe(t.Context()) },
	)
	require.NoError(t, err)

	_, err = a.Me(t.Context())
	require.EqualError(
		t,
		err,
		"the server at hs.example.com sent an answer this CLI cannot read: it is 204 No Content, not the 200 OK this operation answers.",
	)
}

// TestFaultAfterWrite: a 5xx that answers a write may come after the
// change, so a Secret command says where to find the credential; one that
// answers a read changed nothing.
func TestFaultAfterWrite(t *testing.T) {
	t.Parallel()

	s := httptest.NewServer(versioned(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Headscale-Version", "dev")

		// GET /version before the write must succeed, or nothing is sent.
		if r.URL.Path == "/api/headscale/v0/version" {
			return
		}

		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"code": "internal", "status": 500, "title": "x"}`))
	}))
	t.Cleanup(s.Close)

	check := &versionCheck{
		next:   http.DefaultTransport,
		own:    &types.VersionInfo{Version: "dev"},
		server: s.URL,
		warn:   io.Discard,
	}
	c, err := clientv0.NewClient(
		s.URL,
		clientv0.WithHTTPClient(&http.Client{Transport: check}),
	)
	require.NoError(t, err)

	a := &API{c: c, target: "hs.example.com"}

	var fault *faultAfterWriteError

	_, err = a.CreateUser(t.Context(), clientv0.CreateUserBody{Name: "x"})
	require.ErrorAs(t, err, &fault)

	var p *ProblemError
	require.ErrorAs(t, err, &p, "the problem is said as before")

	_, err = a.Me(t.Context())
	require.Error(t, err)
	require.NotErrorAs(t, err, &fault)
}

// TestConnectError: the message says what was wrong, and names the host
// as the operator knows it.
func TestConnectError(t *testing.T) {
	t.Parallel()

	remote := func(t *testing.T, url string) error {
		t.Helper()

		a, err := connect(
			&types.Config{CLI: types.CLIConfig{Address: url, APIKey: "key"}},
			Env{Stderr: io.Discard, Version: types.GetVersionInfo()},
		)
		require.NoError(t, err)

		_, err = a.Health(t.Context())

		return err
	}

	t.Run("a socket the user may not open fails at once", func(t *testing.T) {
		t.Parallel()

		// A short path: a socket path has a small limit.
		//nolint:usetesting // t.TempDir is longer than a socket path may be
		dir, err := os.MkdirTemp("", "hs")
		require.NoError(t, err)
		t.Cleanup(func() { os.RemoveAll(dir) })

		path := filepath.Join(dir, "headscale.sock")
		l, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", path)
		require.NoError(t, err)
		t.Cleanup(func() { l.Close() })
		require.NoError(t, os.Chmod(path, 0))

		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()

		conn, err := (&socket{path: path}).dial(ctx)
		if err == nil {
			conn.Close()
			t.Skip("this process may open a socket of mode 0, as root may")
		}

		require.NoError(t, ctx.Err(), "retried until the time was up")
		require.EqualError(
			t,
			&connectError{target: path, err: err},
			"cannot connect to "+path+": permission denied.\nRun it as a user that may open the socket, or use HEADSCALE_CLI_ADDRESS.",
		)
	})

	t.Run("a socket that is not there names the cause", func(t *testing.T) {
		t.Parallel()

		a, err := connect(
			&types.Config{UnixSocket: "/nonexistent/headscale.sock"},
			Env{Stderr: io.Discard, Version: types.GetVersionInfo()},
		)
		require.NoError(t, err)

		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()

		_, err = a.Health(ctx)
		require.EqualError(
			t,
			err,
			"cannot connect to /nonexistent/headscale.sock: no such file or directory\n"+
				"Is headscale running? To use another server:\n  --config <file>, HEADSCALE_UNIX_SOCKET, or HEADSCALE_CLI_ADDRESS",
		)
	})

	t.Run("a certificate that is not trusted is no stopped server", func(t *testing.T) {
		t.Parallel()

		s := httptest.NewTLSServer(http.NotFoundHandler())
		t.Cleanup(s.Close)

		err := remote(t, s.URL)
		require.ErrorContains(
			t,
			err,
			"cannot connect to "+strings.TrimPrefix(
				s.URL,
				"https://",
			)+": tls: failed to verify certificate",
		)
		require.NotContains(t, err.Error(), "Is headscale running?")
	})

	t.Run("the host has no scheme", func(t *testing.T) {
		t.Parallel()

		s := httptest.NewServer(http.NotFoundHandler())
		t.Cleanup(s.Close)

		require.EqualError(
			t,
			remote(t, s.URL),
			"the server at "+strings.TrimPrefix(
				s.URL,
				"http://",
			)+" is too old for this CLI.\nIt has no /api/headscale/v0.",
		)
	})
}

// TestFirstWrite: a write that comes first asks GET /version before it, and
// does not reach a server of another version.
func TestFirstWrite(t *testing.T) {
	t.Parallel()

	run := func(t *testing.T, version string, methods ...string) ([]string, error) {
		t.Helper()

		var (
			mu   sync.Mutex
			seen []string
		)

		s := httptest.NewServer(versioned(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()

			seen = append(seen, r.Method+" "+r.URL.Path)
			mu.Unlock()
			w.Header().Set("Headscale-Version", version)
		}))
		t.Cleanup(s.Close)

		c := &http.Client{
			Transport: &versionCheck{
				next:   http.DefaultTransport,
				own:    &types.VersionInfo{Version: "0.30.1"},
				server: s.URL,
				warn:   io.Discard,
			},
		}

		var err error

		for _, m := range methods {
			req, rerr := http.NewRequestWithContext(t.Context(), m, s.URL+"/x", nil)
			require.NoError(t, rerr)

			var resp *http.Response

			resp, err = c.Do(req)
			if err != nil {
				break
			}

			resp.Body.Close()
		}

		mu.Lock()
		defer mu.Unlock()

		return seen, err
	}

	seen, err := run(t, "0.30.2", http.MethodPost, http.MethodPost)
	require.NoError(t, err)
	require.Equal(
		t,
		[]string{"GET /api/headscale/v0/version", "POST /x", "POST /x"},
		seen,
	)

	seen, err = run(t, "0.30.2", http.MethodGet, http.MethodDelete)
	require.NoError(t, err)
	require.Equal(t, []string{"GET /x", "DELETE /x"}, seen)

	seen, err = run(t, "0.29.0", http.MethodPost)
	require.ErrorContains(t, err, "this headscale is 0.30.1, the server is 0.29.0.")
	require.Equal(t, []string{"GET /api/headscale/v0/version"}, seen)
}

// TestMount: a server under a path of a proxy is asked GET /version under
// that path too, with or without a closing slash.
func TestMount(t *testing.T) {
	t.Parallel()

	for _, mount := range []string{"/mounted", "/mounted/"} {
		var (
			mu   sync.Mutex
			seen []string
		)

		s := httptest.NewServer(versioned(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()

			seen = append(seen, r.Method+" "+r.URL.Path)
			mu.Unlock()
			w.Header().Set("Headscale-Version", "dev")
			w.WriteHeader(http.StatusNoContent)
		}))
		t.Cleanup(s.Close)

		a, err := connect(
			&types.Config{
				CLI: types.CLIConfig{
					Address: s.URL + mount,
					APIKey:  "key",
					Timeout: time.Minute,
				},
			},
			Env{Stderr: io.Discard, Version: types.GetVersionInfo()},
		)
		require.NoError(t, err)

		_, err = a.send(
			documented[anySuccess](),
			func(c *clientv0.Client) (*http.Response, error) {
				req, err := http.NewRequestWithContext(
					t.Context(),
					http.MethodPost,
					s.URL+"/mounted/x",
					nil,
				)
				if err != nil {
					return nil, err
				}

				return c.Client.Do(req)
			},
		)
		require.NoError(t, err)

		mu.Lock()
		require.Equal(
			t,
			[]string{"GET /mounted/api/headscale/v0/version", "POST /mounted/x"},
			seen,
			mount,
		)
		mu.Unlock()
	}
}

// TestProbeCredential: GET /version before a first write carries the
// write's credential, for a proxy that guards every path.
func TestProbeCredential(t *testing.T) {
	t.Parallel()

	var (
		mu   sync.Mutex
		auth []string
	)

	s := httptest.NewServer(versioned(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()

		auth = append(auth, r.Method+" "+r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Headscale-Version", "dev")
	}))
	t.Cleanup(s.Close)

	c := &http.Client{
		Transport: &versionCheck{
			next:   http.DefaultTransport,
			own:    &types.VersionInfo{Version: "dev"},
			server: s.URL,
			warn:   io.Discard,
		},
	}

	req, err := http.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		s.URL+"/x",
		nil,
	)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer key")

	resp, err := c.Do(req)
	require.NoError(t, err)
	resp.Body.Close()

	mu.Lock()
	defer mu.Unlock()

	require.Equal(t, []string{"GET Bearer key", "POST Bearer key"}, auth)
}

// TestProbeRefused: an error answer to GET /version, though it carries
// the CLI's own version, sends no write; the error is that answer's
// problem, and the next write asks again.
func TestProbeRefused(t *testing.T) {
	t.Parallel()

	for _, status := range []int{http.StatusServiceUnavailable, http.StatusInternalServerError, http.StatusNotFound, http.StatusUnauthorized} {
		var (
			mu   sync.Mutex
			seen []string
		)

		s := httptest.NewServer(versioned(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()

			seen = append(seen, r.Method+" "+r.URL.Path)
			mu.Unlock()
			w.Header().Set("Headscale-Version", "dev")
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(status)
			_, _ = w.Write(
				[]byte(
					`{"code":"unavailable","title":"x","status":` + strconv.Itoa(
						status,
					) + `}`,
				),
			)
		}))
		t.Cleanup(s.Close)

		a, err := connect(
			&types.Config{
				CLI: types.CLIConfig{
					Address: s.URL,
					APIKey:  "key",
					Timeout: time.Minute,
				},
			},
			Env{Stderr: io.Discard, Version: types.GetVersionInfo()},
		)
		require.NoError(t, err)

		for range 2 {
			_, err = a.send(
				documented[anySuccess](),
				func(c *clientv0.Client) (*http.Response, error) {
					req, err := http.NewRequestWithContext(
						t.Context(),
						http.MethodPost,
						s.URL+"/x",
						nil,
					)
					if err != nil {
						return nil, err
					}

					return c.Client.Do(req)
				},
			)
			_, problem := errors.AsType[*ProblemError](err)
			require.True(t, problem, "%d: %v", status, err)
		}

		mu.Lock()
		require.Equal(
			t,
			[]string{"GET /api/headscale/v0/version", "GET /api/headscale/v0/version"},
			seen,
			status,
		)
		mu.Unlock()
	}
}

// TestProbeNotTheVersion: a success to GET /version that is not that
// operation's answer, though it carries the CLI's own version, sends no
// write.
func TestProbeNotTheVersion(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct{ name, body, want string }{
		{name: "a page of HTML", body: "<html>sign in</html>", want: "it is not JSON."},
		{name: "another object", body: `{"healthy": true}`, want: "it has no buildTime."},
		{name: "a version whose go is empty", body: `{"version": "v", "commit": "", "buildTime": "", "dirty": false, "go": {}}`, want: "it has no go.arch."},
	} {
		var (
			mu   sync.Mutex
			seen []string
		)

		s := httptest.NewServer(
			http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()

				seen = append(seen, r.Method+" "+r.URL.Path)
				mu.Unlock()
				w.Header().Set("Headscale-Version", types.GetVersionInfo().Version)
				_, _ = w.Write([]byte(tt.body))
			}),
		)
		t.Cleanup(s.Close)

		a, err := connect(
			&types.Config{
				CLI: types.CLIConfig{
					Address: s.URL,
					APIKey:  "key",
					Timeout: time.Minute,
				},
			},
			Env{Stderr: io.Discard, Version: types.GetVersionInfo()},
		)
		require.NoError(t, err)

		_, err = a.send(
			documented[anySuccess](),
			func(c *clientv0.Client) (*http.Response, error) {
				req, err := http.NewRequestWithContext(
					t.Context(),
					http.MethodPost,
					s.URL+"/x",
					nil,
				)
				if err != nil {
					return nil, err
				}

				return c.Client.Do(req)
			},
		)
		require.ErrorContains(
			t,
			err,
			"the server at "+strings.TrimPrefix(
				s.URL,
				"http://",
			)+" sent an answer this CLI cannot read: "+tt.want,
			tt.name,
		)

		mu.Lock()
		require.Equal(t, []string{"GET /api/headscale/v0/version"}, seen, tt.name)
		mu.Unlock()
	}
}

// anySuccess is the generated answer of an operation that names 200, 201
// and 204 for success, for a case that tests something other than the
// status.
type anySuccess struct {
	JSON200, JSON201 *struct{}
	Headers204       *struct{}
}

// shaped is an object of the API as the client has it: a member the
// document requires, and one it does not.
type shaped struct {
	ID   string  `json:"id"`
	Note *string `json:"note,omitempty"`
}

// TestShape: a success is taken only in the shape the operation's document
// gives: no body for NoOutput, and for any other type a JSON object with
// every member the type requires. A member this build does not know is
// kept.
func TestShape(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name   string
		method string
		none   bool
		dryRun bool
		status int
		body   string
		want   string
		// notWant is a text the refusal must not hold.
		notWant string
	}{
		{name: "an object with every member", status: 200, body: `{"id": "1"}`},
		{name: "a member this build does not know", status: 200, body: `{"id": "1", "new": 1}`},
		{name: "a member this build does not know, beyond float64", status: 200, body: `{"id": "1", "new": 1e309, "deep": [{"n": -1E+400}]}`},
		{name: "a 204 for an object", status: 204, want: "it has no body."},
		{name: "null", status: 200, body: "null", want: "it is not an object."},
		{name: "another object", status: 200, body: `{"healthy": true}`, want: "it has no id."},
		{name: "a problem in a 200", status: 200, body: `{"status": 403, "title": "Access denied"}`, want: "it has no id."},
		{name: "a 204 for no output", none: true, status: 204},
		{name: "a body for no output", none: true, status: 201, body: `{"id": "1"}`, want: "it is not the 204 No Content this operation answers."},
		{name: "a write answered null", method: http.MethodPost, status: 201, body: "null", want: "it is not an object.\nThe change may have been made"},
		// What the type refuses is refused while the request is at hand, so
		// a write keeps the lines of a change that may have been made.
		{name: "a write answered with a member of another type", method: http.MethodPost, status: 201, body: `{"id": 3}`, want: "\nThe change may have been made"},
		{name: "a write answered with a required member null", method: http.MethodPost, status: 201, body: `{"id": null}`, want: "its id is null.\nThe change may have been made"},
		{name: "a member that may be left out, null", status: 200, body: `{"id": "1", "note": null}`},
		{name: "a dry run answered with a member of another type", method: http.MethodPost, dryRun: true, status: 200, body: `{"id": 3}`, notWant: "The change may have been made"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			s := httptest.NewServer(
				versioned(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Headscale-Version", "dev")
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(tt.status)
					_, _ = w.Write([]byte(tt.body))
				}),
			)
			t.Cleanup(s.Close)

			a, err := connect(
				&types.Config{
					CLI: types.CLIConfig{
						Address: s.URL,
						APIKey:  "key",
						Timeout: time.Minute,
					},
				},
				Env{Stderr: io.Discard, Version: types.GetVersionInfo()},
			)
			require.NoError(t, err)

			send := func(*clientv0.Client) (*http.Response, error) {
				method := tt.method
				if method == "" {
					method = http.MethodGet
				}

				url := s.URL + "/x"
				if tt.dryRun {
					url += "?dryRun=true"
				}

				req, err := http.NewRequestWithContext(t.Context(), method, url, nil)
				if err != nil {
					return nil, err
				}

				return a.c.Client.Do(req)
			}

			if tt.none {
				_, err = callOf[NoOutput, anySuccess](a, send)
			} else {
				_, err = callOf[shaped, anySuccess](a, send)
			}

			if tt.notWant != "" {
				require.ErrorContains(t, err, "sent an answer this CLI cannot read: ")
				require.NotContains(t, err.Error(), tt.notWant)

				return
			}

			if tt.want == "" {
				require.NoError(t, err)

				return
			}

			require.ErrorContains(t, err, "sent an answer this CLI cannot read: ")
			require.ErrorContains(t, err, tt.want)
		})
	}
}

// noContent is the generated answer of an operation that names only 204.
type noContent struct{ Headers204 *struct{} }

// TestStatus: a success is taken only with a status that the document of
// the operation names, whatever its body; the refusal names both, and a
// write gets the lines of a change that may have been made.
func TestStatus(t *testing.T) {
	t.Parallel()

	const (
		healthy = `{"healthy": true, "databaseConnectivity": true, "warnings": []}`
		written = "\nThe change may have been made: look before you run the command again."
	)

	health := func(a *API) error { _, err := a.Health(t.Context()); return err }
	me := func(a *API) error { _, err := a.Me(t.Context()); return err }
	remove := func(a *API) error {
		_, err := callOf[NoOutput, noContent](
			a,
			func(c *clientv0.Client) (*http.Response, error) {
				req, err := http.NewRequestWithContext(
					t.Context(),
					http.MethodDelete,
					c.Server+"x",
					nil,
				)
				if err != nil {
					return nil, err
				}

				return c.Client.Do(req)
			},
		)

		return err
	}

	deleteNode := func(a *API) error { return a.DeleteNode(t.Context(), "3") }
	getNode := func(a *API) error { _, err := a.GetNode(t.Context(), "3"); return err }
	debugNode := func(a *API) error { return a.CreateDebugNode(t.Context(), "hskey-authreq-x", "fake", nil) }
	getPolicy := func(a *API) error { _, err := a.GetPolicy(t.Context()); return err }
	setPolicy := func(dryRun bool) func(a *API) error {
		return func(a *API) error { _, err := a.SetPolicy(t.Context(), []byte("{}"), dryRun); return err }
	}
	reloadPolicy := func(a *API) error { _, err := a.ReloadPolicy(t.Context()); return err }

	const policy = `{"policy": "{}", "mode": "database", "path": "", "updated": null}`

	for _, tt := range []struct {
		name   string
		call   func(*API) error
		status int
		body   string
		want   string
	}{
		{name: "GET /health, 200", call: health, status: 200, body: healthy},
		{name: "GET /health, 201", call: health, status: 201, body: healthy, want: "it is 201 Created, not the 200 OK this operation answers."},
		{name: "GET /health, 206", call: health, status: 206, body: healthy, want: "it is 206 Partial Content, not the 200 OK this operation answers."},
		{name: "GET /health, warnings null", call: health, status: 200, body: `{"healthy": true, "databaseConnectivity": true, "warnings": null}`, want: "its warnings is null."},
		// An item of a list of a declared type is held to that type.
		{name: "GET /me, a scope null", call: me, status: 200, body: rowOf[clientv0.Me](`{"authorization": {"scopes": ["users", null]}}`), want: "its authorization.scopes[1] is null."},
		{name: "GET /me, a scope of another kind", call: me, status: 200, body: rowOf[clientv0.Me](`{"authorization": {"scopes": [5]}}`), want: "json: cannot unmarshal number into Me.authorization.scopes.0 of type string."},
		// The details of a warning are free members: null is a value there.
		{name: "GET /health, a warning whose details hold a null", call: health, status: 200, body: `{"healthy": true, "databaseConnectivity": true, "warnings": [{"code": "c", "message": "m", "details": {"reason": null, "deep": {"x": null}}}]}`},
		{name: "GET /health, a warning whose details hold a big number", call: health, status: 200, body: `{"healthy": true, "databaseConnectivity": true, "warnings": [{"code": "c", "message": "m", "details": {"n": 1e400}}]}`},
		{name: "a delete, 204", call: remove, status: 204},
		{name: "a delete, 200", call: remove, status: 200, body: `{}`, want: "it is 200 OK, not the 204 No Content this operation answers." + written},
		{name: "a delete, 202", call: remove, status: 202, body: `{}`, want: "it is 202 Accepted, not the 204 No Content this operation answers." + written},
		{name: "a delete, 206 that is not JSON", call: remove, status: 206, body: "<html>", want: "it is 206 Partial Content, not the 204 No Content this operation answers." + written},
		{name: "DELETE /nodes/3, 204", call: deleteNode, status: 204},
		// The values of attributes are strings (map[string]string): a null
		// is not one, though the typed decode would read it as "".
		{name: "GET /nodes/3, an attribute null", call: getNode, status: 200, body: rowOf[clientv0.Node](`{"id": "3", "attributes": {"rack": null}}`), want: `its attributes["rack"] is null.`},
		{name: "GET /nodes/3, an attribute of another kind", call: getNode, status: 200, body: rowOf[clientv0.Node](`{"id": "3", "attributes": {"rack": 5}}`), want: "json: cannot unmarshal number into Go struct field Node.attributes.rack of type string."},
		{name: "GET /nodes/3, an attribute", call: getNode, status: 200, body: rowOf[clientv0.Node](`{"id": "3", "attributes": {"rack": "top"}}`)},
		{name: "POST /debug/nodes, 201 with no auth request", call: debugNode, status: 201, body: `{}`, want: "it has no destination." + written},
		{name: "POST /debug/nodes, an empty 204", call: debugNode, status: 204, want: "it is 204 No Content, not the 201 Created this operation answers." + written},
		{name: "DELETE /nodes/3, 200", call: deleteNode, status: 200, body: `{"id": "3"}`, want: "it is 200 OK, not the 204 No Content this operation answers." + written},
		{name: "DELETE /nodes/3, 201", call: deleteNode, status: 201, body: `{"id": "3"}`, want: "it is 201 Created, not the 204 No Content this operation answers." + written},
		{name: "DELETE /nodes/3, 202", call: deleteNode, status: 202, body: `{"id": "3"}`, want: "it is 202 Accepted, not the 204 No Content this operation answers." + written},
		{name: "DELETE /nodes/3, 206", call: deleteNode, status: 206, body: `{"id": "3"}`, want: "it is 206 Partial Content, not the 204 No Content this operation answers." + written},
		{name: "GET /policy, 200", call: getPolicy, status: 200, body: policy},
		{name: "GET /policy, 206", call: getPolicy, status: 206, body: policy, want: "it is 206 Partial Content, not the 200 OK this operation answers."},
		{name: "PUT /policy, 200", call: setPolicy(false), status: 200, body: policy},
		{name: "PUT /policy, 201", call: setPolicy(false), status: 201, body: policy, want: "it is 201 Created, not the 200 OK this operation answers." + written},
		{name: "PUT /policy, a null policy", call: setPolicy(false), status: 200, body: `{"policy": null, "mode": "database", "path": "", "updated": null}`, want: "its policy is null." + written},
		{name: "PUT /policy?dryRun=true, 204", call: setPolicy(true), status: 204, want: "it is 204 No Content, not the 200 OK this operation answers."},
		{name: "POST /policy/reload, 202", call: reloadPolicy, status: 202, body: policy, want: "it is 202 Accepted, not the 200 OK this operation answers." + written},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			s := httptest.NewServer(
				versioned(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Headscale-Version", "dev")
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(tt.status)
					_, _ = w.Write([]byte(tt.body))
				}),
			)
			t.Cleanup(s.Close)

			a, err := connect(
				&types.Config{
					CLI: types.CLIConfig{
						Address: s.URL,
						APIKey:  "key",
						Timeout: time.Minute,
					},
				},
				Env{Stderr: io.Discard, Version: types.GetVersionInfo()},
			)
			require.NoError(t, err)

			err = tt.call(a)
			if tt.want == "" {
				require.NoError(t, err)

				return
			}

			require.EqualError(
				t,
				err,
				"the server at "+strings.TrimPrefix(
					s.URL,
					"http://",
				)+" sent an answer this CLI cannot read: "+tt.want,
			)
		})
	}
}

// TestAnswerShapes: for every answer of success of every operation of the
// generated client, a good answer passes the rule and decodes; each member
// the type requires, at any depth, is refused when it is missing and,
// unless its type lets it be null, when it is null, with its path in the
// sentence. Each item of a list and value of a map whose element type is
// declared (a subtest names it with that type) is refused when null,
// unless the type lets it be, and when of the wrong kind. Each place the
// type leaves open (an any, the values of a map of any) takes null, a
// nested null, a number no float64 holds and an object.
func TestAnswerShapes(t *testing.T) {
	t.Parallel()

	answers, opens, items := 0, 0, 0

	for m := range reflect.TypeFor[clientv0.ClientWithResponsesInterface]().Methods() {
		for f := range m.Type.Out(0).Elem().Fields() {
			if !strings.HasPrefix(f.Name, "JSON2") || f.Type.Kind() != reflect.Pointer {
				continue
			}

			typ := f.Type.Elem()
			good := goodOf(typ)
			answers++

			body, err := json.Marshal(good)
			require.NoError(t, err)
			require.Empty(t, shapeOfType(typ, body), "%s: a good answer", m.Name)
			require.NoError(
				t,
				clientv0.DecodeResponse(body, reflect.New(typ).Interface()),
				"%s: a good answer",
				m.Name,
			)

			for _, mb := range members(typ, nil) {
				p := pathOf(mb.path)

				if mb.open {
					// The document leaves it open: every value goes, null
					// at any depth and a number no float64 holds too.
					for _, v := range []any{nil, map[string]any{"a": map[string]any{"b": nil}}, "BIGNUM", map[string]any{"a": 1}} {
						body, err := json.Marshal(at(good, mb.path, v))
						require.NoError(t, err)

						body = bytes.ReplaceAll(
							body,
							[]byte(`"BIGNUM"`),
							[]byte(`1e400`),
						)
						require.Empty(
							t,
							shapeOfType(typ, body),
							"%s %s = %s",
							m.Name,
							p,
							body,
						)
						require.NoError(
							t,
							clientv0.DecodeResponse(body, reflect.New(typ).Interface()),
							"%s %s = %s",
							m.Name,
							p,
							body,
						)
					}

					opens++

					continue
				}

				if mb.item != nil {
					items++

					t.Run(m.Name+" "+p+" of "+mb.item.String(), func(t *testing.T) {
						null, err := json.Marshal(at(good, mb.path, nil))
						require.NoError(t, err)

						want := "its " + p + " is null"
						if mb.nullable {
							want = ""
						}

						require.Equal(t, want, shapeOfType(typ, null), "null")

						wrong, err := json.Marshal(
							at(good, mb.path, kindOtherThan(mb.item)),
						)
						require.NoError(t, err)

						if shapeOfType(typ, wrong) == "" {
							require.Error(
								t,
								clientv0.DecodeResponse(
									wrong,
									reflect.New(typ).Interface(),
								),
								"a value of the wrong kind: %s",
								wrong,
							)
						}
					})

					continue
				}

				missing, err := json.Marshal(at(good, mb.path, dropped{}))
				require.NoError(t, err)
				require.Equal(
					t,
					"it has no "+p,
					shapeOfType(typ, missing),
					"%s %s missing",
					m.Name,
					p,
				)

				null, err := json.Marshal(at(good, mb.path, nil))
				require.NoError(t, err)

				want := "its " + p + " is null"
				if mb.nullable {
					want = ""
				}

				require.Equal(t, want, shapeOfType(typ, null), "%s %s null", m.Name, p)
			}
		}
	}

	require.Positive(t, answers)
	require.Positive(t, opens, "no open place in the answers")
	require.Positive(t, items, "no list or map in the answers")
}

// kindOtherThan is a JSON value of a kind that t does not take.
func kindOtherThan(t reflect.Type) any {
	t, _ = unwrap(t)
	if t.Kind() == reflect.String || t == reflect.TypeFor[time.Time]() {
		return 5
	}

	return "x"
}

// member is a member of an answer type at any depth.
type member struct {
	path     []any // a name, or an index of a list or a key of a map
	nullable bool
	// open is a place the type leaves open: any value goes there.
	open bool
	// item is the element type of the list or map this is an item of.
	item reflect.Type
}

// pathOf is path as a sentence names it: a.b[0]["k"].
func pathOf(path []any) string {
	var b strings.Builder

	for _, p := range path {
		switch p := p.(type) {
		case int:
			b.WriteString("[" + strconv.Itoa(p) + "]")
		case mapKey:
			b.WriteString("[" + strconv.Quote(string(p)) + "]")
		default:
			if b.Len() > 0 {
				b.WriteString(".")
			}

			b.WriteString(p.(string)) //nolint:forcetypeassert // a name
		}
	}

	return b.String()
}

// members are the members t declares, at every depth, and the places it
// leaves open.
func members(t reflect.Type, path []any) []member {
	t, _ = unwrap(t)

	switch {
	case t == reflect.TypeFor[time.Time]():
		return nil
	case open(t):
		return []member{{path: path, open: true}}
	case t.Kind() == reflect.Slice || t.Kind() == reflect.Map:
		p := append(slices.Clone(path), any(0))
		if t.Kind() == reflect.Map {
			p = append(slices.Clone(path), mapKey("k"))
		}

		e, nullable := unwrap(t.Elem())
		if open(e) {
			return []member{{path: p, open: true}}
		}

		// An item of a list or a value of a map is held to its element type.
		return append(
			[]member{{path: p, nullable: nullable, item: t.Elem()}},
			members(t.Elem(), p)...)
	case t.Kind() == reflect.Interface:
		return []member{{path: path, open: true}}
	case t.Kind() != reflect.Struct:
		return nil
	}

	var out []member

	for f := range t.Fields() {
		name, opts, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "" || name == "-" || !f.IsExported() ||
			strings.Contains(opts, "omitempty") {
			continue
		}

		p := append(slices.Clone(path), name)
		_, nullable := unwrap(f.Type)

		if !open(f.Type) {
			out = append(out, member{path: p, nullable: nullable})
		}

		out = append(out, members(f.Type, p)...)
	}

	return out
}

// dropped is the value at which at removes a member.
type dropped struct{}

// at puts value at path in a copy of good, or removes the member there
// when value is dropped.
func at(v any, path []any, value any) any {
	switch c := v.(type) {
	case map[string]any:
		out := maps.Clone(c)
		key := path[0]

		if k, ok := key.(mapKey); ok {
			key = string(k)
		}

		name := key.(string) //nolint:forcetypeassert // a name or a key

		if len(path) == 1 {
			if _, drop := value.(dropped); drop {
				delete(out, name)
			} else {
				out[name] = value
			}

			return out
		}

		out[name] = at(c[name], path[1:], value)

		return out
	case []any:
		out := slices.Clone(c)
		if len(path) == 1 {
			out[0] = value

			return out
		}

		out[0] = at(c[0], path[1:], value)

		return out
	}

	return v
}

// mapKey is a key of a map in the path of a member.
type mapKey string

// TestOneRule: every answer of the API passes judge, in answer: answer
// is called only by callOf, send and pagesOf, and by Config, the one
// operation that answers YAML, send only by a walk, and judge only by
// answer and the probe of a first write. A new call that goes round the
// rule fails here.
func TestOneRule(t *testing.T) {
	t.Parallel()

	allowed := map[string][]string{
		"answer": {"callOf", "send", "pagesOf", "Config"},
		"send":   {"pagesOf", "walkOf"},
		"judge":  {"answer", "RoundTrip"},
	}

	files, err := filepath.Glob("*.go")
	require.NoError(t, err)

	fset := token.NewFileSet()

	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}

		f, err := parser.ParseFile(fset, name, nil, 0)
		require.NoError(t, err)

		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}

			ast.Inspect(fn.Body, func(n ast.Node) bool {
				c, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}

				var called string

				switch e := c.Fun.(type) {
				case *ast.Ident:
					called = e.Name
				case *ast.SelectorExpr:
					called = e.Sel.Name
				}

				if callers, ok := allowed[called]; ok {
					require.Contains(
						t,
						callers,
						fn.Name.Name,
						"%s calls %s: it must go through the rule",
						fset.Position(c.Pos()),
						called,
					)
				}

				return true
			})
		}
	}
}

// TestDocumented: the statuses of success are read off the generated
// answer of the operation.
func TestDocumented(t *testing.T) {
	t.Parallel()

	require.Equal(
		t,
		success{statuses: []int{200}},
		documented[clientv0.GetHealthResponse](),
	)
	require.Equal(t, success{statuses: []int{200, 201, 204}}, documented[anySuccess]())
	require.Equal(
		t,
		success{statuses: []int{200}},
		documented[clientv0.GetConfigResponse](),
		"YAML is said by Config, not by the document",
	)
}

// TestDialEnds: the retries of a dial to a socket that is not there end
// with cli.timeout, also when the context of the dial does not: the
// transport dials apart from the request.
func TestDialEnds(t *testing.T) {
	t.Parallel()

	s := &socket{
		path:    filepath.Join(t.TempDir(), "none.sock"),
		timeout: 60 * time.Millisecond,
	}
	done := make(chan error, 1)

	go func() {
		//nolint:usetesting // the transport's dial context never ends
		_, err := s.dial(context.Background())
		done <- err
	}()

	select {
	case err := <-done:
		require.ErrorIs(t, err, syscall.ENOENT)
	case <-time.After(10 * time.Second):
		t.Fatal("the dial still retries after cli.timeout")
	}
}

// TestPages: every page of every list of the API, found by walking the
// generated client for an answer that is a page, is read by the one rule:
// the rows are a list, each row an object of the row's type with every
// required member there and not null, the token a string. A list of the
// document that the CLI calls (a method of API of the same name) and this
// test does not cover fails here.
func TestPages(t *testing.T) {
	t.Parallel()

	client := reflect.TypeFor[clientv0.ClientWithResponsesInterface]()
	api := reflect.TypeFor[*API]()
	tested := 0

	for m := range client.Methods() {
		op := strings.TrimSuffix(m.Name, "WithResponse")

		answer := m.Type.Out(0).Elem()

		ok200, ok := answer.FieldByName("JSON200")
		if !ok || ok200.Type.Elem().Kind() != reflect.Struct {
			continue
		}

		pageType := ok200.Type.Elem()
		if _, paged := pageType.FieldByName("NextPageToken"); !paged {
			continue
		}

		var call reflect.Method

		for am := range api.Methods() {
			if strings.EqualFold(am.Name, op) {
				call = am
			}
		}

		if !call.Func.IsValid() {
			continue // the CLI does not call this list yet
		}

		var items, required string

		var rowType reflect.Type

		for f := range pageType.Fields() {
			if f.Type.Kind() == reflect.Slice {
				items, _, _ = strings.Cut(f.Tag.Get("json"), ",")
				rowType = f.Type.Elem()
			}
		}

		var nonNull string

		for f := range rowType.Fields() {
			name, opts, _ := strings.Cut(f.Tag.Get("json"), ",")
			if strings.Contains(opts, "omitempty") {
				continue
			}

			if required == "" {
				required = name
			}

			if nonNull == "" && !strings.HasPrefix(f.Type.Name(), "Nullable[") {
				nonNull = name
			}
		}

		row := rowOfType(rowType, `{}`)
		nulled := rowOfType(rowType, `{"`+nonNull+`": null}`)

		for _, tt := range []struct{ name, body, want string }{
			{"a good page", `{"` + items + `": [` + row + `]}`, ""},
			{"an empty page", `{"` + items + `": []}`, ""},
			{"a member this build does not know", `{"` + items + `": [` + row + `], "new": 1}`, ""},
			{"the rows null", `{"` + items + `": null}`, "its " + items + " is null."},
			{"no rows member", `{}`, "it has no " + items + "."},
			{"the rows an object", `{"` + items + `": {}}`, "its " + items + " is not a list."},
			{"a row null", `{"` + items + `": [null]}`, "its " + items + "[0] is null."},
			{"a row empty", `{"` + items + `": [{}]}`, "it has no " + items + "[0]." + required + "."},
			{"a row whose required member is null", `{"` + items + `": [` + row + `, ` + nulled + `]}`, "its " + items + "[1]." + nonNull + " is null."},
			{"a token not a string", `{"` + items + `": [], "nextPageToken": 3}`, "its nextPageToken is not a string."},
		} {
			t.Run(op+"/"+tt.name, func(t *testing.T) {
				t.Parallel()

				s := httptest.NewServer(
					versioned(func(w http.ResponseWriter, _ *http.Request) {
						w.Header().Set("Headscale-Version", "dev")
						_, _ = w.Write([]byte(tt.body))
					}),
				)
				t.Cleanup(s.Close)

				a, err := connect(
					&types.Config{
						CLI: types.CLIConfig{
							Address: s.URL,
							APIKey:  "key",
							Timeout: time.Minute,
						},
					},
					Env{Stderr: io.Discard, Version: types.GetVersionInfo()},
				)
				require.NoError(t, err)

				args := []reflect.Value{
					reflect.ValueOf(a),
					reflect.ValueOf(t.Context()),
				}
				for i := 2; i < call.Type.NumIn(); i++ {
					args = append(args, reflect.Zero(call.Type.In(i)))
				}

				out := call.Func.Call(args)
				err, _ = reflect.TypeAssert[error](out[1])

				if tt.want == "" {
					require.NoError(t, err)

					return
				}

				require.EqualError(
					t,
					err,
					"the server at "+strings.TrimPrefix(
						s.URL,
						"http://",
					)+" sent an answer this CLI cannot read: "+tt.want,
				)
			})
		}

		tested++
	}

	require.Positive(t, tested, "no list of the document is called by the CLI")
}

// TestWalk: a walk asks for its page size, reads every page, and starts
// again once when the server refuses a token, as after a restart.
func TestWalk(t *testing.T) {
	t.Parallel()

	users := func(ids ...string) string {
		rows := make([]string, 0, len(ids))
		for _, id := range ids {
			rows = append(
				rows,
				rowOf[clientv0.User](`{"id": "`+id+`", "name": "u`+id+`"}`),
			)
		}

		return `"users": [` + strings.Join(rows, ", ") + `]`
	}

	walkOf := func(t *testing.T, refuse int) ([]clientv0.User, []string, error) {
		t.Helper()

		var (
			mu      sync.Mutex
			asked   []string
			refused int
		)

		s := httptest.NewServer(versioned(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()

			q := r.URL.Query()
			asked = append(asked, q.Get("pageSize")+" "+q.Get("pageToken"))

			switch q.Get("pageToken") {
			case "":
				_, _ = w.Write(
					[]byte(`{` + users("1", "2") + `, "nextPageToken": "t2"}`),
				)
			case "t2":
				if refused < refuse {
					refused++

					w.WriteHeader(http.StatusUnprocessableEntity)
					_, _ = w.Write(
						[]byte(
							`{"code": "invalid_page_token", "status": 422, "title": "The page token is not valid"}`,
						),
					)

					return
				}

				_, _ = w.Write([]byte(`{` + users("3") + `}`))
			}
		}))
		t.Cleanup(s.Close)

		c, err := clientv0.NewClient(s.URL)
		require.NoError(t, err)

		got, err := (&API{c: c, target: "x", pageSize: 2}).ListUsers(t.Context())

		return got, asked, err
	}

	ids := func(us []clientv0.User) []string {
		out := make([]string, 0, len(us))
		for _, u := range us {
			out = append(out, u.Id)
		}

		return out
	}

	got, asked, err := walkOf(t, 0)
	require.NoError(t, err)
	require.Equal(t, []string{"1", "2", "3"}, ids(got))
	require.Equal(t, []string{"2 ", "2 t2"}, asked)

	got, asked, err = walkOf(t, 1)
	require.NoError(t, err)
	require.Equal(
		t,
		[]string{"1", "2", "3"},
		ids(got),
		"the restart keeps no row twice",
	)
	require.Equal(t, []string{"2 ", "2 t2", "2 ", "2 t2"}, asked)

	_, _, err = walkOf(t, 2)
	require.EqualError(
		t,
		err,
		"the server restarted while the list was read. Run the command again.",
	)
}

// TestWalkEnds: a token that leads nowhere new is a fault of the server,
// said at once, not a walk that asks until the time is up.
func TestWalkEnds(t *testing.T) {
	t.Parallel()

	for next, want := range map[string]string{
		`"same"`: "the server at x sent a page token it had sent before, so the list would never end. This is a fault of the server.",
		`""`:     "the server at x sent an empty page token. This is a fault of the server.",
		`null`:   "the server at x sent an empty page token. This is a fault of the server.",
	} {
		var asked atomic.Int32

		s := httptest.NewServer(versioned(func(w http.ResponseWriter, _ *http.Request) {
			asked.Add(1)

			_, _ = w.Write(
				[]byte(
					`{"users": [` + rowOf[clientv0.User](
						`{"id": "1"}`,
					) + `], "nextPageToken": ` + next + `}`,
				),
			)
		}))
		t.Cleanup(s.Close)

		c, err := clientv0.NewClient(s.URL)
		require.NoError(t, err)

		_, err = (&API{c: c, target: "x", pageSize: 2}).ListUsers(t.Context())
		require.EqualError(t, err, want, next)
		require.LessOrEqual(t, asked.Load(), int32(2), next)
	}
}

// TestTimeout: cli.timeout bounds each request, not the command, and a
// request that runs out of it says what the CLI knows: a write may have
// been made, a slow page is no stopped server. The client and the server
// run in a synctest bubble over an in-memory network, so time passes only
// when both wait: every margin below is exact on a machine of any speed.
func TestTimeout(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		const timeout = 300 * time.Millisecond

		// Each page takes half the timeout, so four of them take two.
		ln := memnet.Listen("hs.test:80")
		//nolint:gosec // an in-memory server, on a fake clock
		s := &http.Server{
			Handler: versioned(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Headscale-Version", "dev")

				token := r.URL.Query().Get("pageToken")

				// The server is slow on purpose; a request the CLI gave up on ends
				// the wait.
				wait := func(d time.Duration) {
					select {
					case <-time.After(d):
					case <-r.Context().Done():
					}
				}

				switch {
				case r.URL.Path == "/api/headscale/v0/version":
					wait(2 * timeout / 3)
				case r.Method == http.MethodPost && r.URL.Path == "/api/headscale/v0/users":
					wait(2 * timeout / 3)

					w.WriteHeader(http.StatusCreated)
					_ = json.NewEncoder(w).
						Encode(clientv0.User{Id: "3", Name: "alice", Nodes: []clientv0.NodeReference{}})
				case r.Method == http.MethodPatch:
					wait(2 * timeout)
				case r.URL.Path == "/api/headscale/v0/users" && token == "slow":
					wait(2 * timeout)
				case r.URL.Path == "/api/headscale/v0/users":
					wait(timeout / 2)

					next := map[string]string{"": "p2", "p2": "p3", "p3": "p4"}[token]
					if r.URL.Query().Get("pageSize") == "1" && token == "p2" {
						next = "slow"
					}

					if next == "" {
						//nolint:gosec // a test server echoes its own tokens
						_, _ = w.Write(
							[]byte(
								`{"users": [` + rowOf[clientv0.User](
									`{"id": "`+token+`"}`,
								) + `]}`,
							),
						)

						return
					}

					//nolint:gosec // a test server echoes its own tokens
					_, _ = w.Write(
						[]byte(
							`{"users": [` + rowOf[clientv0.User](
								`{"id": "`+token+`"}`,
							) + `], "nextPageToken": "` + next + `"}`,
						),
					)
				}
			}),
		}

		go func() { _ = s.Serve(ln) }()

		// Every goroutine of the bubble must end before it does.
		defer s.Close()

		api := func(t *testing.T, size int) *API {
			t.Helper()

			a, err := connect(
				&types.Config{
					CLI: types.CLIConfig{
						Address: "http://hs.test",
						APIKey:  "key",
						Timeout: timeout,
					},
				},
				Env{
					Stderr:    io.Discard,
					Version:   types.GetVersionInfo(),
					PageSize:  size,
					Transport: &http.Transport{DialContext: ln.Dial},
				},
			)
			require.NoError(t, err)

			return a
		}

		start := time.Now()
		rows, err := api(t, 2).ListUsers(t.Context())
		require.NoError(t, err)
		require.Len(t, rows, 4)
		require.Equal(
			t,
			2*timeout,
			time.Since(start),
			"the walk took longer than one timeout and was not cut",
		)

		start = time.Now()
		_, err = api(t, 1).ListUsers(t.Context())
		require.EqualError(
			t,
			err,
			"the server at hs.test did not send the next page of the list in 300ms.\n"+
				"Run the command again, or wait longer with HEADSCALE_CLI_TIMEOUT or cli.timeout.",
		)
		require.Equal(
			t,
			2*timeout,
			time.Since(start),
			"two pages, then the slow one cut at its own timeout",
		)

		start = time.Now()
		_, err = api(t, 2).UpdateUser(t.Context(), "3", clientv0.UpdateUserBody{})
		require.EqualError(
			t,
			err,
			"the server at hs.test did not answer the change: no answer in time.\n"+
				"The change may have been made: look before you run the command again.",
		)
		require.Equal(
			t,
			2*timeout/3+timeout,
			time.Since(start),
			"the probe, then the change cut at its own timeout",
		)

		start = time.Now()
		user, err := api(
			t,
			2,
		).CreateUser(t.Context(), clientv0.CreateUserBody{Name: "alice"})
		require.NoError(t, err, "the probe and the write each get their own timeout")
		require.Equal(t, "3", user.Id)
		require.Equal(
			t,
			4*timeout/3,
			time.Since(start),
			"the probe and the write each took two thirds of the timeout",
		)

		// The same holds for a command, which run connects: a walk and then
		// a write take longer than one timeout together and are not cut.
		tree, err := Build("prog", "A program", New(Spec[NoInput, NoOutput]{
			Name: "sync", Short: "Sync", Long: "Sync.", Example: []string{"prog sync"},
			Run: func(c Ctx, _ NoInput) (NoOutput, error) {
				_, err := c.API.ListUsers(c)
				if err != nil {
					return NoOutput{}, err
				}

				_, err = c.API.CreateUser(c, clientv0.CreateUserBody{Name: "alice"})

				return NoOutput{}, err
			},
		}))
		require.NoError(t, err)

		file := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(file, nil, 0o600))

		var stderr bytes.Buffer

		start = time.Now()
		code := Run(tree, []string{"sync"}, Env{
			Stdout:    io.Discard,
			Stderr:    &stderr,
			PageSize:  2,
			Transport: &http.Transport{DialContext: ln.Dial},
			Environ: []string{
				"HEADSCALE_CONFIG=" + file,
				"HEADSCALE_CLI_ADDRESS=http://hs.test",
				"HEADSCALE_CLI_API_KEY=key",
				"HEADSCALE_CLI_TIMEOUT=300ms",
			},
		})
		require.Empty(t, stderr.String())
		require.Zero(t, code)
		require.Equal(
			t,
			2*timeout+2*timeout/3,
			time.Since(start),
			"four pages and the write, which the walk's answers spared the probe",
		)
	})
}

// TestSent: a test is told every request as it leaves, with its headers:
// the GET /version before a first write, and a write that got no answer.
func TestSent(t *testing.T) {
	t.Parallel()

	s := httptest.NewServer(versioned(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Headscale-Version", "dev")

		if r.URL.Path == "/api/headscale/v0/version" {
			_, _ = w.Write([]byte(`{}`))

			return
		}

		conn, _, err := http.NewResponseController(w).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	}))
	t.Cleanup(s.Close)

	var (
		mu   sync.Mutex
		sent []string
	)

	a, err := connect(
		&types.Config{
			CLI: types.CLIConfig{Address: s.URL, APIKey: "key", Timeout: time.Minute},
		},
		Env{
			Stderr:  io.Discard,
			Version: types.GetVersionInfo(),
			Sent: func(req *http.Request) {
				mu.Lock()
				defer mu.Unlock()

				sent = append(
					sent,
					req.Method+" "+req.URL.Path+" "+req.Header.Get("Authorization"),
				)
			},
		},
	)
	require.NoError(t, err)

	_, err = a.UpdateUser(t.Context(), "3", clientv0.UpdateUserBody{})
	require.Error(t, err)

	mu.Lock()
	defer mu.Unlock()

	// GET /version carries the credential of the write.
	require.Equal(
		t,
		[]string{
			"GET /api/headscale/v0/version Bearer key",
			"PATCH /api/headscale/v0/users/3 Bearer key",
		},
		sent,
	)
}

// TestNotTheAPI: an answer of success that is not JSON, though it carries
// Headscale-Version, is an error, also for a call that reads no body; a 204
// has none.
func TestNotTheAPI(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name, ctype, body string
		status            int
		wantErr           bool
	}{
		{name: "a page of HTML", ctype: "text/html", body: "<html>hi</html>", status: 200, wantErr: true},
		{name: "a 201 with no body", status: 201, wantErr: true},
		{name: "JSON", ctype: "application/json", body: `{"id": "1"}`, status: 201},
		{name: "a 204", status: 204},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			s := httptest.NewServer(
				versioned(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Headscale-Version", "dev")

					if tt.ctype != "" {
						w.Header().Set("Content-Type", tt.ctype)
					}

					w.WriteHeader(tt.status)
					_, _ = w.Write([]byte(tt.body))
				}),
			)
			t.Cleanup(s.Close)

			a, err := connect(
				&types.Config{
					CLI: types.CLIConfig{
						Address: s.URL,
						APIKey:  "key",
						Timeout: time.Minute,
					},
				},
				Env{Stderr: io.Discard, Version: types.GetVersionInfo()},
			)
			require.NoError(t, err)

			// A write that reads no body, as debug create-node is.
			_, err = a.send(
				documented[anySuccess](),
				func(c *clientv0.Client) (*http.Response, error) { return c.DeleteNode(t.Context(), "3", nil) },
			)
			if !tt.wantErr {
				require.NoError(t, err)

				return
			}

			require.EqualError(
				t,
				err,
				"the server at "+strings.TrimPrefix(
					s.URL,
					"http://",
				)+" sent an answer this CLI cannot read: it is not JSON.\n"+
					"The change may have been made: look before you run the command again.",
			)
		})
	}
}

// TestConfigIsYAML: GET /config is the one answer of v0 that is not JSON.
// It is taken only as its one success, a 200 whose type parses and is
// YAML, and as it came; any other is refused, as an answer of another
// operation that is not JSON is.
func TestConfigIsYAML(t *testing.T) {
	t.Parallel()

	const yaml = "# the docs\nserver_url: https://hs.example.com\n\n"

	const notYAML = "it is not YAML."

	for _, tt := range []struct {
		name, ctype, body string
		status            int
		want, why         string
	}{
		{name: "YAML", ctype: "application/yaml", body: yaml, status: 200, want: yaml},
		{name: "YAML with a charset", ctype: "application/yaml; charset=utf-8", body: yaml, status: 200, want: yaml},
		{name: "JSON", ctype: "application/json", body: `{"server_url": "x"}`, status: 200, why: notYAML},
		{name: "a page of HTML", ctype: "text/html", body: "<html>hi</html>", status: 200, why: notYAML},
		{name: "YAML with no type", body: yaml, status: 200, why: notYAML},
		{name: "a 204 with no type", status: 204, why: "it is 204 No Content, not the 200 OK this operation answers."},
		{name: "a 204 of YAML", ctype: "application/yaml", status: 204, why: "it is 204 No Content, not the 200 OK this operation answers."},
		{name: "a 206 of YAML", ctype: "application/yaml", body: "serve", status: 206, why: "it is 206 Partial Content, not the 200 OK this operation answers."},
		{name: "a 201 of YAML", ctype: "application/yaml", body: yaml, status: 201, why: "it is 201 Created, not the 200 OK this operation answers."},
		{name: "YAML with a parameter that does not parse", ctype: "application/yaml; charset", body: yaml, status: 200, why: notYAML},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			s := httptest.NewServer(
				http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Headscale-Version", "dev")
					w.Header().Set("Content-Type", tt.ctype)
					w.WriteHeader(tt.status)
					_, _ = w.Write([]byte(tt.body))
				}),
			)
			t.Cleanup(s.Close)

			a, err := connect(
				&types.Config{
					CLI: types.CLIConfig{
						Address: s.URL,
						APIKey:  "key",
						Timeout: time.Minute,
					},
				},
				Env{Stderr: io.Discard, Version: types.GetVersionInfo()},
			)
			require.NoError(t, err)

			got, err := a.Config(t.Context(), true)
			if tt.want != "" {
				require.NoError(t, err)
				require.Equal(t, Text(tt.want), got)

				return
			}

			require.EqualError(
				t,
				err,
				"the server at "+strings.TrimPrefix(
					s.URL,
					"http://",
				)+" sent an answer this CLI cannot read: "+tt.why,
			)
		})
	}
}

// TestRedirect: no request follows a redirect, whatever its method and its
// status, so nothing reaches the host the answer points to; the error names
// that host by scheme and host only.
func TestRedirect(t *testing.T) {
	t.Parallel()

	calls := map[string]func(ctx context.Context, a *API) error{
		"GET": func(ctx context.Context, a *API) error { _, err := a.Me(ctx); return err },
		"POST": func(ctx context.Context, a *API) error {
			_, err := a.CreateUser(ctx, clientv0.CreateUserBody{Name: "u"})
			return err
		},
		"PATCH": func(ctx context.Context, a *API) error {
			_, err := a.UpdateUser(ctx, "3", clientv0.UpdateUserBody{})
			return err
		},
		"PUT": func(ctx context.Context, a *API) error {
			_, err := a.SetNodeTags(ctx, "3", []string{"tag:a"})
			return err
		},
		"DELETE": func(ctx context.Context, a *API) error { return a.DeleteNode(ctx, "3") },
	}

	for method, call := range calls {
		for _, status := range []int{301, 302, 303, 307, 308} {
			for _, where := range []string{"another host", "the same host", "no Location", "the version"} {
				t.Run(method+" "+strconv.Itoa(status)+" to "+where, func(t *testing.T) {
					t.Parallel()

					var other atomic.Int32

					second := httptest.NewServer(
						versioned(
							func(http.ResponseWriter, *http.Request) { other.Add(1) },
						),
					)
					t.Cleanup(second.Close)

					first := httptest.NewServer(
						versioned(func(w http.ResponseWriter, r *http.Request) {
							w.Header().Set("Headscale-Version", "dev")

							if r.URL.Path == "/api/headscale/v0/version" &&
								where != "the version" {
								return
							}

							switch where {
							case "another host", "the version":
								w.Header().
									Set("Location", second.URL+"/landing"+r.URL.Path)
							case "the same host":
								w.Header().Set("Location", "/landing"+r.URL.Path)
							}

							w.WriteHeader(status)
						}),
					)
					t.Cleanup(first.Close)

					a, err := connect(
						&types.Config{
							CLI: types.CLIConfig{
								Address: first.URL,
								APIKey:  "key",
								Timeout: time.Minute,
							},
						},
						Env{Stderr: io.Discard, Version: types.GetVersionInfo()},
					)
					require.NoError(t, err)

					host := strings.TrimPrefix(first.URL, "http://")
					want := "the server at " + host + " answered with a redirect, which this CLI does not follow."

					if where == "another host" || where == "the version" {
						want = "the server at " + host + " answered with a redirect to " + second.URL + ", which this CLI does not follow.\n" +
							"If that is the server, set it as the address: HEADSCALE_CLI_ADDRESS, or cli.address in the config."
					}

					require.EqualError(t, call(t.Context(), a), want)
					require.Zero(
						t,
						other.Load(),
						"a request reached the host the redirect points to",
					)
				})
			}
		}
	}
}

// TestLostAnswer: a request whose answer the server cuts says what the
// CLI knows. A write may have been made from the moment it was sent until
// its answer is read whole, so an answer cut after its headers is a write
// that may have been made too; a dry run and a read changed nothing, and
// none of them is a server the CLI cannot connect to.
func TestLostAnswer(t *testing.T) {
	t.Parallel()

	// start is a server that hangs up on every request but the version:
	// before the headers, or after them and half of the body.
	start := func(t *testing.T, where string) string {
		t.Helper()

		s := httptest.NewServer(versioned(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Headscale-Version", "dev")

			if r.URL.Path == "/api/headscale/v0/version" {
				return
			}

			rc := http.NewResponseController(w)

			if where == "after the headers" {
				w.Header().Set("Content-Length", "100")
				_, _ = w.Write([]byte(`{"id": "3", `))
				_ = rc.Flush()
			}

			conn, _, err := rc.Hijack()
			if err == nil {
				_ = conn.Close()
			}
		}))
		t.Cleanup(s.Close)

		return s.URL
	}

	for _, tt := range []struct {
		name string
		call func(ctx context.Context, a *API) error
		want string
	}{
		{
			name: "a write",
			call: func(ctx context.Context, a *API) error {
				_, err := a.UpdateUser(ctx, "3", clientv0.UpdateUserBody{})

				return err
			},
			want: "the server at {host} did not answer the change: the connection was closed.\n" +
				"The change may have been made: look before you run the command again.",
		},
		{
			name: "a dry run",
			call: func(ctx context.Context, a *API) error {
				_, err := a.DeleteUser(ctx, "3", false, true)

				return err
			},
			want: "the server at {host} did not answer: the connection was closed.\nNothing was changed: run the command again.",
		},
		{
			name: "a read",
			call: func(ctx context.Context, a *API) error {
				_, err := a.Me(ctx)

				return err
			},
			want: "the server at {host} did not answer: the connection was closed.\nRun the command again.",
		},
	} {
		for _, where := range []string{"before the headers", "after the headers"} {
			t.Run(tt.name+" cut "+where, func(t *testing.T) {
				t.Parallel()

				url := start(t, where)

				a, err := connect(
					&types.Config{
						CLI: types.CLIConfig{
							Address: url,
							APIKey:  "key",
							Timeout: time.Minute,
						},
					},
					Env{Stderr: io.Discard, Version: types.GetVersionInfo()},
				)
				require.NoError(t, err)

				require.EqualError(
					t,
					tt.call(t.Context(), a),
					strings.ReplaceAll(
						tt.want,
						"{host}",
						strings.TrimPrefix(url, "http://"),
					),
				)
			})
		}
	}
}

// TestRefusedAfterWrite: an answer the version check refuses after the
// write went out, of another minor version or with no Headscale-Version,
// is a change that may have been made; one to a read or a dry run changed
// nothing.
func TestRefusedAfterWrite(t *testing.T) {
	t.Parallel()

	const refused = "this headscale is 0.30.0, the server is 0.31.0.\n" +
		"The CLI and the server must have the same major and minor version.\n" +
		"If you just upgraded, restart the server."

	const mayBe = "\nThe change may have been made: look before you run the command again."

	for _, tt := range []struct {
		name, version string
		call          func(ctx context.Context, a *API) error
		want          string
	}{
		{
			name: "a write, another minor version", version: "0.31.0",
			call: func(ctx context.Context, a *API) error {
				_, err := a.UpdateUser(ctx, "3", clientv0.UpdateUserBody{})

				return err
			},
			want: refused + mayBe,
		},
		{
			name: "a write, no version",
			call: func(ctx context.Context, a *API) error {
				_, err := a.UpdateUser(ctx, "3", clientv0.UpdateUserBody{})

				return err
			},
			want: "the server at {host} answered 200 OK without Headscale-Version.\nIs it headscale?" + mayBe,
		},
		{
			name: "a dry run", version: "0.31.0",
			call: func(ctx context.Context, a *API) error {
				_, err := a.DeleteUser(ctx, "3", false, true)

				return err
			},
			want: refused,
		},
		{
			name: "a read", version: "0.31.0",
			call: func(ctx context.Context, a *API) error {
				_, err := a.Me(ctx)

				return err
			},
			want: refused,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			s := httptest.NewServer(
				versioned(func(w http.ResponseWriter, r *http.Request) {
					// The version a write asks first is the CLI's; the answer
					// after it is not.
					if r.URL.Path == "/api/headscale/v0/version" {
						w.Header().Set("Headscale-Version", "0.30.0")

						return
					}

					if tt.version != "" {
						w.Header().Set("Headscale-Version", tt.version)
					}

					_, _ = w.Write([]byte(`{"id": "3"}`))
				}),
			)
			t.Cleanup(s.Close)

			a, err := connect(
				&types.Config{
					CLI: types.CLIConfig{
						Address: s.URL,
						APIKey:  "key",
						Timeout: time.Minute,
					},
				},
				Env{Stderr: io.Discard, Version: &types.VersionInfo{Version: "0.30.0"}},
			)
			require.NoError(t, err)

			err = tt.call(t.Context(), a)
			require.EqualError(
				t,
				err,
				strings.ReplaceAll(
					tt.want,
					"{host}",
					strings.TrimPrefix(s.URL, "http://"),
				),
			)
			require.Equal(t, tt.want != refused, sentWrite(err))
		})
	}
}

// guarded is an entity with a revision, as a node is.
type guarded struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Revision string `json:"revision"`
}

// TestIfMatch: a write on the target sends the revision the builder read
// for it; a write on another entity, and a run with no target, send none.
func TestIfMatch(t *testing.T) {
	t.Parallel()

	a := &API{}
	require.Nil(t, a.ifMatch("12"), "no target")

	a.guard.Store(guardOf(struct {
		Node guarded `arg:"node"`
	}{guarded{ID: "12", Revision: "r2"}}))
	require.Equal(t, new(`"r2"`), a.ifMatch("12"))
	require.Nil(t, a.ifMatch("13"), "another entity")
	require.Nil(t, a.expect("12"), "a revision is no token")

	a.guard.Store(&revision{id: "12", rev: "tok", token: true})
	require.Nil(t, a.ifMatch("12"), "a token is no revision")
}

// TestExpect: a write on the target sends the token the question gave, in
// place of a revision; another entity, and a run before any question, none.
func TestExpect(t *testing.T) {
	t.Parallel()

	a := &API{}
	require.Nil(t, a.expect("3"), "no question yet")

	a.guard.Store(&revision{id: "3", rev: "0123456789abcdef", token: true})
	require.Equal(t, new("0123456789abcdef"), a.expect("3"))
	require.Nil(t, a.expect("4"), "another entity")
}

// TestEveryGuardIsSent: every call of an operation that takes a guard is
// given its parameters, written out in the call, with the guard filled
// from the builder's guard for the entity the call is made on: If-Match
// with ifMatch, expect with expect, each asked for the very ID of the
// path. So a write that the server can guard always is, on the target it
// was asked for. An operation that takes none, such as update-client, gets
// none.
func TestEveryGuardIsSent(t *testing.T) {
	t.Parallel()

	guards := map[string]string{"IfMatch": "ifMatch", "Expect": "expect"}

	gen, err := parser.ParseFile(
		token.NewFileSet(),
		"../../../../gen/client/headscale/v0/client.gen.go",
		nil,
		0,
	)
	require.NoError(t, err)

	// takes is the guard field of each Params type that has one.
	takes := map[string]string{}

	ast.Inspect(gen, func(n ast.Node) bool {
		ts, ok := n.(*ast.TypeSpec)
		if !ok {
			return true
		}

		st, ok := ts.Type.(*ast.StructType)
		if ok && strings.HasSuffix(ts.Name.Name, "Params") {
			for _, f := range st.Fields.List {
				for _, name := range f.Names {
					if _, ok := guards[name.Name]; ok {
						takes[ts.Name.Name] = name.Name
					}
				}
			}
		}

		return true
	})

	// A write made on an entity sends that entity's guard. A write with no
	// entity, such as the policy, which is one document, sends no If-Match:
	// it is for a client that reads, changes and writes back.
	ops := map[string]guardOp{}

	for _, d := range gen.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Recv == nil ||
			gotypes.ExprString(fn.Recv.List[0].Type) != "*Client" {
			continue
		}

		if o := guardedOp(fn, takes); o.params >= 0 {
			require.True(
				t,
				o.id >= 0 || takes[o.typ] == "IfMatch",
				"%s takes %s and no id to ask it for",
				fn.Name.Name,
				takes[o.typ],
			)
			ops[fn.Name.Name] = o
		}
	}

	src, err := parser.ParseFile(token.NewFileSet(), "api.go", nil, 0)
	require.NoError(t, err)

	sent, calls, lits := map[string]int{}, 0, 0

	ast.Inspect(src, func(n ast.Node) bool {
		if lit, ok := n.(*ast.CompositeLit); ok {
			if sel, ok := lit.Type.(*ast.SelectorExpr); ok &&
				takes[sel.Sel.Name] != "" {
				lits++
			}
		}

		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}

		fn, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || gotypes.ExprString(fn.X) != "c" {
			return true
		}

		o, ok := ops[fn.Sel.Name]
		if !ok {
			return true
		}

		calls++

		field := takes[o.typ]
		where := gotypes.ExprString(call)

		un, _ := call.Args[o.params].(*ast.UnaryExpr)
		require.NotNil(
			t,
			un,
			"%s: the parameters, which take %s, are not written out in the call",
			where,
			field,
		)

		lit, _ := un.X.(*ast.CompositeLit)
		require.NotNil(
			t,
			lit,
			"%s: the parameters, which take %s, are not written out in the call",
			where,
			field,
		)

		if o.id < 0 {
			require.False(
				t,
				setsField(lit, field),
				"%s has no entity and sends %s",
				where,
				field,
			)

			return true
		}

		has := slices.ContainsFunc(lit.Elts, func(e ast.Expr) bool {
			kv, ok := e.(*ast.KeyValueExpr)
			if !ok || gotypes.ExprString(kv.Key) != field {
				return false
			}

			g, _ := kv.Value.(*ast.CallExpr)
			if g == nil || len(g.Args) != 1 {
				return false
			}

			return gotypes.ExprString(g.Fun) == "a."+guards[field] &&
				gotypes.ExprString(g.Args[0]) == gotypes.ExprString(call.Args[o.id])
		})
		require.True(
			t,
			has,
			"%s takes %s and does not send a.%s(%s), the guard of the entity it is made on",
			where,
			field,
			guards[field],
			gotypes.ExprString(call.Args[o.id]),
		)

		sent[field]++

		return true
	})

	require.Equal(
		t,
		lits,
		calls,
		"parameters that take a guard are made outside the call that sends them",
	)

	for field := range guards {
		require.Positive(t, sent[field], "no operation that takes %s", field)
	}
}

// guardOp is a method of the client that takes a guard: where its id and
// its parameters are among the arguments, and their type; id is -1 for a
// write with no entity, params -1 for a method that takes no guard.
type guardOp struct {
	id, params int
	typ        string
}

// guardedOp is fn as a [guardOp]; takes is the guard field of each Params
// type that has one.
func guardedOp(fn *ast.FuncDecl, takes map[string]string) guardOp {
	o, i := guardOp{id: -1, params: -1}, 0

	for _, f := range fn.Type.Params.List {
		for _, name := range f.Names {
			if star, ok := f.Type.(*ast.StarExpr); ok &&
				takes[gotypes.ExprString(star.X)] != "" {
				o.params, o.typ = i, gotypes.ExprString(star.X)
			}

			if name.Name == "id" {
				o.id = i
			}

			i++
		}
	}

	return o
}

// setsField reports whether lit sets field.
func setsField(lit *ast.CompositeLit, field string) bool {
	return slices.ContainsFunc(lit.Elts, func(e ast.Expr) bool {
		kv, ok := e.(*ast.KeyValueExpr)

		return ok && gotypes.ExprString(kv.Key) == field
	})
}

// TestGuardOf: the target is the first argument that is an entity; one
// with no revision guards nothing.
func TestGuardOf(t *testing.T) {
	t.Parallel()

	type routes struct {
		Prefix netip.Prefix `arg:"prefix"`
		Node   guarded      `arg:"node"`
		Other  guarded      `arg:"other"`
	}

	require.Equal(
		t,
		&revision{id: "12", rev: "r1"},
		guardOf(
			routes{
				Node:  guarded{ID: "12", Revision: "r1"},
				Other: guarded{ID: "13", Revision: "r9"},
			},
		),
	)
	require.Nil(
		t,
		guardOf(
			routes{Node: guarded{ID: "12"}, Other: guarded{ID: "13", Revision: "r9"}},
		),
		"a target with no revision guards nothing",
	)
	require.Nil(t, guardOf(struct {
		User clientv0.User `arg:"user"`
	}{User: clientv0.User{Id: "3"}}))
	require.Nil(t, guardOf(NoInput{}), "no target, no guard")
}

// TestWriteAnswerRefused: a write whose own answer the version check
// refuses was made or not; the error says so after the version's
// sentence. A refused GET /version sent no write and says only the
// version.
func TestWriteAnswerRefused(t *testing.T) {
	t.Parallel()

	const made = "\nThe change may have been made: look before you run the command again."

	for _, tt := range []struct{ probe, write, want string }{
		{"0.30.2", "0.31.0", "this headscale is 0.30.1, the server is 0.31.0.\n" +
			"The CLI and the server must have the same major and minor version.\n" +
			"If you just upgraded, restart the server." + made},
		{"0.30.2", "", "answered 201 Created without Headscale-Version.\nIs it headscale?" + made},
		{"0.31.0", "0.31.0", "this headscale is 0.30.1, the server is 0.31.0.\n" +
			"The CLI and the server must have the same major and minor version.\n" +
			"If you just upgraded, restart the server."},
	} {
		s := httptest.NewServer(versioned(func(w http.ResponseWriter, r *http.Request) {
			version := tt.write
			if r.Method == http.MethodGet {
				version = tt.probe
			}

			if version != "" {
				w.Header().Set("Headscale-Version", version)
			}

			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{}`))
		}))
		t.Cleanup(s.Close)

		a, err := connect(
			&types.Config{
				CLI: types.CLIConfig{
					Address: s.URL,
					APIKey:  "key",
					Timeout: time.Minute,
				},
			},
			Env{Stderr: io.Discard, Version: &types.VersionInfo{Version: "0.30.1"}},
		)
		require.NoError(t, err)

		_, err = a.send(
			documented[anySuccess](),
			func(c *clientv0.Client) (*http.Response, error) {
				req, err := http.NewRequestWithContext(
					t.Context(),
					http.MethodPost,
					s.URL+"/x",
					nil,
				)
				if err != nil {
					return nil, err
				}

				return c.Client.Do(req)
			},
		)
		require.ErrorContains(t, err, tt.want)

		if !strings.HasSuffix(tt.want, made) {
			require.NotContains(t, err.Error(), "may have been made")
		}
	}
}
