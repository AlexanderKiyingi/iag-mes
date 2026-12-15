package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func createWorkOrderWith(t *testing.T, body string) (*httptest.ResponseRecorder, bool) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/work-orders", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	reachedStore := false
	func() {
		defer func() {
			if recover() != nil {
				reachedStore = true
			}
		}()
		(&API{}).CreateWorkOrder(c)
	}()
	return w, reachedStore
}

// Work orders are maintenance's. The Production app's batch records
// (wo_type "production") are refused before anything is written.
func TestCreateWorkOrderRefusesProductionType(t *testing.T) {
	for _, typ := range []string{"production", "Production", " PRODUCTION "} {
		body := `{"title":"Roast 12","asset_tag":"R-1","wo_type":"` + typ + `","priority":"medium","status":"open"}`
		w, reached := createWorkOrderWith(t, body)
		if reached || w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "maintenance") {
			t.Fatalf("%q: want 409 naming maintenance before the store, got %d %s (store reached: %v)", typ, w.Code, w.Body.String(), reached)
		}
	}
}

func TestCreateWorkOrderStillTakesMaintenanceTypes(t *testing.T) {
	for _, typ := range []string{"breakdown", "preventive", "corrective", ""} {
		body := `{"title":"Belt","asset_tag":"R-1","wo_type":"` + typ + `","priority":"medium","status":"open"}`
		if _, reached := createWorkOrderWith(t, body); !reached {
			t.Fatalf("%q was refused before the store", typ)
		}
	}
}
