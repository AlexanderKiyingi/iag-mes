package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"iag-mes/backend/internal/db"
	"iag-mes/backend/internal/migrate"
	"iag-mes/backend/internal/store"
)

type fakeStores struct {
	list []store.Department
	err  error
}

func (f fakeStores) Departments(context.Context) ([]store.Department, error) { return f.list, f.err }

func TestInstallDepartmentsSetting(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := db.NewPool(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := migrate.Up(ctx, pool); err != nil {
		t.Fatal(err)
	}
	clear := func() { _, _ = pool.Exec(context.Background(), `DELETE FROM mes_install_departments`) }
	clear()
	defer clear()
	up := fakeStores{list: []store.Department{{Code: "MAINT", Name: "Maintenance"}, {Code: "PROD", Name: "Production"}}}
	down := fakeStores{err: errors.New("dial")}
	api := &API{Store: store.New(pool), StoresDepartments: up}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/s", api.GetInstallDepartments)
	r.PUT("/s", api.SetInstallDepartments)
	call := func(method, body string) (int, installDepartmentsView) {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, "/s", strings.NewReader(body)))
		var v installDepartmentsView
		_ = json.Unmarshal(w.Body.Bytes(), &v)
		return w.Code, v
	}
	if code, v := call("GET", ""); code != 200 || v.Source != "default" || len(v.Departments) != 0 || len(v.Options) != 2 {
		t.Fatalf("before anyone saves = %d %+v", code, v)
	}
	for body, want := range map[string]int{`{}`: 400, `{"departments":["NOPE"]}`: 400} {
		if code, _ := call("PUT", body); code != want {
			t.Fatalf("PUT %s = %d, want %d", body, code, want)
		}
	}
	code, v := call("PUT", `{"departments":["maint","MAINT"]}`)
	if code != 200 || v.Source != "settings" || len(v.Departments) != 1 || v.Departments[0] != (store.Department{Code: "MAINT", Name: "Maintenance"}) {
		t.Fatalf("save = %d %+v", code, v)
	}
	// Stores down: the setting still shows and can be turned off, not guessed at.
	api.StoresDepartments = down
	if code, v := call("GET", ""); code != 200 || v.Options != nil || len(v.Departments) != 1 {
		t.Fatalf("read while Stores is down = %d %+v", code, v)
	}
	if code, _ := call("PUT", `{"departments":["PROD"]}`); code != http.StatusBadGateway {
		t.Fatalf("save while Stores is down = %d", code)
	}
	if code, v := call("PUT", `{"departments":[]}`); code != 200 || v.Source != "settings" || len(v.Departments) != 0 {
		t.Fatalf("off = %d %+v", code, v)
	}
}
