// Package identity defines the transport- and identity-provider-independent
// caller identity shared by authentication and authorization components.
package identity

import "context"

type contextKey struct{}

// Principal is the authenticated VPP caller presented to authorization logic.
// It contains normalized application claims and must not expose IdP wire names.
type Principal struct {
	UserID   string
	TenantID string
	Username string
	Roles    []string
	IsAdmin  bool
}

// HasRole reports whether the principal has the given role name.
func (p Principal) HasRole(role string) bool {
	for _, r := range p.Roles {
		if r == role {
			return true
		}
	}
	return false
}

// HighestRole returns admin > operator > viewer > "" for logging.
func (p Principal) HighestRole() string {
	switch {
	case p.HasRole("admin"):
		return "admin"
	case p.HasRole("operator"):
		return "operator"
	case p.HasRole("viewer"):
		return "viewer"
	default:
		return ""
	}
}

// NewContext returns a child context carrying the authenticated principal.
func NewContext(ctx context.Context, principal Principal) context.Context {
	return context.WithValue(ctx, contextKey{}, principal)
}

// FromContext returns the authenticated principal if present.
func FromContext(ctx context.Context) (Principal, bool) {
	principal, ok := ctx.Value(contextKey{}).(Principal)
	return principal, ok
}

// ServiceIdentity is the verified caller for east-west (service-to-service)
// traffic. Name is the authorized party (azp = the caller's Casdoor client_id,
// e.g. "vpp-gateway-svc"). It answers "who is calling" only — what a caller may
// do is the inbound allowlist's job, never the identity's.
type ServiceIdentity struct {
	Name string
}

// IsZero reports whether the identity carries a caller name.
func (s ServiceIdentity) IsZero() bool {
	return s.Name == ""
}

type serviceContextKey struct{}

// NewServiceContext returns a child context carrying the caller's service identity.
func NewServiceContext(ctx context.Context, svc ServiceIdentity) context.Context {
	return context.WithValue(ctx, serviceContextKey{}, svc)
}

// ServiceFromContext returns the caller's service identity if present.
func ServiceFromContext(ctx context.Context) (ServiceIdentity, bool) {
	svc, ok := ctx.Value(serviceContextKey{}).(ServiceIdentity)
	return svc, ok
}

// ExternalClient is the verified caller for northbound external systems
// (real EMS / third parties). Name is the API-key registry entry that
// resolved the presented key (e.g. "vpp-simulator"). It is distinct from
// ServiceIdentity (east-west services) and Principal (users); the three trust
// domains never share a type.
type ExternalClient struct {
	Name string
}

// IsZero reports whether the client carries a name.
func (e ExternalClient) IsZero() bool {
	return e.Name == ""
}

type externalContextKey struct{}

// NewExternalContext returns a child context carrying the external client.
func NewExternalContext(ctx context.Context, client ExternalClient) context.Context {
	return context.WithValue(ctx, externalContextKey{}, client)
}

// ExternalFromContext returns the external client if present.
func ExternalFromContext(ctx context.Context) (ExternalClient, bool) {
	client, ok := ctx.Value(externalContextKey{}).(ExternalClient)
	return client, ok
}
