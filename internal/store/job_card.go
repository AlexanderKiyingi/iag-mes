package store

// The job card is the report on a work order. The team or person the work
// order went to receives it, writes down what was found and done, and sends
// the results back, which closes the work order. There is one card per work
// order, kept in attrs.job_card.

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// MachineLeft is how a machine is left when the work stops.
var MachineLeft = []string{"Running", "Needs follow-up", "Stopped"}

// JobCardLabour is one person's time on the job.
type JobCardLabour struct {
	Technician string  `json:"technician"`
	Date       string  `json:"date,omitempty"`
	Start      string  `json:"start,omitempty"`
	Finish     string  `json:"finish,omitempty"`
	Hours      float64 `json:"hours"`
}

// JobCardInput is what the form sends. A field left out is left alone, so a
// card can be filled in over several visits.
type JobCardInput struct {
	Findings       *string          `json:"findings"`
	WorkDone       *string          `json:"work_done"`
	Failure        *FailureInput    `json:"failure"`
	Labour         *[]JobCardLabour `json:"labour"`
	MachineLeft    *string          `json:"machine_left"`
	FollowUp       *string          `json:"follow_up"`
	OtherParts     *string          `json:"other_parts"`
	ContractorCost *float64         `json:"contractor_cost"`
	MeterReading   *float64         `json:"meter_reading"`
	Attachments    *[]any           `json:"attachments"`
	Checklist      []ChecklistEntry `json:"checklist"`
	// Who did the work and signed the card, when someone else types it in.
	PaperSignature
}

func repair(wo *WorkOrder) bool {
	return slices.Contains(FailureCodedTypes, strings.ToLower(wo.WOType))
}

func cardOf(attrs map[string]any) map[string]any {
	out := map[string]any{}
	stored, _ := attrs["job_card"].(map[string]any)
	for k, v := range stored {
		out[k] = v
	}
	return out
}

func text(v any) string {
	s, _ := v.(string)
	return strings.TrimSpace(s)
}

func received(wo *WorkOrder) bool {
	r, _ := wo.Attrs["received"].(map[string]any)
	return text(r["by"]) != ""
}

// ReceiveWorkOrder records who received the job and starts it. Receiving it
// again as the same person changes nothing.
func (s *Store) ReceiveWorkOrder(ctx context.Context, num, by, actor string) (*WorkOrder, error) {
	by = strings.TrimSpace(by)
	if by == "" {
		by = actor
	}
	return s.updateWorkOrder(ctx, num, func(wo *WorkOrder) (WorkOrderPatch, error) {
		if finished(wo.Status) {
			return WorkOrderPatch{}, fmt.Errorf("%w: work order %s is already %s", ErrConflict, num, wo.Status)
		}
		if received(wo) {
			r, _ := wo.Attrs["received"].(map[string]any)
			if strings.EqualFold(text(r["by"]), by) {
				return WorkOrderPatch{}, errUnchanged
			}
			return WorkOrderPatch{}, fmt.Errorf("%w: %s has already received this job card", ErrConflict, text(r["by"]))
		}
		entry := map[string]any{"by": by, "at": time.Now().UTC().Format(time.RFC3339)}
		if !strings.EqualFold(by, actor) {
			entry["entered_by"] = actor
		}
		started := "in_progress"
		patch := WorkOrderPatch{Status: &started, Attrs: map[string]any{"received": entry}, EditedBy: actor}
		// A job sent to a team has nobody's name on it until it is received.
		if wo.Assignee == nil || strings.TrimSpace(*wo.Assignee) == "" {
			patch.Assignee = &by
		}
		return patch, nil
	})
}

// SaveJobCard keeps what has been filled in so far. Once the card is sent,
// only late figures can still be added: hours, other parts, contractor cost,
// what is still to do and files.
func (s *Store) SaveJobCard(ctx context.Context, num string, in JobCardInput, actor string) (*WorkOrder, error) {
	return s.writeJobCard(ctx, num, in, actor, false)
}

// SendJobCard saves the card, signs it and closes the work order, all or
// nothing. Sending a card that is already sent changes nothing.
func (s *Store) SendJobCard(ctx context.Context, num string, in JobCardInput, actor string) (*WorkOrder, error) {
	return s.writeJobCard(ctx, num, in, actor, true)
}

func (s *Store) writeJobCard(ctx context.Context, num string, in JobCardInput, actor string, send bool) (*WorkOrder, error) {
	sent := false
	var repairs []*WorkOrder
	build := func(wo *WorkOrder) (WorkOrderPatch, error) {
		patch, err := jobCardPatch(wo, in, actor, send)
		sent = send && err == nil
		if sent {
			patch.inTx = func(ctx context.Context, tx pgx.Tx, wo *WorkOrder) (err error) {
				repairs, err = raiseRepairs(ctx, tx, wo, actor)
				return err
			}
		}
		return patch, err
	}
	// The meter reading is the machine's, not the card's, so it is written
	// first: a reading that is refused stops the save, and a card that would
	// be refused leaves no reading behind.
	if in.MeterReading != nil {
		wo, err := s.GetWorkOrder(ctx, num)
		if err != nil {
			return nil, err
		}
		before := text(cardOf(wo.Attrs)["meterReading"])
		patch, err := build(wo)
		if err == errUnchanged {
			return wo, nil
		}
		if err != nil {
			return nil, err
		}
		if send {
			for k, v := range patch.Attrs {
				wo.Attrs[k] = v
			}
			if err := CheckCompletion(wo); err != nil {
				return nil, err
			}
		}
		if figure(*in.MeterReading) != before {
			if _, err := s.RecordMeterReading(ctx, wo.AssetTag, MeterReadingInput{Value: *in.MeterReading}); err != nil {
				return nil, err
			}
		}
	}
	wo, err := s.updateWorkOrder(ctx, num, build)
	if err == nil && sent {
		s.notifyResults(ctx, wo)
		for _, r := range repairs {
			s.NotifyTeam(ctx, r)
		}
	}
	return wo, err
}

// figure writes a number the way the card stores it.
func figure(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

func jobCardPatch(wo *WorkOrder, in JobCardInput, actor string, send bool) (WorkOrderPatch, error) {
	none := WorkOrderPatch{}
	bad := func(format string, args ...any) (WorkOrderPatch, error) {
		return none, fmt.Errorf("%w: "+format, append([]any{ErrBadInput}, args...)...)
	}
	switch {
	case wo.Status == "cancelled":
		return none, fmt.Errorf("%w: work order %s is cancelled", ErrConflict, wo.Num)
	case wo.Status == "completed" && send:
		return none, errUnchanged
	case wo.Status != "completed" && !received(wo):
		return none, fmt.Errorf("%w: receive the job card first", ErrConflict)
	}

	card := cardOf(wo.Attrs)
	before := cardOf(wo.Attrs)
	patch := WorkOrderPatch{Attrs: map[string]any{}, EditedBy: actor}
	put := func(key string, v *string) {
		if v != nil {
			card[key] = strings.TrimSpace(*v)
		}
	}
	put("findings", in.Findings)
	put("workDone", in.WorkDone)
	put("followUp", in.FollowUp)
	put("partsUsed", in.OtherParts)
	if in.MachineLeft != nil {
		left := strings.TrimSpace(*in.MachineLeft)
		if known, ok := canonicalIn(MachineLeft, left); ok {
			left = known
		} else if left != "" {
			return bad("the machine was left %s", strings.Join(MachineLeft, ", "))
		}
		card["machineLeft"] = left
	}
	if in.Failure != nil {
		f := map[string]any{}
		for _, p := range []struct {
			key, value string
			list       []string
		}{
			{"problem", in.Failure.Problem, FailureCatalog.Problems},
			{"cause", in.Failure.Cause, FailureCatalog.Causes},
			{"remedy", in.Failure.Remedy, FailureCatalog.Remedies},
		} {
			if strings.TrimSpace(p.value) == "" {
				continue
			}
			known, ok := canonicalIn(p.list, p.value)
			if !ok {
				return bad("%s is not a %s on the list", p.value, p.key)
			}
			f[p.key] = known
		}
		if n := strings.TrimSpace(in.Failure.Note); n != "" {
			f["note"] = n
		}
		card["failure"] = f
	}
	if in.ContractorCost != nil {
		if *in.ContractorCost < 0 || math.IsNaN(*in.ContractorCost) || math.IsInf(*in.ContractorCost, 0) {
			return bad("contractor cost is zero or more")
		}
		card["contractorCost"] = figure(*in.ContractorCost)
	}
	if in.MeterReading != nil {
		card["meterReading"] = figure(*in.MeterReading)
	}
	if in.Attachments != nil {
		card["attachments"] = *in.Attachments
	}
	if in.Labour != nil {
		lines, hours, err := labourLines(*in.Labour)
		if err != nil {
			return none, err
		}
		// The figures the lists and costs read: total hours, first name, last day.
		card["labour"], card["hours"], card["technician"], card["date"] = lines, "", "", ""
		for i, l := range lines {
			if i == 0 {
				card["technician"] = l.Technician
			}
			card["date"] = max(text(card["date"]), l.Date)
		}
		if hours > 0 {
			card["hours"] = figure(hours)
		}
	}

	if wo.Status == "completed" {
		// As stored: the same JSON either way round.
		for _, k := range []string{"findings", "workDone", "machineLeft", "failure", "meterReading"} {
			if !sameJSON(card[k], before[k]) {
				return none, fmt.Errorf("%w: the results were already sent; ask the supervisor to send the card back to change them", ErrConflict)
			}
		}
		if len(in.Checklist) > 0 {
			return none, fmt.Errorf("%w: the results were already sent; ask the supervisor to send the card back to change them", ErrConflict)
		}
	}
	if len(in.Checklist) > 0 {
		marked, err := checklistPatch(wo, in.Checklist, actor)
		if err != nil {
			return none, err
		}
		for k, v := range marked.Attrs {
			patch.Attrs[k] = v
		}
	}
	patch.Attrs["job_card"] = card
	if !send {
		return patch, nil
	}

	if missing := cardMissing(wo, card); len(missing) > 0 {
		return none, fmt.Errorf("%w: the job card still needs %s", ErrConflict, strings.Join(missing, "; "))
	}
	// A repair is not done while the machine is down. A service can end on a
	// machine that is standing for another reason, said in what is still to do.
	if repair(wo) && text(card["machineLeft"]) == "Stopped" {
		return none, fmt.Errorf("%w: the machine is still stopped. Save the card, and send it when the machine runs", ErrConflict)
	}
	if repair(wo) {
		f, _ := card["failure"].(map[string]any)
		failure, err := canonicalFailure(FailureInput{Problem: text(f["problem"]), Cause: text(f["cause"]), Remedy: text(f["remedy"]), Note: text(f["note"])}, actor)
		if err != nil {
			return none, err
		}
		patch.Attrs["failure"] = failure
	}
	now := time.Now().UTC()
	signature, err := in.PaperSignature.entry(actor, now)
	if err != nil {
		return none, err
	}
	card["sentBy"], card["sentAt"] = signature["by"], now.Format(time.RFC3339)
	// A new signature starts the check again.
	patch.Attrs["signoff"] = map[string]any{"technician": signature}
	done := "completed"
	patch.Status = &done
	return patch, nil
}

// cardMissing lists what a card needs before it can be sent.
func cardMissing(wo *WorkOrder, card map[string]any) []string {
	var out []string
	need := func(ok bool, what string) {
		if !ok {
			out = append(out, what)
		}
	}
	if repair(wo) {
		need(text(card["findings"]) != "", "what was found")
		f, _ := card["failure"].(map[string]any)
		need(text(f["problem"]) != "", "the problem")
		need(text(f["cause"]) != "", "the cause")
		need(text(f["remedy"]) != "", "the remedy")
	}
	need(text(card["workDone"]) != "", "the work done")
	need(text(card["hours"]) != "", "who worked and for how long")
	left := text(card["machineLeft"])
	need(left != "", "how the machine was left")
	need(left == "" || left == "Running" || (left == "Stopped" && repair(wo)) || text(card["followUp"]) != "", "what is still to do")
	return out
}

func labourLines(in []JobCardLabour) ([]JobCardLabour, float64, error) {
	out := []JobCardLabour{}
	total := 0.0
	tomorrow := time.Now().UTC().AddDate(0, 0, 1).Format("2006-01-02")
	for i, l := range in {
		l.Technician = strings.TrimSpace(l.Technician)
		if l.Technician == "" {
			return nil, 0, fmt.Errorf("%w: line %d: who did the work?", ErrBadInput, i+1)
		}
		if !(l.Hours > 0) || l.Hours > 24 {
			return nil, 0, fmt.Errorf("%w: %s: hours are more than 0 and at most 24 a day", ErrBadInput, l.Technician)
		}
		if l.Date != "" {
			if _, err := time.Parse("2006-01-02", l.Date); err != nil {
				return nil, 0, fmt.Errorf("%w: %s: the day is a date (YYYY-MM-DD)", ErrBadInput, l.Technician)
			}
			if l.Date > tomorrow {
				return nil, 0, fmt.Errorf("%w: %s: the day is in the future", ErrBadInput, l.Technician)
			}
		}
		total += l.Hours
		out = append(out, l)
	}
	return out, math.Round(total*100) / 100, nil
}

func sameJSON(a, b any) bool {
	norm := func(v any) any {
		raw, _ := json.Marshal(v)
		var out any
		_ = json.Unmarshal(raw, &out)
		if m, ok := out.(map[string]any); ok && len(m) == 0 {
			return nil
		}
		if out == "" {
			return nil
		}
		return out
	}
	return reflect.DeepEqual(norm(a), norm(b))
}

// SendBackJobCard returns a sent card to the team with the reason, and opens
// the work order again. Once the work has been checked it stands.
func (s *Store) SendBackJobCard(ctx context.Context, num, reason, actor string) (*WorkOrder, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return nil, fmt.Errorf("%w: say what needs to change", ErrBadInput)
	}
	wo, err := s.updateWorkOrder(ctx, num, func(wo *WorkOrder) (WorkOrderPatch, error) {
		if wo.Status != "completed" {
			return WorkOrderPatch{}, fmt.Errorf("%w: only results that were sent can be sent back", ErrConflict)
		}
		signoff, _ := wo.Attrs["signoff"].(map[string]any)
		if signoff["supervisor"] != nil {
			return WorkOrderPatch{}, fmt.Errorf("%w: this work has already been checked", ErrConflict)
		}
		// Completing these put the machine into service, or raised the job
		// that does; sending the card back would not undo that.
		if isType(wo, WOTypeInstallation) || isType(wo, WOTypeCommissioning) {
			return WorkOrderPatch{}, fmt.Errorf("%w: an installation or commissioning job cannot be sent back once it is closed", ErrConflict)
		}
		open := "in_progress"
		attrs := map[string]any{
			"signoff":   map[string]any{},
			"sent_back": map[string]any{"by": actor, "at": time.Now().UTC().Format(time.RFC3339), "reason": reason},
		}
		// A job closed before job cards had to be received.
		if !received(wo) {
			by := text(cardOf(wo.Attrs)["technician"])
			if by == "" && wo.Assignee != nil {
				by = *wo.Assignee
			}
			if by == "" {
				by = actor
			}
			attrs["received"] = map[string]any{"by": by, "at": time.Now().UTC().Format(time.RFC3339), "entered_by": actor}
		}
		return WorkOrderPatch{Status: &open, Attrs: attrs, EditedBy: actor}, nil
	})
	if err != nil {
		return nil, err
	}
	r, _ := wo.Attrs["received"].(map[string]any)
	s.NotifyPerson(ctx, wo, text(r["by"]), wo.Num+" was sent back", fmt.Sprintf("%s: %s", actor, reason))
	return wo, nil
}

// notifyResults tells whoever raised the job that the results are in.
func (s *Store) notifyResults(ctx context.Context, wo *WorkOrder) {
	card := cardOf(wo.Attrs)
	msg := fmt.Sprintf("%s on %s.", wo.Title, wo.AssetTag)
	for _, p := range [][2]string{{"Found", "findings"}, {"Done", "workDone"}, {"Still to do", "followUp"}} {
		if v := text(card[p[1]]); v != "" {
			msg += " " + p[0] + ": " + strings.TrimRight(v, ".") + "."
		}
	}
	s.NotifyPerson(ctx, wo, text(wo.Attrs["raised_by"]), wo.Num+" closed by "+text(card["sentBy"]), msg)
}
