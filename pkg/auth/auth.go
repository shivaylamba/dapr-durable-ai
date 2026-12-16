// Package auth verifies caller identity. Every request to the gateway carries
// an OIDC access token; the tenant a caller acts for comes from a signed claim
// in that token and from nowhere else.
package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"

	"dapr-durable-ai/pkg/httpx"
	"dapr-durable-ai/pkg/ids"
)

// Identity is the verified caller.
type Identity struct {
	Subject  string
	TenantID string
	Email    string
	Roles    []string
}

// HasRole reports whether the caller holds a realm role.
func (i Identity) HasRole(role string) bool {
	for _, r := range i.Roles {
		if r == role {
			return true
		}
	}
	return false
}

// Verifier turns a bearer token into an Identity.
type Verifier interface {
	Verify(ctx context.Context, token string) (Identity, error)
}

// ErrUnauthenticated means the token is missing or invalid.
var ErrUnauthenticated = errors.New("unauthenticated")

// OIDCConfig configures token verification.
type OIDCConfig struct {
	Issuer      string // must equal the token's iss claim
	JWKSURL     string // where to fetch signing keys; reachable from inside the cluster
	Audience    string // must be in the token's aud claim
	TenantClaim string // claim holding the tenant ID
}

type oidcVerifier struct {
	v           *oidc.IDTokenVerifier
	tenantClaim string
}

// NewOIDC returns a Verifier that checks signature, issuer, audience and
// expiry against the identity provider's published keys. Keys are fetched
// lazily and refreshed when an unknown key ID appears, so key rotation needs
// no restart and the gateway starts even if the provider is briefly down.
func NewOIDC(ctx context.Context, c OIDCConfig) (Verifier, error) {
	if c.Issuer == "" || c.JWKSURL == "" || c.Audience == "" {
		return nil, errors.New("auth: issuer, JWKS URL and audience are required")
	}
	if c.TenantClaim == "" {
		c.TenantClaim = "tenant"
	}
	keys := oidc.NewRemoteKeySet(context.WithoutCancel(ctx), c.JWKSURL)
	return &oidcVerifier{
		v:           oidc.NewVerifier(c.Issuer, keys, &oidc.Config{ClientID: c.Audience}),
		tenantClaim: c.TenantClaim,
	}, nil
}

func (o *oidcVerifier) Verify(ctx context.Context, raw string) (Identity, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	tok, err := o.v.Verify(ctx, raw)
	if err != nil {
		return Identity{}, fmt.Errorf("%w: %v", ErrUnauthenticated, err)
	}
	var claims map[string]any
	if err := tok.Claims(&claims); err != nil {
		return Identity{}, fmt.Errorf("%w: unreadable claims", ErrUnauthenticated)
	}
	id := Identity{Subject: tok.Subject}
	id.TenantID, _ = claims[o.tenantClaim].(string)
	id.Email, _ = claims["email"].(string)
	if ra, ok := claims["realm_access"].(map[string]any); ok {
		if roles, ok := ra["roles"].([]any); ok {
			for _, r := range roles {
				if s, ok := r.(string); ok {
					id.Roles = append(id.Roles, s)
				}
			}
		}
	}
	if id.Subject == "" || !ids.ValidTenant(id.TenantID) {
		return Identity{}, fmt.Errorf("%w: token has no valid %q claim", ErrUnauthenticated, o.tenantClaim)
	}
	return id, nil
}

// devVerifier trusts request headers. It exists for local development before
// an identity provider is running and must never be enabled in production.
type devVerifier struct{}

// DevHeaderPrefix marks a development pseudo-token: "dev:<tenant>:<user>".
const DevHeaderPrefix = "dev:"

// NewDev returns the insecure development Verifier.
func NewDev() Verifier { return devVerifier{} }

func (devVerifier) Verify(_ context.Context, raw string) (Identity, error) {
	parts := strings.Split(raw, ":")
	if len(parts) != 3 || parts[0]+":" != DevHeaderPrefix || !ids.ValidTenant(parts[1]) || parts[2] == "" {
		return Identity{}, fmt.Errorf("%w: expected dev:<tenant>:<user>", ErrUnauthenticated)
	}
	return Identity{Subject: parts[2], TenantID: parts[1], Roles: []string{"user", "approver"}}, nil
}

type ctxKey struct{}

// From returns the verified caller. Handlers behind Middleware always have one.
func From(ctx context.Context) Identity {
	id, _ := ctx.Value(ctxKey{}).(Identity)
	return id
}

// With returns a context carrying id. Used by tests.
func With(ctx context.Context, id Identity) context.Context {
	return context.WithValue(ctx, ctxKey{}, id)
}

// Middleware rejects requests without a valid bearer token.
func Middleware(v Verifier, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || raw == "" {
			w.Header().Set("WWW-Authenticate", `Bearer realm="durable-ai"`)
			httpx.Error(w, http.StatusUnauthorized, "a bearer token is required")
			return
		}
		id, err := v.Verify(r.Context(), raw)
		if err != nil {
			w.Header().Set("WWW-Authenticate", `Bearer realm="durable-ai", error="invalid_token"`)
			httpx.Error(w, http.StatusUnauthorized, "the token is invalid or expired")
			return
		}
		next.ServeHTTP(w, r.WithContext(With(r.Context(), id)))
	})
}
