package clients

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
)

func TestFinanceAssetsReadsEveryPageAndFindsOne(t *testing.T) {
	const total = 450
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/fixed-assets/options" {
			http.NotFound(w, r)
			return
		}
		q := r.URL.Query()
		items := []FixedAsset{}
		if ref := q.Get("ref"); ref != "" {
			if ref == "ME B/7" {
				items = append(items, FixedAsset{AssetRef: ref, Status: "active"})
			}
		} else {
			limit, _ := strconv.Atoi(q.Get("limit"))
			offset, _ := strconv.Atoi(q.Get("offset"))
			for i := offset; i < total && i < offset+limit; i++ {
				items = append(items, FixedAsset{AssetRef: strconv.Itoa(i)})
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
	}))
	defer srv.Close()
	c := NewFinance(srv.URL, "", "", "")
	all, err := c.ListFixedAssets(context.Background())
	if err != nil || len(all) != total {
		t.Fatalf("got %d assets, %v", len(all), err)
	}
	if one, err := c.GetFixedAsset(context.Background(), "ME B/7"); err != nil || one == nil || one.Status != "active" {
		t.Fatalf("one: %+v %v", one, err)
	}
	if none, err := c.GetFixedAsset(context.Background(), "NOPE"); err != nil || none != nil {
		t.Fatalf("unknown: %+v %v", none, err)
	}
	if NewFinance("", "", "", "").Enabled() {
		t.Fatal("enabled without an address")
	}
}
