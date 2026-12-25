package auth

import "context"

// User represents the authenticated staff member attached to a request context.
type User struct {
	ID        int64
	Name      string
	Email     string
	Role      string
	IsAdmin   bool
	GoogleSub string
	IsDevMock bool
}

type userContextKey struct{}

// WithUser returns a derived context carrying the authenticated staff user.
func WithUser(ctx context.Context, u *User) context.Context {
	if u == nil {
		return ctx
	}
	return context.WithValue(ctx, userContextKey{}, u)
}

// UserFromContext extracts the authenticated staff user from ctx, if present.
func UserFromContext(ctx context.Context) (*User, bool) {
	if ctx == nil {
		return nil, false
	}
	u, ok := ctx.Value(userContextKey{}).(*User)
	return u, ok && u != nil
}

// RoleLabel returns a concise Swedish display label for canonical Substrum roles.
func RoleLabel(role string) string {
	switch role {
	case "admin":
		return "Admin"
	case "planner":
		return "Planerare"
	case "qa":
		return "QA"
	case "op1":
		return "Op1"
	case "op2":
		return "Op2"
	case "wh":
		return "Lager"
	case "viewer":
		return "Läsare"
	default:
		return role
	}
}
