package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// PMTemplatePatch is what may change on a template after it is created. The
// code is the template's business key and stays fixed; schedules point at the
// row by id, so renaming or re-timing a template carries every schedule on it.
type PMTemplatePatch struct {
	Name          *string        `json:"name"`
	AssetCategory *string        `json:"asset_category"`
	Checklist     []any          `json:"checklist"`
	IntervalDays  *int           `json:"interval_days"`
	Attrs         map[string]any `json:"attrs"`
}

// PMSchedulePatch moves a schedule's next due date. Status follows the date —
// a schedule moved into the future is scheduled again, one moved into the past
// is overdue — because SyncPMScheduleStatuses only ever flips scheduled to
// overdue and nothing else would bring it back.
type PMSchedulePatch struct {
	NextDueAt *time.Time `json:"next_due_at"`
	// Paused stops the schedule raising jobs until it is set back to false.
	Paused *bool `json:"paused"`
	// Attrs is who the job goes to: team_id or assignee, both empty for the
	// procedure's usual team.
	Attrs map[string]any `json:"attrs"`
}

func (s *Store) PatchPMTemplate(ctx context.Context, id uuid.UUID, patch PMTemplatePatch) (*PMTemplate, error) {
	if patch.Attrs != nil {
		if err := NormalizeTemplateParts(patch.Attrs); err != nil {
			return nil, err
		}
		if err := normalizeIncludes(patch.Attrs); err != nil {
			return nil, err
		}
		if err := s.ResolveTeam(ctx, patch.Attrs); err != nil {
			return nil, err
		}
	}
	var t PMTemplate
	var checklist, attrs []byte
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	err = tx.QueryRow(ctx, `
		SELECT id, code, name, asset_category, checklist, interval_days, attrs
		FROM mes_pm_templates WHERE id = $1 FOR UPDATE`, id).Scan(
		&t.ID, &t.Code, &t.Name, &t.AssetCategory, &checklist, &t.IntervalDays, &attrs)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(checklist, &t.Checklist)
	t.Attrs = scanAttrs(attrs)

	if patch.Name != nil {
		t.Name = strings.TrimSpace(*patch.Name)
	}
	if patch.AssetCategory != nil {
		t.AssetCategory = strings.TrimSpace(*patch.AssetCategory)
	}
	if patch.Checklist != nil {
		t.Checklist = patch.Checklist
	}
	if patch.IntervalDays != nil {
		t.IntervalDays = *patch.IntervalDays
	}
	// Merged key by key, as PatchWorkOrder does: a client that sends one key
	// must not wipe the others.
	if patch.Attrs != nil {
		if t.Attrs == nil {
			t.Attrs = map[string]any{}
		}
		for k, v := range patch.Attrs {
			t.Attrs[k] = v
		}
	}

	if err := checkTemplate(t); err != nil {
		return nil, err
	}
	if patch.AssetCategory != nil || patch.Attrs["kind"] != nil {
		if err := checkTemplateChange(ctx, tx, t); err != nil {
			return nil, err
		}
	}
	if err := checkIncludes(ctx, tx, t); err != nil {
		return nil, err
	}
	checklist, _ = json.Marshal(t.Checklist)
	attrs, _ = json.Marshal(t.Attrs)
	err = tx.QueryRow(ctx, `
		UPDATE mes_pm_templates
		SET name=$2, asset_category=$3, checklist=$4::jsonb, interval_days=$5, attrs=$6::jsonb, updated_at=NOW()
		WHERE id=$1
		RETURNING id, code, name, asset_category, checklist, interval_days, attrs`,
		id, t.Name, t.AssetCategory, checklist, t.IntervalDays, attrs).Scan(
		&t.ID, &t.Code, &t.Name, &t.AssetCategory, &checklist, &t.IntervalDays, &attrs)
	if err != nil {
		return nil, err
	}
	// Its schedules lose their date when it goes to running hours alone, and get
	// one when days are added.
	if _, err := tx.Exec(ctx, `
		UPDATE mes_pm_schedules SET updated_at = NOW(),
		       next_due_at = CASE WHEN $2 > 0 THEN GREATEST(COALESCE(last_done_at, NOW()) + make_interval(days => $2), NOW()) END
		WHERE template_id = $1 AND (next_due_at IS NULL) = ($2 > 0)`, id, t.IntervalDays); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	_ = json.Unmarshal(checklist, &t.Checklist)
	t.Attrs = scanAttrs(attrs)
	return &t, nil
}

func (s *Store) PatchPMSchedule(ctx context.Context, id uuid.UUID, patch PMSchedulePatch) (*PMSchedule, error) {
	if patch.Attrs == nil {
		patch.Attrs = map[string]any{}
	}
	if err := s.ResolveTeam(ctx, patch.Attrs); err != nil {
		return nil, err
	}
	attrs, err := json.Marshal(patch.Attrs)
	if err != nil {
		return nil, err
	}
	if patch.NextDueAt != nil {
		var days int
		err := s.pool.QueryRow(ctx, `
			SELECT t.interval_days FROM mes_pm_schedules s JOIN mes_pm_templates t ON t.id = s.template_id WHERE s.id = $1`, id).Scan(&days)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		if err != nil {
			return nil, err
		}
		if days == 0 {
			return nil, fmt.Errorf("%w: this service is due by running hours, so it has no date", ErrBadInput)
		}
	}
	sch, err := scanPMSchedule(s.pool.QueryRow(ctx, `
		UPDATE mes_pm_schedules
		SET next_due_at = COALESCE($2::timestamptz, next_due_at),
		    status = CASE
		        WHEN $2::timestamptz IS NULL THEN status
		        WHEN $2::timestamptz < NOW() - INTERVAL '1 day' THEN 'overdue'
		        ELSE 'scheduled'
		    END,
		    paused_at = CASE
		        WHEN $3::boolean IS NULL THEN paused_at
		        WHEN $3::boolean THEN COALESCE(paused_at, NOW())
		    END,
		    attrs = attrs || $4::jsonb,
		    updated_at = NOW()
		WHERE id = $1
		RETURNING `+pmScheduleColumns, id, patch.NextDueAt, patch.Paused, attrs))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return sch, nil
}
