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

// IsAdminUser returns true when the user has administrator privileges.
func (u *User) IsAdminUser() bool {
	return u != nil && (u.IsAdmin || u.Role == "admin")
}

// IsWarehouse returns true for restricted warehouse/forklift accounts (non-admin).
func (u *User) IsWarehouse() bool {
	if u == nil || u.IsAdminUser() {
		return false
	}
	return u.Role == "warehouse" || u.Role == "wh"
}

// IsShiftOperator returns true for non-admin shift operators (P01 and shift team members)
// who are bound to their currently assigned line and shift in Schema (Personalplanering).
func (u *User) IsShiftOperator() bool {
	if u == nil || u.IsAdminUser() {
		return false
	}
	return u.Role == "op1" || u.Role == "op2"
}

// CanAccessWarehouse returns true if the user may access /lager/fullgods (warehouse or admin).
func (u *User) CanAccessWarehouse() bool {
	if u == nil {
		return false
	}
	return u.IsAdminUser() || u.IsWarehouse()
}

// DefaultHomePath returns the landing route after login.
func (u *User) DefaultHomePath() string {
	if u.IsWarehouse() {
		return "/lager/fullgods"
	}
	return "/"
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
	case "wh", "warehouse":
		return "Lager"
	case "viewer":
		return "Läsare"
	default:
		return role
	}
}
