package clients

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alvor-technologies/iag-platform-go/uom"
)

func TestStartUnitRefreshAppliesFinanceList(t *testing.T) {
	t.Cleanup(func() { uom.Apply(nil, nil) })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/units" || r.URL.Query().Get("include_retired") != "true" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"units":[{"code":"ppb","name":"Parts per billion","symbol":"ppb","family":"ratio","to_ref":0.0000001,"decimals":2,"active":true}],"aliases":{"parts per billion":"ppb"}}`))
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		StartUnitRefresh(ctx, srv.URL+"/", "", "", "", time.Hour, slog.New(slog.NewTextHandler(io.Discard, nil)))
		close(done)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if code, ok := uom.Default().Canonical("Parts per Billion"); ok && code == "ppb" {
			cancel()
			<-done
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	t.Fatal("finance's ppb unit was not applied")
}

func TestStartUnitRefreshUnsetURLIsNoop(t *testing.T) {
	before := uom.Default()
	StartUnitRefresh(context.Background(), "  ", "", "", "", time.Hour, nil) // returns immediately
	if uom.Default() != before {
		t.Fatal("catalogue changed with no finance URL")
	}
}
