// Package auth implements email/password authentication and DB-backed,
// sliding-expiry bearer sessions. It replaces better-auth while keeping its
// table layout (users + account + session, migration 009), so existing rows,
// password hashes and sessions keep working.
package auth

import "time"

// Role is a user's authorization role.
type Role string

const (
	RoleStudent Role = "student"
	RoleAdmin   Role = "admin"
)

// User is the authenticated principal.
type User struct {
	ID             string  `db:"id"`
	Email          string  `db:"email"`
	FullName       string  `db:"full_name"`
	Role           Role    `db:"role"`
	College        *string `db:"college"`
	GraduationYear *int32  `db:"graduation_year"`
	IsActive       bool    `db:"is_active"`
}

// PublicUser is the API representation (toPublicUser in the original).
type PublicUser struct {
	ID             string  `json:"id"`
	Email          string  `json:"email"`
	FullName       string  `json:"full_name"`
	Role           Role    `json:"role"`
	College        *string `json:"college"`
	GraduationYear *int32  `json:"graduation_year"`
}

func (u User) Public() PublicUser {
	return PublicUser{u.ID, u.Email, u.FullName, u.Role, u.College, u.GraduationYear}
}

// Session is a server-side session row.
type Session struct {
	ID        string    `db:"id"`
	UserID    string    `db:"user_id"`
	Token     string    `db:"token"`
	ExpiresAt time.Time `db:"expires_at"`
	UpdatedAt time.Time `db:"updated_at"`
}

// sessionWithUser is the join used on every authenticated request.
type sessionWithUser struct {
	SessionID        string    `db:"session_id"`
	SessionToken     string    `db:"session_token"`
	SessionExpiresAt time.Time `db:"session_expires_at"`
	SessionUpdatedAt time.Time `db:"session_updated_at"`
	User
}

// Principal is what handlers read from the request context.
type Principal struct {
	ID        string
	Role      Role
	Email     string
	FullName  string
	SessionID string
}
