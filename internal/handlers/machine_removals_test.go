package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	authclient "github.com/alvor-technologies/iag-platform-go/authclient"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"iag-mes/backend/internal/ctxkeys"
	"iag-mes/backend/internal/db"
	appmw "iag-mes/backend/internal/middleware"
	"iag-mes/backend/internal/migrate"
	"iag-mes/backend/internal/store"
)

// A machine leaves the register only when a second person approves.
func TestMachineRemoval(t *testing.T) {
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
	if _, err := st.CreatePlant(ctx, store.Plant{Code: "mr-" + sfx, Name: "Coffee Park"}); err != nil {
		t.Fatal(err)
	}
	sec, err := st.CreateSection(ctx, "mr-"+sfx, store.Section{Code: "r1", Name: "Roastery", LineType: "roasting"})
	if err != nil {
		t.Fatal(err)
	}
	used, unused := "USED-"+sfx, "NEW-"+sfx
	for _, tag := range []string{used, unused} {
		if _, err := st.CreateAsset(ctx, sec.ID, store.Asset{Tag: tag, Name: "M " + tag, Category: "Other", Criticality: "C"}); err != nil {
			t.Fatal(err)
		}
	}
	job := "WO-" + uuid.NewString()[:8]
	if _, err := pool.Exec(ctx, `INSERT INTO mes_work_orders (num, title, asset_tag) VALUES ($1, 'Belt', $2)`, job, used); err != nil {
		t.Fatal(err)
	}

	api := &API{Store: st}
	claims := &authclient.Claims{}
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set(ctxkeys.Claims, claims) })
	r.POST("/assets/:tag/removal", api.RequestMachineRemoval)
	r.PATCH("/assets/:tag", api.PatchAsset)
	r.DELETE("/assets/:tag", api.DeleteAsset)
	r.GET("/machine-removals", api.MachineRemovals)
	r.POST("/machine-removals/:id/approve", appmw.RequireHolder(RemovalDecidePermission), api.decideRemoval(true))
	r.POST("/machine-removals/:id/refuse", appmw.RequireHolder(RemovalDecidePermission), api.decideRemoval(false))
	r.DELETE("/machine-removals/:id", api.WithdrawMachineRemoval)
	as := func(id string, perms ...string) {
		claims = &authclient.Claims{Name: id, Permissions: perms}
		claims.Subject = id
	}
	call := func(method, path, body string, want int, says string) string {
		t.Helper()
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, req)
		if w.Code != want || !strings.Contains(w.Body.String(), says) {
			t.Fatalf("%s %s: %d %s, want %d with %q", method, path, w.Code, w.Body.String(), want, says)
		}
		return w.Body.String()
	}
	request := func(tag string) string {
		t.Helper()
		var m store.MachineRemoval
		if err := json.Unmarshal([]byte(call("POST", "/assets/"+tag+"/removal", `{"reason":"Sold"}`, http.StatusCreated, "waiting")), &m); err != nil {
			t.Fatal(err)
		}
		return "/machine-removals/" + m.ID.String()
	}

	as("okello", RemovalDecidePermission)
	// The old ways out are closed.
	call("DELETE", "/assets/"+unused, "", http.StatusConflict, "second person")
	call("PATCH", "/assets/"+used, `{"status":"retired"}`, http.StatusConflict, "second person")
	// A reason is needed, and the machine must be out of use.
	call("POST", "/assets/"+unused+"/removal", `{}`, http.StatusBadRequest, "say why")
	call("POST", "/assets/"+used+"/removal", `{"reason":"Sold"}`, http.StatusConflict, "1 open work order")
	if _, err := pool.Exec(ctx, `UPDATE mes_work_orders SET status = 'completed' WHERE num = $1`, job); err != nil {
		t.Fatal(err)
	}

	id := request(used)
	call("POST", "/assets/"+used+"/removal", `{"reason":"Sold"}`, http.StatusConflict, "already waiting")
	call("GET", "/machine-removals?status=waiting&tag="+used, "", http.StatusOK, `"may_decide":false`)
	call("POST", id+"/approve", "", http.StatusConflict, "someone other")
	as("nakato")
	call("POST", id+"/approve", "", http.StatusForbidden, "")
	as("nakato", RemovalDecidePermission)
	call("GET", "/machine-removals?status=waiting&tag="+used, "", http.StatusOK, `"may_decide":true`)
	call("POST", id+"/refuse", `{}`, http.StatusBadRequest, "say why")
	call("POST", id+"/refuse", `{"note":"Still needed"}`, http.StatusOK, "refused")
	if m, err := st.GetAssetByTag(ctx, used); err != nil || m.Status == "retired" {
		t.Fatalf("a refused machine: %+v %v", m, err)
	}

	// Used: kept as retired. Never used: deleted, and the request stays.
	as("okello")
	id = request(used)
	never := request(unused)
	as("nakato", RemovalDecidePermission)
	// Work that came up while the request waited stops it.
	if _, err := pool.Exec(ctx, `UPDATE mes_work_orders SET status = 'open' WHERE num = $1`, job); err != nil {
		t.Fatal(err)
	}
	call("POST", id+"/approve", "", http.StatusConflict, "1 open work order")
	if _, err := pool.Exec(ctx, `UPDATE mes_work_orders SET status = 'completed' WHERE num = $1`, job); err != nil {
		t.Fatal(err)
	}
	call("POST", id+"/approve", "", http.StatusOK, `"outcome":"retired"`)
	call("POST", id+"/approve", "", http.StatusConflict, "already approved")
	call("POST", never+"/approve", `{"note":"ok"}`, http.StatusOK, `"outcome":"deleted"`)
	if m, err := st.GetAssetByTag(ctx, used); err != nil || m.Status != "retired" {
		t.Fatalf("used machine: %+v %v", m, err)
	}
	if _, err := st.GetAssetByTag(ctx, unused); err == nil {
		t.Fatal("unused machine is still there")
	}
	call("GET", "/machine-removals?tag="+unused, "", http.StatusOK, `"decided_by":"nakato"`)
	// A retired machine can still be edited and brought back.
	call("PATCH", "/assets/"+used, `{"status":"retired","name":"Old one"}`, http.StatusOK, "Old one")
	call("PATCH", "/assets/"+used, `{"status":"idle"}`, http.StatusOK, "idle")

	id = request(used)
	call("DELETE", id, "", http.StatusNoContent, "")
	call("DELETE", id, "", http.StatusConflict, "already withdrawn")
}
