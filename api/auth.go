package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jp2195/netkit/secret"
)

// Token is one configured caller: a name for logs and an opaque bearer
// token. The token's type has no printable form, so a Token can be logged
// or formatted without revealing it.
type Token struct {
	Name  string          `yaml:"name"`
	Token secret.APIToken `yaml:"token"`
	// Tenant is whose ClickHouse user, limits and quota the token's
	// queries run under. "" means DefaultTenant.
	Tenant string `yaml:"tenant"`
	// Role is what the token may do beyond reading: RoleEditor may change
	// reference data. "" means RoleReader.
	Role string `yaml:"role"`
}

// Token roles.
const (
	RoleReader = "reader"
	RoleEditor = "editor"
)

// role returns the token's role, RoleReader when it names none.
func (t Token) role() string {
	if t.Role == "" {
		return RoleReader
	}
	return t.Role
}

// DefaultTenant is the tenant of a token that names none.
const DefaultTenant = "default"

// tenant returns the token's tenant, DefaultTenant when it names none.
func (t Token) tenant() string {
	if t.Tenant == "" {
		return DefaultTenant
	}
	return t.Tenant
}

// authToken is a Token with its value revealed, once, when the gate is
// built.
type authToken struct {
	name string
	raw  []byte
}

// newAuth builds the middleware that lets a request through only when it
// presents exactly one Authorization header holding a configured bearer
// token, and puts that token's name in the request's context.
//
// It refuses, rather than tolerates, a token list that would make the gate
// or its audit trail wrong: no tokens, an empty name or token (two empty
// byte strings compare equal, so an empty token would admit "Bearer "),
// and a name or token used twice (a log could not tell the callers apart).
func newAuth(tokens []Token) (func(http.Handler) http.Handler, error) {
	if len(tokens) == 0 {
		return nil, errors.New("no tokens configured")
	}
	configured := make([]authToken, 0, len(tokens))
	names := make(map[string]int, len(tokens))
	values := make(map[string]int, len(tokens))
	for i, t := range tokens {
		if t.Name == "" {
			return nil, fmt.Errorf("tokens[%d]: name is empty", i)
		}
		if r := t.role(); r != RoleReader && r != RoleEditor {
			return nil, fmt.Errorf("tokens[%d] (%q): role %q is neither %s nor %s", i, t.Name, t.Role, RoleReader, RoleEditor)
		}
		if prev, ok := names[t.Name]; ok {
			return nil, fmt.Errorf("tokens[%d]: name %q is also tokens[%d]'s", i, t.Name, prev)
		}
		names[t.Name] = i
		if t.Token.Empty() {
			return nil, fmt.Errorf("tokens[%d] (%q): token is empty", i, t.Name)
		}
		raw := t.Token.RevealSecret()
		if prev, ok := values[raw]; ok {
			return nil, fmt.Errorf("tokens[%d] (%q): token is the same as tokens[%d] (%q)",
				i, t.Name, prev, tokens[prev].Name)
		}
		values[raw] = i
		configured = append(configured, authToken{name: t.Name, raw: []byte(raw)})
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Exactly one header: Header.Get returns the first of several,
			// and a proxy that reads the last would disagree about who
			// called.
			presented := r.Header.Values("Authorization")
			if len(presented) != 1 {
				writeUnauthorized(w)
				return
			}
			name, ok := match(configured, presented[0])
			if !ok {
				writeUnauthorized(w)
				return
			}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), callerKey{}, name)))
		})
	}, nil
}

// CheckTokens reports whether tokens would build a gate, so a daemon can
// fail on a bad list before it reaches anything else.
func CheckTokens(tokens []Token) error {
	_, err := newAuth(tokens)
	return err
}

// match returns the name of the configured token the header presents.
//
// The comparison is constant-time and every token is compared, with no
// early return, so the time taken says nothing about which token matched
// or how much of one did. No test can see a regression here: replacing
// ConstantTimeCompare with == passes every test in this package.
func match(configured []authToken, header string) (string, bool) {
	presented, ok := bearerToken(header)
	if !ok {
		return "", false
	}
	name, found := "", false
	for _, t := range configured {
		if subtle.ConstantTimeCompare(presented, t.raw) == 1 {
			name, found = t.name, true
		}
	}
	return name, found
}

// bearerToken returns the credential of a Bearer Authorization header. The
// scheme is case-insensitive and may be followed by several spaces (RFC
// 7235); nothing else is trimmed.
func bearerToken(header string) ([]byte, bool) {
	scheme, rest, ok := strings.Cut(header, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return nil, false
	}
	return []byte(strings.TrimLeft(rest, " ")), true
}

// writeUnauthorized writes the contract's 401. Its message is a constant,
// so no edit can make it echo the credential that failed.
func writeUnauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", "Bearer")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	_ = json.NewEncoder(w).Encode(ErrorResponse{Error: ErrorBody{
		Code:    ErrUnauthorized,
		Message: "missing or unrecognized bearer token",
	}})
}

// callerKey is the context key for the authenticated token's name.
type callerKey struct{}

// Caller returns the name of the token that authenticated the request, or
// "" for a request that did not pass the gate.
func Caller(ctx context.Context) string {
	name, _ := ctx.Value(callerKey{}).(string)
	return name
}
