package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/alvor-technologies/iag-platform-go/authclient"
	"github.com/gin-gonic/gin"

	"iag-mes/backend/internal/ctxkeys"
)

func TestRequireHolder(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const code = "finance.delete_factory"
	cases := []struct {
		name   string
		claims *authclient.Claims
		strict bool
		want   int
	}{
		{"finance holder", &authclient.Claims{Permissions: []string{code}}, true, http.StatusNoContent},
		{"superuser", &authclient.Claims{IsSuperuser: true}, true, http.StatusNoContent},
		{"maintenance with change_plant", &authclient.Claims{Permissions: []string{"mes.change_plant"}}, true, http.StatusForbidden},
		{"staff is not enough", &authclient.Claims{IsStaff: true, Permissions: []string{"mes.change_plant"}}, true, http.StatusForbidden},
		{"empty permission list, lenient mode", &authclient.Claims{}, false, http.StatusForbidden},
		{"no claims, lenient mode", nil, false, http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := gin.New()
			r.Use(func(c *gin.Context) {
				if tc.claims != nil {
					c.Set(ctxkeys.Claims, tc.claims)
				}
				c.Set(strictRBACKey, tc.strict)
			})
			r.DELETE("/plants/:code", RequireHolder(code), func(c *gin.Context) { c.Status(http.StatusNoContent) })
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, "/plants/P1", nil))
			if w.Code != tc.want {
				t.Fatalf("got %d, want %d", w.Code, tc.want)
			}
		})
	}
}
