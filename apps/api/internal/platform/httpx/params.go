package httpx

import (
	"net/http"

	"github.com/abhyx/abhyx/apps/api/internal/platform/validate"
)

// UUIDParams validates that the named path parameters are UUIDs, replacing
// the per-route zod params schemas. Runs after auth and before authorization,
// matching the original middleware order.
func UUIDParams(names ...string) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c := validate.New()
			for _, n := range names {
				c.UUID(n, r.PathValue(n))
			}
			if err := c.Err(); err != nil {
				WriteError(w, r, err)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
