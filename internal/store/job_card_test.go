package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func technician(t *testing.T, st *Store, ctx context.Context, name string) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := st.pool.QueryRow(ctx, `INSERT INTO mes_technicians (name, role) VALUES ($1, 'Fitter') RETURNING id`, name).Scan(&id); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = st.pool.Exec(context.Background(), `DELETE FROM mes_technicians WHERE id = $1`, id) })
	return id
}

func fullCard() JobCardInput {
	return JobCardInput{
		Findings: ptr("Bearing dry"), WorkDone: ptr("Greased and refitted"), MachineLeft: ptr("running"),
		Failure: &FailureInput{Problem: "Bearing failure", Cause: "Lack of lubrication", Remedy: "Lubricated"},
		Labour:  &[]JobCardLabour{{Technician: "Ann", Date: "2026-12-30", Hours: 1.5}, {Technician: "Ben", Date: "2026-12-31", Hours: 2}},
	}
}

func repairJob(t *testing.T, st *Store, ctx context.Context, tag string, attrs map[string]any) string {
	t.Helper()
	num := newJob(t, st, ctx, tag, attrs)
	if _, err := st.pool.Exec(ctx, `UPDATE mes_work_orders SET wo_type = 'corrective' WHERE num = $1`, num); err != nil {
		t.Fatal(err)
	}
	return num
}

func TestJobCardClosesTheWorkOrder(t *testing.T) {
	st, ctx := phase2Store(t)
	_, tag := machine(t, st, ctx)
	num := repairJob(t, st, ctx, tag, map[string]any{"checklist": []any{"Check guard"}})

	if _, err := st.SaveJobCard(ctx, num, JobCardInput{Findings: ptr("x")}, "Ann"); !errors.Is(err, ErrConflict) {
		t.Fatalf("a card nobody received was saved: %v", err)
	}
	wo, err := st.ReceiveWorkOrder(ctx, num, "Ann", "Planner")
	if err != nil {
		t.Fatal(err)
	}
	r, _ := wo.Attrs["received"].(map[string]any)
	if wo.Status != "in_progress" || wo.Assignee == nil || *wo.Assignee != "Ann" || r["by"] != "Ann" || r["entered_by"] != "Planner" {
		t.Fatalf("received: %s %v %v", wo.Status, wo.Assignee, r)
	}
	if _, err := st.ReceiveWorkOrder(ctx, num, "ann", "ann"); err != nil {
		t.Errorf("receiving twice: %v", err)
	}
	if _, err := st.ReceiveWorkOrder(ctx, num, "Ben", "Ben"); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "Ann") {
		t.Errorf("second receiver: %v", err)
	}

	// Filled in over two visits; the first is kept.
	if _, err := st.SaveJobCard(ctx, num, JobCardInput{Findings: ptr("Bearing dry"), Failure: &FailureInput{Problem: "bearing failure"}}, "Ann"); err != nil {
		t.Fatal(err)
	}
	_, err = st.SendJobCard(ctx, num, JobCardInput{}, "Ann")
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("an unfinished card was sent: %v", err)
	}
	for _, want := range []string{"the cause", "the remedy", "the work done", "who worked", "how the machine was left"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing list %q lacks %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "what was found") || strings.Contains(err.Error(), "the problem") {
		t.Errorf("asks again for what was saved: %v", err)
	}

	card := fullCard()
	if _, err := st.SendJobCard(ctx, num, card, "Ann"); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "checklist") {
		t.Fatalf("sent with an unmarked step: %v", err)
	}
	if wo, _ := st.GetWorkOrder(ctx, num); cardOf(wo.Attrs)["workDone"] != nil {
		t.Error("a refused send was half written")
	}
	card.Checklist = []ChecklistEntry{{Index: 0, Result: "pass"}}
	stopped := card
	stopped.MachineLeft = ptr("Stopped")
	if _, err := st.SendJobCard(ctx, num, stopped, "Ann"); !errors.Is(err, ErrConflict) {
		t.Fatalf("closed with the machine stopped: %v", err)
	}
	wo, err = st.SendJobCard(ctx, num, card, "Ann")
	if err != nil {
		t.Fatal(err)
	}
	got := cardOf(wo.Attrs)
	if wo.Status != "completed" || got["hours"] != "3.5" || got["technician"] != "Ann" || got["date"] != "2026-12-31" || got["machineLeft"] != "Running" || got["sentBy"] != "Ann" {
		t.Fatalf("sent: %s %v", wo.Status, got)
	}
	if f, _ := wo.Attrs["failure"].(map[string]any); f["cause"] != "Lack of lubrication" {
		t.Errorf("failure code: %v", f)
	}
	if again, err := st.SendJobCard(ctx, num, card, "Ann"); err != nil || !again.CompletedAt.Equal(*wo.CompletedAt) {
		t.Errorf("sending twice: %v", err)
	}
}

func TestSentCardTakesLateCostsOnly(t *testing.T) {
	st, ctx := phase2Store(t)
	_, tag := machine(t, st, ctx)
	num := repairJob(t, st, ctx, tag, nil)
	if _, err := st.ReceiveWorkOrder(ctx, num, "", "Ann"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SendJobCard(ctx, num, fullCard(), "Ann"); err != nil {
		t.Fatal(err)
	}
	wo, err := st.SaveJobCard(ctx, num, JobCardInput{ContractorCost: ptr(120000.0), Findings: ptr("Bearing dry")}, "Planner")
	if err != nil || cardOf(wo.Attrs)["contractorCost"] != "120000" || wo.Status != "completed" {
		t.Fatalf("late cost: %v %v", err, wo)
	}
	if _, err := st.SaveJobCard(ctx, num, JobCardInput{Findings: ptr("Something else")}, "Planner"); !errors.Is(err, ErrConflict) {
		t.Errorf("findings changed after sending: %v", err)
	}
}

func TestSendBackReopensTheCard(t *testing.T) {
	st, ctx := phase2Store(t)
	_, tag := machine(t, st, ctx)
	num := repairJob(t, st, ctx, tag, nil)
	if _, err := st.SendBackJobCard(ctx, num, "x", "Boss"); !errors.Is(err, ErrConflict) {
		t.Errorf("sent back before it was sent: %v", err)
	}
	if _, err := st.ReceiveWorkOrder(ctx, num, "", "Ann"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SendJobCard(ctx, num, fullCard(), "Ann"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SendBackJobCard(ctx, num, " ", "Boss"); !errors.Is(err, ErrBadInput) {
		t.Errorf("sent back without a reason: %v", err)
	}
	wo, err := st.SendBackJobCard(ctx, num, "Which bearing?", "Boss")
	if err != nil {
		t.Fatal(err)
	}
	back, _ := wo.Attrs["sent_back"].(map[string]any)
	if wo.Status != "in_progress" || back["reason"] != "Which bearing?" || cardOf(wo.Attrs)["findings"] != "Bearing dry" {
		t.Fatalf("sent back: %s %v", wo.Status, wo.Attrs)
	}
	if _, err := st.SendJobCard(ctx, num, JobCardInput{Findings: ptr("Drive-end bearing dry")}, "Ann"); err != nil {
		t.Fatalf("sent again: %v", err)
	}
	if _, err := st.Signoff(ctx, num, "supervisor", "Boss"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SendBackJobCard(ctx, num, "again", "Boss"); !errors.Is(err, ErrConflict) {
		t.Errorf("checked work was sent back: %v", err)
	}
}

func TestRefusedCardLeavesNoMeterReading(t *testing.T) {
	st, ctx := phase2Store(t)
	_, tag := machine(t, st, ctx)
	num := repairJob(t, st, ctx, tag, nil)
	if _, err := st.ReceiveWorkOrder(ctx, num, "", "Ann"); err != nil {
		t.Fatal(err)
	}
	readings := func() (n int) {
		if err := st.pool.QueryRow(ctx, `SELECT count(*) FROM mes_telemetry_timeseries WHERE asset_tag = $1`, tag).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if _, err := st.SendJobCard(ctx, num, JobCardInput{MeterReading: ptr(100.0)}, "Ann"); !errors.Is(err, ErrConflict) {
		t.Fatalf("unfinished card: %v", err)
	}
	if n := readings(); n != 0 {
		t.Errorf("%d readings after a refused send", n)
	}
	card := fullCard()
	card.MeterReading = ptr(100.0)
	if _, err := st.SendJobCard(ctx, num, card, "Ann"); err != nil {
		t.Fatal(err)
	}
	if n := readings(); n != 1 {
		t.Errorf("%d readings after sending, want 1", n)
	}
}

func TestTeams(t *testing.T) {
	st, ctx := phase2Store(t)
	_, tag := machine(t, st, ctx)
	ann := technician(t, st, ctx, "Ann "+uuid.NewString()[:6])
	name := "Team " + uuid.NewString()[:6]
	team, err := st.SaveTeam(ctx, nil, TeamInput{Name: &name, Members: &[]uuid.UUID{ann}}, "Boss")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = st.pool.Exec(context.Background(), `DELETE FROM mes_teams WHERE id = $1`, team.ID) })
	if len(team.Members) != 1 || !team.Active {
		t.Fatalf("team: %+v", team)
	}
	if _, err := st.SaveTeam(ctx, nil, TeamInput{Name: ptr(strings.ToUpper(name))}, "Boss"); !errors.Is(err, ErrConflict) {
		t.Errorf("same name twice: %v", err)
	}
	if _, err := st.SaveTeam(ctx, &team.ID, TeamInput{Members: &[]uuid.UUID{uuid.New()}}, "Boss"); !errors.Is(err, ErrBadInput) {
		t.Errorf("a stranger joined: %v", err)
	}
	attrs := map[string]any{"team_id": team.ID.String(), "team": "something else"}
	if err := st.ResolveTeam(ctx, attrs); err != nil || attrs["team"] != name {
		t.Fatalf("resolve: %v %v", attrs, err)
	}
	if err := st.ResolveTeam(ctx, map[string]any{"team_id": uuid.NewString()}); !errors.Is(err, ErrBadInput) {
		t.Errorf("unknown team: %v", err)
	}
	num := newJob(t, st, ctx, tag, attrs)
	renamed := name + " renamed"
	after, err := st.SaveTeam(ctx, &team.ID, TeamInput{Name: &renamed, Active: ptr(false)}, "Boss")
	if err != nil || after.Active || len(after.Members) != 1 {
		t.Fatalf("rename: %+v %v", after, err)
	}
	if wo, _ := st.GetWorkOrder(ctx, num); wo.Attrs["team"] != renamed {
		t.Errorf("work order still says %v", wo.Attrs["team"])
	}
}

// A planned service needs no fault details, and may end on a standing machine
// if the card says what is left to do.
func TestServiceCardOnAStandingMachine(t *testing.T) {
	st, ctx := phase2Store(t)
	_, tag := machine(t, st, ctx)
	num := newJob(t, st, ctx, tag, nil)
	if _, err := st.pool.Exec(ctx, `UPDATE mes_work_orders SET wo_type = 'preventive' WHERE num = $1`, num); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ReceiveWorkOrder(ctx, num, "", "Ann"); err != nil {
		t.Fatal(err)
	}
	card := JobCardInput{WorkDone: ptr("Oil changed"), MachineLeft: ptr("Stopped"), Labour: &[]JobCardLabour{{Technician: "Ann", Hours: 1}}}
	if _, err := st.SendJobCard(ctx, num, card, "Ann"); err == nil || !strings.Contains(err.Error(), "what is still to do") {
		t.Fatalf("standing machine with nothing said: %v", err)
	}
	card.FollowUp = ptr("Start it after the power returns")
	if wo, err := st.SendJobCard(ctx, num, card, "Ann"); err != nil || wo.Status != "completed" {
		t.Fatalf("service: %v", err)
	}
}
