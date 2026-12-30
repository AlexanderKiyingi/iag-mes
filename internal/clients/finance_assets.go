package clients

import (
	"context"
	"fmt"
	"net/url"
)

// Finance reads Finance's fixed-asset list. MES never writes to it, and the
// list carries no cost.
type Finance struct {
	baseClient
}

func NewFinance(baseURL, tokenURL, clientID, clientSecret string) *Finance {
	return &Finance{baseClient: newBase(baseURL, tokenURL, clientID, clientSecret, "iag.finance")}
}

func (c *Finance) Enabled() bool { return c != nil && c.enabled() }

// FixedAsset is one asset as Finance lists it for other tools.
type FixedAsset struct {
	AssetRef    string `json:"assetRef"`
	Description string `json:"description"`
	Category    string `json:"category"`
	Status      string `json:"status"`
}

const financeAssetPage = 200

func (c *Finance) assetOptions(ctx context.Context, q url.Values) ([]FixedAsset, error) {
	var out struct {
		Items []FixedAsset `json:"items"`
	}
	_, _, err := c.doJSON(ctx, "GET", "/v1/fixed-assets/options?"+q.Encode(), nil, &out)
	return out.Items, err
}

// ListFixedAssets reads every asset still held.
func (c *Finance) ListFixedAssets(ctx context.Context) ([]FixedAsset, error) {
	var all []FixedAsset
	// 100 pages is 20,000 assets; past that something is answering wrongly.
	for page := 0; page < 100; page++ {
		items, err := c.assetOptions(ctx, url.Values{
			"limit": {fmt.Sprint(financeAssetPage)}, "offset": {fmt.Sprint(page * financeAssetPage)},
		})
		if err != nil {
			return nil, err
		}
		all = append(all, items...)
		if len(items) < financeAssetPage {
			return all, nil
		}
	}
	return nil, fmt.Errorf("finance's asset list did not end after %d assets", len(all))
}

// GetFixedAsset reads one asset in any status; nil when Finance has none.
func (c *Finance) GetFixedAsset(ctx context.Context, ref string) (*FixedAsset, error) {
	items, err := c.assetOptions(ctx, url.Values{"ref": {ref}})
	if err != nil {
		return nil, err
	}
	for i := range items {
		if items[i].AssetRef == ref {
			return &items[i], nil
		}
	}
	return nil, nil
}
