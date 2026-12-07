package authn

import (
	"fmt"

	"github.com/mushroomyuan/vpp-backend/platform/identity"
)

// ParseClaims maps already-verified JWT claims into a normalized Principal.
// Takes claims already verified by authn/jwt.Verifier
// verification, never an untrusted wire value.
func ParseClaims(claims map[string]any) (identity.Principal, error) {
	sub, _ := claims["sub"].(string)
	id, _ := claims["id"].(string)
	owner, _ := claims["owner"].(string)
	name, _ := claims["name"].(string)
	isAdmin, _ := claims["isAdmin"].(bool)

	roles, err := parseRoleValues(claims["roles"])
	if err != nil {
		return identity.Principal{}, err
	}

	userID := sub
	if userID == "" {
		userID = id
	}
	if userID == "" || owner == "" {
		return identity.Principal{}, fmt.Errorf("claims missing sub/id or owner")
	}

	return identity.Principal{
		UserID:   userID,
		TenantID: owner,
		Username: name,
		Roles:    roles,
		IsAdmin:  isAdmin,
	}, nil
}

// parseRoleValues normalizes the roles claim, which Casdoor emits as either an
// object array or a string array depending on token format.
func parseRoleValues(v any) ([]string, error) {
	if v == nil {
		return nil, nil
	}
	switch raw := v.(type) {
	case []string:
		return raw, nil
	case []any:
		var names []string
		for _, item := range raw {
			switch r := item.(type) {
			case string:
				if r != "" {
					names = append(names, r)
				}
			case map[string]any:
				if n, _ := r["name"].(string); n != "" {
					names = append(names, n)
				}
			}
		}
		return names, nil
	case string:
		if raw == "" {
			return nil, nil
		}
		return []string{raw}, nil
	default:
		return nil, fmt.Errorf(" roles must be an object array or string array")
	}
}
