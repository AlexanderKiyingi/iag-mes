package middleware

import (
	"net/http"

	"github.com/alvor-technologies/iag-platform-go/apierr"
	"github.com/gin-gonic/gin"
)

// RequireHolder admits only superusers and callers whose token carries code.
//
// It is stricter than RequirePermission on purpose, for actions another tool
// owns: staff accounts are not waved through, and a token with no claims or no
// permission list is refused even when strict RBAC is off. Used where the
// permission belongs to a different service, such as finance.delete_factory on
// MES's factory delete: factories are shared master data that only Finance may
// remove.
func RequireHolder(code string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if claims, ok := PlatformClaims(c); ok && (claims.IsSuperuser || claims.HasPermission(code)) {
			c.Next()
			return
		}
		apierr.WriteWith(c, http.StatusForbidden, apierr.CodeForbidden,
			"permission denied: "+code, gin.H{"required_permission": code})
	}
}
