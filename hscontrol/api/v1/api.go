// Package apiv1 is the code-first Huma implementation of the Headscale v1 API.
// Handlers are a thin adapter over hscontrol/state; Huma emits the OpenAPI 3.1
// spec from the Go definitions (see Spec), and that spec drives the client.
//
// It depends only on the domain layer (hscontrol/state, hscontrol/types) via
// Backend, never on the hscontrol server package, so a future hscontrol/api/v2
// can sit beside it without either importing the other.
package apiv1

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/go-chi/chi/v5"
	"github.com/juanfont/headscale/hscontrol/state"
	"github.com/juanfont/headscale/hscontrol/types"
	"github.com/juanfont/headscale/hscontrol/types/change"
	"github.com/juanfont/headscale/hscontrol/util/zlog/zf"
	"github.com/rs/zerolog/log"
)

// Backend is the dependency surface the v1 API needs from the control plane:
// the state layer, the change-notification sink that distributes updates to
// connected nodes, and the config (only Policy.Mode and Policy.Path are read).
type Backend struct {
	State  *state.State
	Change func(...change.Change)
	Cfg    *types.Config
}

// NewAPI builds the v1 Huma API on the given chi router and registers every
// operation. Auth is enforced by a Huma middleware driven by each operation's
// declared bearer security (see authMiddleware); locally-trusted requests
// bypass it via WithLocalTrust.
func NewAPI(router chi.Router, backend Backend) huma.API {
	config := huma.DefaultConfig("Headscale API", "v1")
	config.Info.Description = "Headscale's legacy API. It is deprecated and frozen, and Headscale 0.33 removes it: " +
		"use /api/headscale/v0, which the migration guide maps each call to: " + MigrationGuide

	// Version the OpenAPI/docs routes under /api/v1 so a future v2 owns its own.
	// These register as plain mux routes, not operations, so they never appear
	// in the emitted spec or client.
	config.OpenAPIPath = "/api/v1/openapi"
	config.DocsPath = "/api/v1/docs"

	// The v1 API does not emit "$schema".
	config.SchemasPath = ""

	// Drop the default schema-link create hook: it injects a "$schema" property
	// and Link header into every response, which the v1 contract omits.
	config.CreateHooks = nil

	// Frozen, and removed in 0.33: the docs page and a generated client show
	// the mark on each operation, and oapi-codegen puts the reason in its
	// Deprecated comment.
	config.OnAddOperation = append(config.OnAddOperation, func(_ *huma.OpenAPI, op *huma.Operation) {
		op.Deprecated = true

		if op.Extensions == nil {
			op.Extensions = map[string]any{}
		}

		op.Extensions["x-deprecated-reason"] = "Headscale 0.33 removes /api/v1; use /api/headscale/v0, see " + MigrationGuide
	})

	config.Components.SecuritySchemes = map[string]*huma.SecurityScheme{
		"bearer": {
			Type:   "http",
			Scheme: "bearer",
		},
	}

	api := humachi.New(router, config)

	// Must run before register: Huma snapshots the middleware chain at operation
	// registration, so a middleware added afterwards would silently never run.
	api.UseMiddleware(warnOnce(), authMiddleware(api, backend))

	register(api, backend)

	return api
}

// MigrationGuide is the page that takes each call of the legacy API to its
// form in /api/headscale/v0.
const MigrationGuide = "https://headscale.net/stable/ref/api/#migrate-from-apiv1"

// deprecatedSince is when the freeze was decided; a date in the past
// says the API is deprecated now (RFC 9745).
var deprecatedSince = time.Date(2026, time.November, 25, 0, 0, 0, 0, time.UTC)

// Prefix is the path of the legacy API: it and everything below it.
const Prefix = "/api/v1"

// DeprecationHeaders marks every answer whose path is Prefix or below it,
// found or not, as deprecated, and no other. No Sunset (RFC 8594) until 0.33,
// which removes the API, has a date. It goes outside
// every mux that can answer such a path (the router, the socket), so a 404
// or a redirect of the mux carries it too.
func DeprecationHeaders(next http.Handler) http.Handler {
	deprecation := "@" + strconv.FormatInt(deprecatedSince.Unix(), 10)
	link := "<" + MigrationGuide + `>; rel="deprecation"; type="text/html"`

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == Prefix || strings.HasPrefix(r.URL.Path, Prefix+"/") {
			h := w.Header()
			h.Set("Deprecation", deprecation)
			h.Set("Link", link)
		}

		next.ServeHTTP(w, r)
	})
}

// warnOnce logs the first call of an operation after the server starts: a
// web UI polls every few seconds, and a line per call would bury the log.
// The route is the template, so no text of the client reaches the log.
func warnOnce() func(huma.Context, func(huma.Context)) {
	var once sync.Once

	return func(ctx huma.Context, next func(huma.Context)) {
		once.Do(func() {
			log.Warn().
				Str(zf.Method, ctx.Operation().Method).
				Str(zf.Path, ctx.Operation().Path).
				Str(zf.ClientAddress, ctx.RemoteAddr()).
				Msg("a client uses /api/v1, which is deprecated and removed in Headscale 0.33; move it to /api/headscale/v0: " + MigrationGuide)
		})

		next(ctx)
	}
}

// bearerAuth is the security requirement applied to every operation: all
// /api/v1 routes require an API key.
var bearerAuth = []map[string][]string{{"bearer": {}}}

// registrations is populated by each resource file's init(), so adding a
// resource group means adding a file rather than editing a shared point. Huma
// sorts the emitted spec, so init order does not affect output.
var registrations []func(huma.API, Backend)

// register wires up every operation contributed by the resource files.
func register(api huma.API, b Backend) {
	for _, fn := range registrations {
		fn(api, b)
	}
}

// Spec emits the OpenAPI 3.1 document. The zero Backend is safe because
// handlers are registered but never invoked during emission.
func Spec() ([]byte, error) {
	api := NewAPI(chi.NewMux(), Backend{})
	return api.OpenAPI().YAML()
}

// Handler builds the v1 API on a fresh mux and returns both. Callers mount the
// mux and may use mux.Match to detect which paths this API serves.
func Handler(backend Backend) (*chi.Mux, huma.API) {
	mux := chi.NewMux()
	api := NewAPI(mux, backend)

	return mux, api
}

// localTrustKey marks a request as arriving over a locally-trusted transport;
// the auth middleware skips authentication for such requests.
type localTrustKey struct{}

// WithLocalTrust wraps a handler so its requests bypass API-key authentication.
// The unix socket uses this — access to the socket is the trust boundary — as
// do in-process tests that exercise the mux directly.
func WithLocalTrust(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		next.ServeHTTP(w, req.WithContext(
			context.WithValue(req.Context(), localTrustKey{}, struct{}{}),
		))
	})
}

// authMiddleware is a pure gate enforcing the bearer API key for any operation
// that declares security; the v1 handlers do not read caller identity.
// Locally-trusted requests and operations without declared security pass
// through. b.State is nil only during spec emission, where no request is
// served, so it is never dereferenced there.
func authMiddleware(api huma.API, b Backend) func(huma.Context, func(huma.Context)) {
	return func(ctx huma.Context, next func(huma.Context)) {
		if ctx.Context().Value(localTrustKey{}) != nil {
			next(ctx)

			return
		}

		if len(ctx.Operation().Security) == 0 {
			next(ctx)

			return
		}

		token, ok := strings.CutPrefix(ctx.Header("Authorization"), "Bearer ")
		if !ok {
			_ = huma.WriteErr(api, ctx, http.StatusUnauthorized, "Unauthorized")

			return
		}

		valid, err := b.State.ValidateAPIKey(token)
		if err != nil || !valid {
			_ = huma.WriteErr(api, ctx, http.StatusUnauthorized, "Unauthorized")

			return
		}

		next(ctx)
	}
}
