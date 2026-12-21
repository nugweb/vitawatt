package middleware

// Policy is the authorization requirement declared by a route.
type Policy string

const (
	PolicyPublic   Policy = "public"
	PolicyLogin    Policy = "login"
	PolicyAdmin    Policy = "admin"
	PolicyAPIToken Policy = "api-token"
)

// Valid reports whether p is one of the supported policies.
func (p Policy) Valid() bool {
	return p == PolicyPublic || p == PolicyLogin || p == PolicyAdmin || p == PolicyAPIToken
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
	case PolicyAPIToken:
		// Bearer-token endpoints authenticate inside the handler.
		return true
	default:
		return false
	}
}
