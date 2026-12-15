package clients

import (
	"context"
	"fmt"
	"net/url"
	"strings"
)

// ERP is HR (iag-erp). MES only reads from it: the department roster, and
// the people directory maintenance claims technicians from.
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

// SearchPeople reads HR's people directory: working people in any
// department, matching q, or one exact employee number. No personal fields.
func (c *ERP) SearchPeople(ctx context.Context, q, employeeNo string, limit int) ([]map[string]any, error) {
	var out struct {
		Items []map[string]any `json:"items"`
	}
	v := url.Values{}
	if q = strings.TrimSpace(q); q != "" {
		v.Set("q", q)
	}
	if employeeNo = strings.TrimSpace(employeeNo); employeeNo != "" {
		v.Set("employee_no", employeeNo)
	}
	if limit > 0 {
		v.Set("limit", fmt.Sprint(limit))
	}
	if _, _, err := c.doJSON(ctx, "GET", "/api/v1/people-directory?"+v.Encode(), nil, &out); err != nil {
		return nil, err
	}
	return out.Items, nil
}
