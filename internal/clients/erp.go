package clients

import (
	"context"
	"fmt"
	"net/url"
	"strings"
)

// ERP is HR (iag-erp). MES only reads HR's department roster from it.
type ERP struct {
	baseClient
}

func NewERP(baseURL, tokenURL, clientID, clientSecret string) *ERP {
	return &ERP{baseClient: newBase(baseURL, tokenURL, clientID, clientSecret, "iag.erp")}
}

func (c *ERP) Enabled() bool { return c != nil && c.enabled() }

// ListDepartmentRoster reads one page of HR's people in the given
// departments: no personal fields, leavers included. The route admits a
// service token on HR's ERP_SERVICE_CALLERS list.
func (c *ERP) ListDepartmentRoster(ctx context.Context, departments []string, limit, offset int) ([]map[string]any, error) {
	var out struct {
		Items []map[string]any `json:"items"`
	}
	path := fmt.Sprintf("/api/v1/department-roster?department=%s&limit=%d&offset=%d",
		url.QueryEscape(strings.Join(departments, ",")), limit, offset)
	if _, _, err := c.doJSON(ctx, "GET", path, nil, &out); err != nil {
		return nil, err
	}
	return out.Items, nil
}
