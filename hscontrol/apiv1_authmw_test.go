package hscontrol

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	apiv1 "github.com/juanfont/headscale/hscontrol/api/v1"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAPIV1AuthMiddleware proves the v1 API, mounted on the real router, is
// guarded by the Huma security middleware: missing or bad Bearer tokens are
// rejected with 401 before reaching a handler; a valid key passes to 200. The
// per-endpoint harness bypasses auth via WithLocalTrust, so this is the one
// place the middleware itself is exercised.
func TestAPIV1AuthMiddleware(t *testing.T) {
	app := createTestApp(t)
	handler := app.HTTPHandler()

	expiry := time.Now().Add(time.Hour)
	valid, _, err := app.state.CreateAPIKey(&expiry)
	require.NoError(t, err)

	tests := []struct {
		name       string
		authHeader string
		wantStatus int
	}{
		{name: "missing bearer", authHeader: "", wantStatus: http.StatusUnauthorized},
		{name: "no bearer prefix", authHeader: "tskey-invalid", wantStatus: http.StatusUnauthorized},
		{name: "invalid bearer token", authHeader: "Bearer tskey-invalid", wantStatus: http.StatusUnauthorized},
		{name: "valid api key", authHeader: "Bearer " + valid, wantStatus: http.StatusOK},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequestWithContext(
				context.Background(), http.MethodGet, "/api/v1/node", nil,
			)
			if tt.authHeader != "" {
				req.Header.Set("Authorization", tt.authHeader)
			}

			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			assert.Equalf(t, tt.wantStatus, rec.Code, "body: %s", rec.Body.String())
		})
	}
}

// TestAPIV1RevokedAPIKey: an API key revoked through /api/headscale/v0 is
// refused by /api/v1 from its next request on, and its list no longer shows
// it, since its answer cannot say that a key is revoked.
func TestAPIV1RevokedAPIKey(t *testing.T) {
	app := createTestApp(t)
	handler := app.HTTPHandler()

	other, _, err := app.state.CreateAPIKey(nil)
	require.NoError(t, err)

	secret, key, err := app.state.CreateAPIKey(nil)
	require.NoError(t, err)

	get := func(bearer string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/apikey", nil)
		req.Header.Set("Authorization", "Bearer "+bearer)

		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		return rec
	}

	require.Equal(t, http.StatusOK, get(secret).Code)
	require.NoError(t, app.state.RevokeAPIKey(key.ID))
	require.Equal(t, http.StatusUnauthorized, get(secret).Code)

	rec := get(other)
	require.Equal(t, http.StatusOK, rec.Code)

	var list struct {
		APIKeys []struct {
			ID string `json:"id"`
		} `json:"apiKeys"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &list))
	require.Len(t, list.APIKeys, 1)
	assert.NotEqual(t, strconv.FormatUint(key.ID, 10), list.APIKeys[0].ID)
}

// TestAPIV1DocsArePublic proves the OpenAPI document and docs UI live under
// /api/v1 and are reachable without an API key, while the operations beside them
// stay key-gated. The docs page points at the versioned spec so a future
// /api/v2 can carry its own.
func TestAPIV1DocsArePublic(t *testing.T) {
	app := createTestApp(t)
	handler := app.HTTPHandler()

	tests := []struct {
		path     string
		contains string
	}{
		{path: "/api/v1/openapi.yaml", contains: "openapi:"},
		{path: "/api/v1/docs", contains: "/api/v1/openapi.yaml"},
	}

	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			// No Authorization header: these must be public.
			req := httptest.NewRequestWithContext(
				context.Background(), http.MethodGet, tt.path, nil,
			)

			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			require.Equalf(t, http.StatusOK, rec.Code, "%s should be public; body: %s", tt.path, rec.Body.String())
			assert.Containsf(t, rec.Body.String(), tt.contains, "%s body", tt.path)
		})
	}
}

// TestAPIV1Unauthorized401 pins the 401 body: RFC 7807 JSON containing
// "Unauthorized", under 100 bytes and leaking no data, as the integration
// auth-bypass tests require.
func TestAPIV1Unauthorized401(t *testing.T) {
	app := createTestApp(t)
	handler := app.HTTPHandler()

	req := httptest.NewRequestWithContext(
		context.Background(), http.MethodGet, "/api/v1/node", nil,
	)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	require.Equal(t, http.StatusUnauthorized, rec.Code)

	body := rec.Body.Bytes()
	assert.Contains(t, string(body), "Unauthorized")
	assert.Lessf(t, len(body), 100, "401 body must stay small (no data leak): %s", body)

	var problem map[string]any
	require.NoError(t, json.Unmarshal(body, &problem), "401 body must be JSON: %s", body)
	assert.NotContains(t, problem, "users")
}

// TestAPIV1Deprecated reads the operations from the document the router
// serves, so an operation added later is held without a list to update:
// each is marked deprecated and answers with Deprecation and Link, and no
// Sunset. Every path of /api/v1, found or not, carries them on the router
// and the socket, and no other path does. It reads the headers as sent, since a header set after
// the status never reaches a client. The warning is logged once, however
// many calls follow.
func TestAPIV1Deprecated(t *testing.T) {
	logs := captureLog(t, zerolog.WarnLevel)
	app := createTestApp(t)
	router := app.HTTPHandler()
	socket := app.SocketHandler()

	wantLink := "<" + apiv1.MigrationGuide + `>; rel="deprecation"; type="text/html"`

	type sent struct {
		status int
		header http.Header
		body   []byte
	}

	send := func(h http.Handler, method, path string) sent {
		t.Helper()

		req := httptest.NewRequestWithContext(context.Background(), method, path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		res := rec.Result()
		defer res.Body.Close()

		body, err := io.ReadAll(res.Body)
		require.NoError(t, err)

		return sent{status: res.StatusCode, header: res.Header, body: body}
	}

	marked := func(h http.Handler, method, path string) sent {
		t.Helper()

		res := send(h, method, path)
		assert.Equalf(t, "@1795564800", res.header.Get("Deprecation"), "%s %s", method, path)
		assert.NotContainsf(t, res.header, "Sunset", "%s %s: no date for 0.33 yet", method, path)
		assert.Equalf(t, wantLink, res.header.Get("Link"), "%s %s", method, path)

		return res
	}

	unmarked := func(h http.Handler, path string) {
		t.Helper()

		res := send(h, http.MethodGet, path)
		for _, k := range []string{"Deprecation", "Sunset", "Link"} {
			assert.Emptyf(t, res.header.Get(k), "%s on %s", k, path)
		}
	}

	res := marked(router, http.MethodGet, "/api/v1/openapi.json")
	require.Equal(t, http.StatusOK, res.status)

	var doc struct {
		Paths map[string]map[string]struct {
			OperationID      string `json:"operationId"`
			Deprecated       bool   `json:"deprecated"`
			DeprecatedReason string `json:"x-deprecated-reason"`
		} `json:"paths"`
	}
	require.NoError(t, json.Unmarshal(res.body, &doc))
	require.NotEmpty(t, doc.Paths)

	params := regexp.MustCompile(`\{[^}]+\}`)

	for path, item := range doc.Paths {
		for method, op := range item {
			assert.Truef(t, op.Deprecated, "%s %s (%s) is not marked deprecated", method, path, op.OperationID)
			assert.Containsf(t, op.DeprecatedReason, apiv1.MigrationGuide, "%s %s (%s)", method, path, op.OperationID)
			marked(router, strings.ToUpper(method), params.ReplaceAllString(path, "1"))
		}
	}

	// The router's own 404 for the bare path keeps its status.
	assert.Equal(t, http.StatusNotFound, marked(router, http.MethodGet, "/api/v1").status)

	for _, h := range []http.Handler{router, socket} {
		marked(h, http.MethodGet, "/api/v1/")
		marked(h, http.MethodGet, "/api/v1/no-such-operation")
		marked(h, http.MethodGet, "/api/v1/health")

		for _, path := range []string{"/version", "/health", "/no-route", "/api/v10/no-route", "/api/v1x/user", "/api/v2/no-route", "/api/headscale/v0/health"} {
			unmarked(h, path)
		}
	}

	marked(socket, http.MethodGet, "/api/v1")
	// The socket's mux redirects an unclean path before any API sees it.
	assert.Equal(t, http.StatusTemporaryRedirect, marked(socket, http.MethodGet, "/api/v1//user").status)

	msg := "a client uses /api/v1, which is deprecated and removed in Headscale 0.33; move it to /api/headscale/v0: " + apiv1.MigrationGuide
	assert.Len(t, logs.entries(t, msg), 1)
}
