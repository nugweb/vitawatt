package middleware

// Policy is the authorization requirement declared by a route.
type Policy string

const (
	PolicyPublic Policy = "public"
	PolicyLogin  Policy = "login"
	PolicyAdmin  Policy = "admin"
)

// Valid reports whether p is one of the three supported policies.
func (p Policy) Valid() bool {
	return p == PolicyPublic || p == PolicyLogin || p == PolicyAdmin
}

// Principal is the authenticated request identity passed to Authorize.
type Principal struct {
	Authenticated bool
	Admin         bool
}

// Authorize is the server-side policy check shared by every route.
func Authorize(p Policy, principal Principal) bool {
	switch p {
	case PolicyPublic:
		return true
	case PolicyLogin:
		return principal.Authenticated
	case PolicyAdmin:
		return principal.Authenticated && principal.Admin
	default:
		return false
	}
}
