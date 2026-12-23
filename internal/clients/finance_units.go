package clients

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	platformserviceauth "github.com/alvor-technologies/iag-platform-go/serviceauth"
	"github.com/alvor-technologies/iag-platform-go/uom"
)

// StartUnitRefresh keeps the live unit catalogue in step with Finance's units
// table: it loads GET {financeURL}/v1/units at start and then every `every`,
// and keeps the last good list when Finance cannot be reached. An empty
// financeURL does nothing, so the compiled-in list is all this service uses.
// It blocks until ctx ends; run it in a goroutine.
func StartUnitRefresh(ctx context.Context, financeURL, tokenURL, clientID, clientSecret string, every time.Duration, log *slog.Logger) {
	financeURL = strings.TrimRight(strings.TrimSpace(financeURL), "/")
	if financeURL == "" {
		return
	}
	var token uom.TokenFunc
	if tokenURL != "" && clientID != "" && clientSecret != "" {
		auth := platformserviceauth.NewClient(platformserviceauth.Options{
			TokenURL:     tokenURL,
			ClientID:     clientID,
			ClientSecret: clientSecret,
			Audience:     "iag.finance",
		})
		token = auth.Token
	}
	hc := &http.Client{Timeout: 15 * time.Second}
	uom.RunRefresher(ctx, every, func(c context.Context) ([]uom.Unit, map[string]string, error) {
		return uom.FetchFinanceUnits(c, hc, financeURL, token)
	}, log)
}
