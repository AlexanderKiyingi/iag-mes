package store

// Repairs asked for on a job card. A step marked fail can ask for a repair
// (repair: "yes"); sending the card raises one work order for each, linked both
// ways: the step keeps its number (repair_order), and the repair says where it
// was found (found_on).

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// RepairAnswers are what a failed step can say about a repair.
var RepairAnswers = []string{"yes", "no"}

// raiseRepairs raises the repairs a card's failed steps ask for, in the same
// transaction as the card. A step that has its repair already is left alone, so
// a card sent back and sent again does not raise it twice.
func raiseRepairs(ctx context.Context, tx pgx.Tx, wo *WorkOrder, actor string) ([]*WorkOrder, error) {
	var out []*WorkOrder
	results, _ := wo.Attrs["checklist_results"].([]any)
	steps, limits := checklistSteps(wo.Attrs), checklistLimits(wo.Attrs)
	for _, item := range results {
		r, _ := item.(map[string]any)
		if r["result"] != "fail" || r["repair"] != "yes" || text(r["repair_order"]) != "" {
			continue
		}
		i := -1
		if v, ok := r["index"].(float64); ok {
			i = int(v)
		}
		if i < 0 || i >= len(steps) {
			continue
		}
		about := fmt.Sprintf("Found on %s (%s), step %d: %s.\nWhat was found: %s", wo.Num, wo.Title, i+1, strings.TrimRight(steps[i], "."), text(r["note"]))
		if v := numberAttr(r["reading"]); v != nil {
			about += fmt.Sprintf("\nReading: %g", *v)
			if i < len(limits) && limits[i].any() {
				about += ". It should be " + limits[i].String()
			}
		}
		attrs := map[string]any{
			"description": about,
			"raised_by":   actor,
			"found_on":    map[string]any{"work_order": wo.Num, "step": i + 1},
		}
		for _, k := range []string{"team_id", "team"} {
			if v := text(wo.Attrs[k]); v != "" {
				attrs[k] = v
			}
		}
		priority := "medium"
		if text(cardOf(wo.Attrs)["machineLeft"]) == "Stopped" {
			priority = "high"
		}
		num, err := nextWorkOrderNum(ctx, tx)
		if err != nil {
			return nil, err
		}
		raw, err := json.Marshal(attrs)
		if err != nil {
			return nil, err
		}
		made, err := scanWorkOrderRow(tx.QueryRow(ctx, `
			INSERT INTO mes_work_orders (num, title, asset_tag, wo_type, priority, status, attrs)
			VALUES ($1,$2,$3,'corrective',$4,'open',$5::jsonb)
			RETURNING id, num, title, asset_tag, wo_type, priority, status, assignee, due_at, completed_at, attrs, created_at, updated_at`,
			num, "Repair: "+steps[i], wo.AssetTag, priority, raw))
		if err != nil {
			return nil, err
		}
		r["repair_order"] = made.Num
		out = append(out, made)
	}
	return out, nil
}
