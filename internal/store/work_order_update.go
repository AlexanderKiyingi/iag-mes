package store

// Every change to a work order goes through updateWorkOrder: it locks the row,
// so two people ticking steps at once both keep their ticks, and a job reaches
// completed or cancelled the same way whichever route moved it there.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"iag-mes/backend/internal/events"
)

// errUnchanged ends updateWorkOrder without writing.
var errUnchanged = errors.New("unchanged")

// DecisionAttrs are written only by the routes that check who may write them.
var DecisionAttrs = []string{"approval", "signoff", "handover", "failure", "checklist_results", "service_skipped", "received", "sent_back", "includes"}

// CheckDecisionAttrs refuses an edit that changes a decision. Sending the
// stored value back unchanged is allowed.
func CheckDecisionAttrs(stored, sent map[string]any) error {
	for _, k := range DecisionAttrs {
		if v, ok := sent[k]; ok && !reflect.DeepEqual(v, stored[k]) {
			return fmt.Errorf("%w: %s is recorded with its own action, not by editing the work order",
				ErrBadInput, strings.ReplaceAll(k, "_", " "))
		}
	}
	return nil
}

func finished(status string) bool { return status == "completed" || status == "cancelled" }

// updateWorkOrder applies the patch build returns for the locked work order.
// build must not use the pool: the row stays locked until it returns.
func (s *Store) updateWorkOrder(ctx context.Context, num string, build func(*WorkOrder) (WorkOrderPatch, error)) (*WorkOrder, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	wo, err := scanWorkOrderRow(tx.QueryRow(ctx, `
		SELECT id, num, title, asset_tag, wo_type, priority, status, assignee, due_at, completed_at, attrs, created_at, updated_at
		FROM mes_work_orders WHERE num = $1 FOR UPDATE`, num))
	if err != nil {
		return nil, err
	}
	var scheduleID *uuid.UUID
	if err := tx.QueryRow(ctx, `SELECT pm_schedule_id FROM mes_work_orders WHERE id = $1`, wo.ID).Scan(&scheduleID); err != nil {
		return nil, err
	}
	patch, err := build(wo)
	if errors.Is(err, errUnchanged) {
		return wo, nil
	}
	if err != nil {
		return nil, err
	}

	prior := wo.Status
	priorAssignee := ""
	if wo.Assignee != nil {
		priorAssignee = *wo.Assignee
	}
	// A reopened job that is completed again has already moved its schedule on.
	doneBefore := wo.CompletedAt != nil
	if patch.Title != nil {
		wo.Title = *patch.Title
	}
	if patch.Priority != nil {
		wo.Priority = *patch.Priority
	}
	if patch.Status != nil {
		wo.Status = *patch.Status
	}
	if patch.Assignee != nil {
		wo.Assignee = patch.Assignee
	}
	if patch.DueAt != nil {
		wo.DueAt = patch.DueAt
	} else if patch.ClearDueAt {
		wo.DueAt = nil
	}
	if wo.Attrs == nil {
		wo.Attrs = map[string]any{}
	}
	if patch.Checklist != nil {
		wo.Attrs["checklist"] = patch.Checklist
	}
	estimateBefore := estimatedCostOf(wo.Attrs)
	teamBefore := teamIDOf(wo.Attrs)
	for k, v := range patch.Attrs {
		wo.Attrs[k] = v
	}

	approvalRequested := false
	if estimatedCostOf(wo.Attrs) > estimateBefore && !finished(prior) && wo.Status != "cancelled" {
		approvalRequested = reapplyApprovalRule(ctx, tx, wo, patch.EditedBy)
	}

	completing := wo.Status == "completed" && prior != "completed"
	cancelling := wo.Status == "cancelled" && prior != "cancelled"
	switch {
	case completing:
		if prior == "cancelled" {
			return nil, fmt.Errorf("%w: work order %s is cancelled; reopen it before completing it", ErrConflict, num)
		}
		if err := CheckCompletion(wo); err != nil {
			return nil, err
		}
		now := time.Now().UTC()
		wo.CompletedAt = &now
	case wo.Status == "in_progress" && prior != "in_progress":
		if err := CheckStart(wo); err != nil {
			return nil, err
		}
	}

	if patch.inTx != nil {
		if err := patch.inTx(ctx, tx, wo); err != nil {
			return nil, err
		}
	}
	attrs, _ := json.Marshal(wo.Attrs)
	wo, err = scanWorkOrderRow(tx.QueryRow(ctx, `
		UPDATE mes_work_orders
		SET title=$2, priority=$3, status=$4, assignee=$5, due_at=$6, completed_at=$7, attrs=$8::jsonb, updated_at=NOW()
		WHERE num=$1
		RETURNING id, num, title, asset_tag, wo_type, priority, status, assignee, due_at, completed_at, attrs, created_at, updated_at`,
		num, wo.Title, wo.Priority, wo.Status, wo.Assignee, wo.DueAt, wo.CompletedAt, attrs))
	if err != nil {
		return nil, err
	}
	wo.ApprovalRequested = approvalRequested
	if completing {
		if scheduleID != nil && !doneBefore {
			skipped, _ := wo.Attrs["service_skipped"].(bool)
			if err := advanceSchedule(ctx, tx, *scheduleID, skipped, false); err != nil {
				return nil, err
			}
			if err := advanceIncluded(ctx, tx, wo, *scheduleID); err != nil {
				return nil, err
			}
		}
		if s.bus != nil {
			if err := s.bus.PublishTx(ctx, tx, events.TypeWorkOrderDone, map[string]any{
				"work_order_num": num,
				"asset_tag":      wo.AssetTag,
				"timestamp":      wo.CompletedAt.Format(time.RFC3339),
			}, wo.AssetTag); err != nil {
				return nil, err
			}
		}
	}
	if cancelling {
		if err := releaseFaultReport(ctx, tx, num); err != nil {
			return nil, err
		}
	} else if prior == "cancelled" && !finished(wo.Status) {
		if err := retakeFaultReport(ctx, tx, num); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	if wo.Assignee != nil && *wo.Assignee != "" && !strings.EqualFold(*wo.Assignee, priorAssignee) &&
		!strings.EqualFold(*wo.Assignee, patch.EditedBy) { // nobody needs telling what they just did
		s.NotifyAssigned(ctx, wo)
	}
	if teamIDOf(wo.Attrs) != teamBefore {
		s.NotifyTeam(ctx, wo)
	}
	if completing {
		// A job raised from a fault report closes the report and its stop.
		s.completeFaultReport(ctx, wo)
		// Installation raises commissioning; commissioning puts the machine in
		// service (installation.go).
		s.afterInstallationWork(ctx, wo)
	}
	if cancelling && scheduleID != nil && !doneBefore {
		s.skipService(ctx, *scheduleID, num)
	}
	return wo, nil
}

// PatchWorkOrder is an ordinary edit. Decisions have their own routes.
func (s *Store) PatchWorkOrder(ctx context.Context, num string, patch WorkOrderPatch) (*WorkOrder, error) {
	return s.updateWorkOrder(ctx, num, func(wo *WorkOrder) (WorkOrderPatch, error) {
		return patch, CheckDecisionAttrs(wo.Attrs, patch.Attrs)
	})
}

// CompleteWorkOrder finishes a job. Completing a finished one again changes
// nothing, so a repeated click or a resent request is safe.
func (s *Store) CompleteWorkOrder(ctx context.Context, num string) (*WorkOrder, error) {
	return s.updateWorkOrder(ctx, num, func(wo *WorkOrder) (WorkOrderPatch, error) {
		if wo.Status == "completed" {
			return WorkOrderPatch{}, errUnchanged
		}
		done := "completed"
		return WorkOrderPatch{Status: &done}, nil
	})
}

// releaseFaultReport hands a report back for a decision when its job is
// cancelled. A stop it opened stays open: cancelling the job does not start the
// machine. Rejecting the report ends the stop.
func releaseFaultReport(ctx context.Context, tx pgx.Tx, num string) error {
	_, err := tx.Exec(ctx, `
		UPDATE mes_alerts SET status = 'ack',
		       attrs = (attrs - 'work_order') || jsonb_build_object('previous_work_order', $2::text)
		WHERE attrs->>'kind' = $1 AND attrs->>'work_order' = $2 AND status = 'investigating'`, FaultReportKind, num)
	return err
}

// retakeFaultReport links the report again when its cancelled job is reopened,
// unless it was decided or given to another job meanwhile.
func retakeFaultReport(ctx context.Context, tx pgx.Tx, num string) error {
	_, err := tx.Exec(ctx, `
		UPDATE mes_alerts SET status = 'investigating',
		       attrs = (attrs - 'previous_work_order') || jsonb_build_object('work_order', $2::text)
		WHERE attrs->>'kind' = $1 AND attrs->>'previous_work_order' = $2
		  AND status = 'ack' AND NOT attrs ? 'work_order'`, FaultReportKind, num)
	return err
}

// serviceLead is how far ahead of its due date a service job is raised.
const serviceLead = 24 * time.Hour

// skipService moves a schedule past the service whose job was cancelled or
// deleted; otherwise the next hourly run would raise the same job again. A job
// brought forward from a later date leaves its schedule alone.
func (s *Store) skipService(ctx context.Context, scheduleID uuid.UUID, num string) {
	err := func() error {
		// Another live job still does this service.
		if open, err := s.HasOpenWorkOrderForPMSchedule(ctx, scheduleID); err != nil || open {
			return err
		}
		sch, err := s.pmScheduleByID(ctx, scheduleID)
		if err != nil {
			return err
		}
		tpl, err := s.GetPMTemplate(ctx, sch.TemplateID)
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		next := sch.NextDueAt
		byDate := !next.IsZero() && !next.After(now.Add(serviceLead))
		if byDate {
			next = nextDueAfter(next, tpl.IntervalDays, true, now)
		}
		meter, err := s.MeterStatusFor(ctx, *sch, *tpl)
		if err != nil {
			return err
		}
		var skippedAt *time.Time
		if meter != nil && (meter.State == "due" || meter.State == "due_soon") {
			skippedAt = &now
		}
		if !byDate && skippedAt == nil {
			return nil
		}
		if _, err := s.pool.Exec(ctx, `
			UPDATE mes_pm_schedules
			SET next_due_at = COALESCE($2, next_due_at), skipped_at = COALESCE($3, skipped_at), status = 'scheduled', updated_at = NOW()
			WHERE id = $1`, scheduleID, nullTime(next), skippedAt); err != nil {
			return err
		}
		_, err = s.pool.Exec(ctx, `
			UPDATE mes_work_orders SET attrs = attrs || '{"service_skipped": true}'::jsonb WHERE num = $1`, num)
		return err
	}()
	if err != nil {
		slog.Error("service not skipped after its job was cancelled; it will be raised again", "work_order", num, "err", err)
	}
}
