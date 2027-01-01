package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"iag-mes/backend/internal/db"
	"iag-mes/backend/internal/migrate"
	"iag-mes/backend/internal/store"
)

// Approvals, signatures and completion cannot be written by raising or editing
// a work order, and a schedule is paused with its own field.
func TestWorkOrderEditsOverHTTP(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := db.NewPool(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := migrate.Up(ctx, pool); err != nil {
		t.Fatal(err)
	}
	st := store.New(pool)
	sfx := uuid.NewString()[:6]
	if _, err := st.CreatePlant(ctx, store.Plant{Code: "he-" + sfx, Name: sfx}); err != nil {
		t.Fatal(err)
	}
	sec, err := st.CreateSection(ctx, "he-"+sfx, store.Section{Code: "a", Name: "A", LineType: "general"})
	if err != nil {
		t.Fatal(err)
	}
	tag := "HE-" + sfx
	if _, err := st.CreateAsset(ctx, sec.ID, store.Asset{Tag: tag, Name: "M", Category: "roaster"}); err != nil {
		t.Fatal(err)
	}

	gin.SetMode(gin.TestMode)
	api := &API{Store: st}
	r := gin.New()
	r.POST("/work-orders", api.CreateWorkOrder)
	r.PATCH("/work-orders/:num", api.PatchWorkOrder)
	r.PATCH("/pm-schedules/:id", api.PatchPMSchedule)
	call := func(method, path, body string, want int) map[string]any {
		t.Helper()
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s %s %s: %d %s", method, path, body, w.Code, w.Body)
		}
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return out
	}

	// A reported problem is decided with its plan, as the form sends it.
	r.POST("/fault-reports", api.CreateFaultReport)
	r.POST("/fault-reports/:id/convert", api.ConvertFaultReport)
	limit := 500000.0
	if _, err := st.UpdatePlant(ctx, "he-"+sfx, store.PlantPatch{ApprovalThreshold: &limit}); err != nil {
		t.Fatal(err)
	}
	report := call("POST", "/fault-reports", `{"asset_tag":"`+tag+`","title":"Belt","attachments":[{"id":"ph","name":"a.jpg"}]}`, 201)
	convert := "/fault-reports/" + report["id"].(string) + "/convert"
	call("POST", convert, `{"attrs":{"approval":{"state":"approved"}}}`, 400)
	decided := call("POST", convert, `{"title":"Change it","wo_type":"corrective","due_at":"2027-01-05T00:00:00Z","attrs":{"estimatedCost":"600000","safety":"Hot"}}`, 201)
	wo := decided["work_order"].(map[string]any)
	got := wo["attrs"].(map[string]any)
	if wo["wo_type"] != "corrective" || got["safety"] != "Hot" || got["attachments"] == nil || got["approval"].(map[string]any)["state"] != "pending" {
		t.Fatalf("decided: %v", wo)
	}

	job := `{"title":"Job","asset_tag":"` + tag + `","wo_type":"inspection"`
	call(http.MethodPost, "/work-orders", job+`,"status":"completed"}`, http.StatusBadRequest)
	call(http.MethodPost, "/work-orders", job+`,"attrs":{"approval":{"state":"approved"}}}`, http.StatusBadRequest)
	num, _ := call(http.MethodPost, "/work-orders", job+`}`, http.StatusCreated)["num"].(string)
	call(http.MethodPatch, "/work-orders/"+num, `{"attrs":{"signoff":{"supervisor":{"by":"me"}}}}`, http.StatusBadRequest)
	call(http.MethodPatch, "/work-orders/"+num, `{"attrs":{"description":"x"}}`, http.StatusOK)

	tpl, err := st.CreatePMTemplate(ctx, store.PMTemplate{Code: "HE-" + sfx, Name: "S", IntervalDays: 30})
	if err != nil {
		t.Fatal(err)
	}
	sch, err := st.CreatePMSchedule(ctx, store.PMSchedule{TemplateID: tpl.ID, AssetTag: tag})
	if err != nil {
		t.Fatal(err)
	}
	path := "/pm-schedules/" + sch.ID.String()
	call(http.MethodPatch, path, `{}`, http.StatusBadRequest)
	if call(http.MethodPatch, path, `{"paused":true}`, http.StatusOK)["paused_at"] == nil {
		t.Fatal("not paused")
	}
	if call(http.MethodPatch, path, `{"paused":false}`, http.StatusOK)["paused_at"] != nil {
		t.Fatal("not resumed")
	}
}
