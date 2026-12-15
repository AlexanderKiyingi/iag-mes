package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

type fakeHR struct{ people []map[string]any }

func (f fakeHR) SearchPeople(context.Context, string, string, int) ([]map[string]any, error) {
	return f.people, nil
}

func callClaim(t *testing.T, api *API, h func(*API, *gin.Context), method, body string, params gin.Params) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(method, "/x", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Params = params
	h(api, c)
	return w
}

func TestTechnicianClaimsWithoutHRSay503(t *testing.T) {
	api := &API{}
	if w := callClaim(t, api, (*API).TechnicianCandidates, http.MethodGet, "", nil); w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "UPSTREAM_ERP") {
		t.Fatalf("candidates: %d %s", w.Code, w.Body.String())
	}
	if w := callClaim(t, api, (*API).ClaimTechnician, http.MethodPost, `{"employee_no":"E-1"}`, nil); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("claim: %d %s", w.Code, w.Body.String())
	}
}

func TestClaimTechnicianChecksBeforeTheStore(t *testing.T) {
	// Store is nil: anything that reaches it panics, so these must answer first.
	api := &API{HR: fakeHR{}}
	if w := callClaim(t, api, (*API).ClaimTechnician, http.MethodPost, `{"employee_no":"  "}`, nil); w.Code != http.StatusBadRequest {
		t.Fatalf("blank number: %d", w.Code)
	}
	if w := callClaim(t, api, (*API).ClaimTechnician, http.MethodPost, `{"employee_no":"E-404"}`, nil); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "E-404") {
		t.Fatalf("unknown employee: %d %s", w.Code, w.Body.String())
	}
	if w := callClaim(t, api, (*API).ReleaseTechnician, http.MethodPost, "", gin.Params{{Key: "id", Value: "not-a-uuid"}}); w.Code != http.StatusBadRequest {
		t.Fatalf("release bad id: %d", w.Code)
	}
}
