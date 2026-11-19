package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	clientv0 "github.com/juanfont/headscale/gen/client/headscale/v0"
	"github.com/stretchr/testify/require"
)

// answering is a client of a server that answers every request with
// status and body as JSON.
func answering(t *testing.T, status int, body string) *clientv0.ClientWithResponses {
	t.Helper()

	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if status/100 != 2 {
			w.Header().Set("Content-Type", "application/problem+json")
		}

		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(s.Close)

	c, err := clientv0.NewClientWithResponses(s.URL)
	require.NoError(t, err)

	return c
}

// TestPublicClientExactNames: the generated client's own entry points read
// a member by its exact name (002), as DecodeResponse does: one that
// differs in case only is no field, in an object and in a problem.
func TestPublicClientExactNames(t *testing.T) {
	t.Parallel()

	v, err := answering(t, http.StatusOK, `{"version":"one","Version":"two","commit":"","buildTime":"","dirty":false,"go":{"version":"","os":"","arch":""}}`).
		GetVersionWithResponse(t.Context())
	require.NoError(t, err)
	require.Equal(t, "one", v.JSON200.Version)

	p, err := answering(t, http.StatusUnauthorized, `{"code":"unauthenticated","Code":"internal","status":401,"title":"t"}`).
		GetMeWithResponse(t.Context())
	require.NoError(t, err)
	require.Equal(t, clientv0.ProblemCode("unauthenticated"), p.ApplicationproblemJSON401.Code)
}

// TestPublicClientExactNamesInAPage: so does a row of a list page.
func TestPublicClientExactNamesInAPage(t *testing.T) {
	t.Parallel()

	l, err := answering(t, http.StatusOK, `{"users":[{"id":"1","name":"alpha","Name":"beta"}]}`).
		ListUsersWithResponse(t.Context(), nil)
	require.NoError(t, err)
	require.Equal(t, "alpha", l.JSON200.Users[0].Name)
}
