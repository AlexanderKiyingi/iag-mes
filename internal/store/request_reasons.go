package store

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// RequestReason is why a maintenance request is raised (migration 037). The
// code is fixed once made: requests keep it.
type RequestReason struct {
	Code      string    `json:"code"`
	Label     string    `json:"label"`
	Active    bool      `json:"active"`
	UpdatedBy string    `json:"updated_by,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

// RequestReasonInput is a new reason, or a change to one: what is not sent stays.
type RequestReasonInput struct {
	Code   string  `json:"code"`
	Label  *string `json:"label"`
	Active *bool   `json:"active"`
}

var reasonCode = regexp.MustCompile(`^[A-Z0-9][A-Z0-9-]{1,11}$`)

func cleanReasonCode(v string) string { return strings.ToUpper(strings.TrimSpace(v)) }

// ListRequestReasons lists every reason, those in use first.
func (s *Store) ListRequestReasons(ctx context.Context) ([]RequestReason, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT code, label, active, updated_by, updated_at FROM mes_request_reasons
		ORDER BY active DESC, sort, lower(label)`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[RequestReason])
}

// SaveRequestReason makes a reason (code empty) or changes the one named.
func (s *Store) SaveRequestReason(ctx context.Context, code string, in RequestReasonInput, by string) (*RequestReason, error) {
	if in.Label != nil {
		l := strings.TrimSpace(*in.Label)
		in.Label = &l
	}
	if (code == "" && in.Label == nil) || (in.Label != nil && (*in.Label == "" || len(*in.Label) > 120)) {
		return nil, fmt.Errorf("%w: say the reason in 1–120 characters", ErrBadInput)
	}
	const back = ` RETURNING code, label, active, updated_by, updated_at`
	var r RequestReason
	var err error
	if code == "" {
		in.Code = cleanReasonCode(in.Code)
		if !reasonCode.MatchString(in.Code) {
			return nil, fmt.Errorf("%w: a code is 2–12 letters, numbers or dashes", ErrBadInput)
		}
		err = s.pool.QueryRow(ctx, `
			INSERT INTO mes_request_reasons (code, label, active, updated_by) VALUES ($1, $2, COALESCE($3, TRUE), $4)`+back,
			in.Code, in.Label, in.Active, by).Scan(&r.Code, &r.Label, &r.Active, &r.UpdatedBy, &r.UpdatedAt)
	} else {
		err = s.pool.QueryRow(ctx, `
			UPDATE mes_request_reasons SET label = COALESCE($2, label), active = COALESCE($3, active), updated_by = $4, updated_at = NOW()
			WHERE code = $1`+back,
			cleanReasonCode(code), in.Label, in.Active, by).Scan(&r.Code, &r.Label, &r.Active, &r.UpdatedBy, &r.UpdatedAt)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if key, taken := IsUniqueViolation(err); taken {
		if strings.Contains(key, "label") {
			return nil, fmt.Errorf("%w: %s is already on the list", ErrConflict, *in.Label)
		}
		return nil, fmt.Errorf("%w: the code %s is already used", ErrConflict, in.Code)
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// requestReason finds the reason a request names. One switched off since the
// form was opened (or kept on a device while offline) still counts.
func (s *Store) requestReason(ctx context.Context, code string) (RequestReason, error) {
	r := RequestReason{Code: cleanReasonCode(code)}
	err := s.pool.QueryRow(ctx, `SELECT label FROM mes_request_reasons WHERE code = $1`, r.Code).Scan(&r.Label)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, fmt.Errorf("%w: pick a reason from the list", ErrBadInput)
	}
	return r, err
}
