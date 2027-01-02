package store

// Lines: machines that work together, in order, on a shop floor. A line is
// saved whole, steps and all, because a step means nothing on its own.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"iag-mes/backend/internal/events"
)

// LineKinds and LineStatuses are the values mes_lines accepts.
var (
	LineKinds    = []string{"production", "packaging"}
	LineStatuses = []string{"active", "inactive"}
)

// Line is a production or packaging line.
type Line struct {
	Code        string `json:"code"`
	Name        string `json:"name"`
	Kind        string `json:"kind"`
	Status      string `json:"status"`
	PlantCode   string `json:"plant_code"`
	PlantName   string `json:"plant_name"`
	SectionCode string `json:"section_code"`
	SectionName string `json:"section_name"`
	// Version goes up with each save. A save names the one it was made from.
	Version   int        `json:"version"`
	Steps     []LineStep `json:"steps"`
	FedBy     []LineLink `json:"fed_by"`
	UpdatedBy string     `json:"updated_by"`
	UpdatedAt time.Time  `json:"updated_at"`
}

// LineStep is one step of a line. Its machines work side by side.
type LineStep struct {
	Name         string `json:"name"`
	TakesPart    bool   `json:"takes_part"`
	IsStorage    bool   `json:"is_storage"`
	CountsOutput bool   `json:"counts_output"`
	// OwnProducts: each machine on the step makes its own product, so none
	// stands in for another.
	OwnProducts bool          `json:"own_products"`
	Machines    []LineMachine `json:"machines"`
	Feeds       []LineLink    `json:"feeds"`
}

type LineMachine struct {
	Tag    string `json:"tag"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

// LineLink names a line on the other end of a feed, and the step it leaves from.
type LineLink struct {
	Code string `json:"code"`
	Name string `json:"name"`
	Step string `json:"step,omitempty"`
}

// LineInput is a line as it is saved.
type LineInput struct {
	Name        string          `json:"name"`
	Kind        string          `json:"kind"`
	Status      string          `json:"status"`
	PlantCode   string          `json:"plant_code"`
	SectionCode string          `json:"section_code"`
	Version     int             `json:"version"`
	Steps       []LineStepInput `json:"steps"`
}

// LineStepInput names its machines by tag and the lines it feeds by code.
type LineStepInput struct {
	Name         string   `json:"name"`
	TakesPart    bool     `json:"takes_part"`
	IsStorage    bool     `json:"is_storage"`
	CountsOutput bool     `json:"counts_output"`
	OwnProducts  bool     `json:"own_products"`
	Machines     []string `json:"machines"`
	Feeds        []string `json:"feeds"`
}

func badLine(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrBadInput}, args...)...)
}

// check tidies a line and refuses what no lookup is needed to refuse.
func (in *LineInput) check() error {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		return badLine("give the line a name")
	}
	var ok bool
	if in.Kind, ok = Canonical(LineKinds, in.Kind); !ok || in.Kind == "" {
		return badLine("kind must be one of: %s", Allowed(LineKinds))
	}
	if in.Status, ok = Canonical(LineStatuses, in.Status); !ok {
		return badLine("status must be one of: %s", Allowed(LineStatuses))
	}
	if in.Status == "" {
		in.Status = "active"
	}
	if len(in.Steps) == 0 {
		return badLine("a line needs at least one step")
	}
	names, tags := map[string]bool{}, map[string]bool{}
	output := -1
	for i := range in.Steps {
		st := &in.Steps[i]
		st.Name = strings.TrimSpace(st.Name)
		if st.Name == "" {
			return badLine("name step %d", i+1)
		}
		if k := strings.ToLower(st.Name); names[k] {
			return badLine("two steps are called %s", st.Name)
		} else {
			names[k] = true
		}
		if st.CountsOutput {
			if output >= 0 {
				return badLine("only one step can count the line's output")
			}
			output = i
		}
		for j, tag := range st.Machines {
			tag = strings.TrimSpace(tag)
			if tags[tag] {
				return badLine("%s is on the line twice", tag)
			}
			tags[tag], st.Machines[j] = true, tag
		}
		feeds := map[string]bool{}
		for j, code := range st.Feeds {
			code = strings.TrimSpace(code)
			if feeds[code] {
				return badLine("%s feeds %s twice", st.Name, code)
			}
			feeds[code], st.Feeds[j] = true, code
		}
	}
	if output < 0 {
		in.Steps[len(in.Steps)-1].CountsOutput = true
	}
	return nil
}

// ListLines reads the lines of one factory, or of all of them.
func (s *Store) ListLines(ctx context.Context, plantCode string) ([]Line, error) {
	return s.lines(ctx, `($1 = '' OR p.code = $1)`, plantCode)
}

func (s *Store) GetLine(ctx context.Context, code string) (*Line, error) {
	out, err := s.lines(ctx, `l.code = $1`, code)
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, ErrNotFound
	}
	return &out[0], nil
}

func (s *Store) lines(ctx context.Context, where, arg string) ([]Line, error) {
	// One snapshot, so a line saved between the reads below is seen whole.
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `
		SELECT l.id, l.code, l.name, l.kind, l.status, p.code, p.name, sec.code, sec.name, l.version, l.updated_by, l.updated_at
		FROM mes_lines l JOIN mes_sections sec ON sec.id = l.section_id JOIN mes_plants p ON p.id = sec.plant_id
		WHERE `+where+` ORDER BY p.name, sec.name, l.kind DESC, l.code`, arg)
	if err != nil {
		return nil, err
	}
	out, ids, at := []Line{}, []uuid.UUID{}, map[uuid.UUID]int{}
	for rows.Next() {
		var id uuid.UUID
		l := Line{Steps: []LineStep{}, FedBy: []LineLink{}}
		if err := rows.Scan(&id, &l.Code, &l.Name, &l.Kind, &l.Status, &l.PlantCode, &l.PlantName, &l.SectionCode, &l.SectionName, &l.Version, &l.UpdatedBy, &l.UpdatedAt); err != nil {
			rows.Close()
			return nil, err
		}
		at[id] = len(out)
		out, ids = append(out, l), append(ids, id)
	}
	if err := rows.Err(); err != nil || len(out) == 0 {
		return out, err
	}

	type place struct{ line, step int }
	steps := map[uuid.UUID]place{}
	rows, err = tx.Query(ctx, `
		SELECT id, line_id, name, takes_part, is_storage, counts_output, own_products
		FROM mes_line_steps WHERE line_id = ANY($1) ORDER BY line_id, position`, ids)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id, line uuid.UUID
		st := LineStep{Machines: []LineMachine{}, Feeds: []LineLink{}}
		if err := rows.Scan(&id, &line, &st.Name, &st.TakesPart, &st.IsStorage, &st.CountsOutput, &st.OwnProducts); err != nil {
			rows.Close()
			return nil, err
		}
		l := &out[at[line]]
		steps[id] = place{at[line], len(l.Steps)}
		l.Steps = append(l.Steps, st)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	rows, err = tx.Query(ctx, `
		SELECT m.step_id, a.tag, a.name, a.status
		FROM mes_line_machines m JOIN mes_line_steps st ON st.id = m.step_id JOIN mes_assets a ON a.id = m.machine_id
		WHERE st.line_id = ANY($1) ORDER BY a.tag`, ids)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id uuid.UUID
		var m LineMachine
		if err := rows.Scan(&id, &m.Tag, &m.Name, &m.Status); err != nil {
			rows.Close()
			return nil, err
		}
		st := &out[steps[id].line].Steps[steps[id].step]
		st.Machines = append(st.Machines, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Each feed is told from both ends.
	rows, err = tx.Query(ctx, `
		SELECT f.step_id, st.name, src.code, src.name, dst.id, dst.code, dst.name
		FROM mes_line_feeds f JOIN mes_line_steps st ON st.id = f.step_id
		JOIN mes_lines src ON src.id = st.line_id JOIN mes_lines dst ON dst.id = f.to_line_id
		WHERE src.id = ANY($1) OR dst.id = ANY($1) ORDER BY src.code, st.position, dst.code`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var stepID, toID uuid.UUID
		var from, to LineLink
		if err := rows.Scan(&stepID, &from.Step, &from.Code, &from.Name, &toID, &to.Code, &to.Name); err != nil {
			return nil, err
		}
		if p, ok := steps[stepID]; ok {
			st := &out[p.line].Steps[p.step]
			st.Feeds = append(st.Feeds, to)
		}
		if i, ok := at[toID]; ok {
			out[i].FedBy = append(out[i].FedBy, from)
		}
	}
	return out, rows.Err()
}

// SaveLine writes a whole line: a new one when code is empty.
func (s *Store) SaveLine(ctx context.Context, code string, in LineInput, actor string) (*Line, error) {
	if err := in.check(); err != nil {
		return nil, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	// One save at a time per factory: two at once could each find a machine
	// free, or close a circle between them.
	var plantID, sectionID uuid.UUID
	err = tx.QueryRow(ctx, `SELECT id FROM mes_plants WHERE code = $1 FOR UPDATE`, strings.TrimSpace(in.PlantCode)).Scan(&plantID)
	if err == nil {
		err = tx.QueryRow(ctx, `SELECT id FROM mes_sections WHERE plant_id = $1 AND code = $2 FOR SHARE`, plantID, strings.TrimSpace(in.SectionCode)).Scan(&sectionID)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, badLine("pick the factory and the shop floor the line is on")
	}
	if err != nil {
		return nil, err
	}

	var id uuid.UUID
	if code == "" {
		err = tx.QueryRow(ctx, `
			INSERT INTO mes_lines (section_id, name, kind, status, updated_by) VALUES ($1, $2, $3, $4, $5)
			RETURNING id, code`, sectionID, in.Name, in.Kind, in.Status, actor).Scan(&id, &code)
		if err != nil {
			return nil, err
		}
	} else {
		var version int
		var plant uuid.UUID
		err = tx.QueryRow(ctx, `
			SELECT l.id, l.version, sec.plant_id FROM mes_lines l JOIN mes_sections sec ON sec.id = l.section_id
			WHERE l.code = $1 FOR UPDATE OF l`, code).Scan(&id, &version, &plant)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		if err != nil {
			return nil, err
		}
		if plant != plantID {
			return nil, badLine("a line stays in its factory; add a new line in the other one")
		}
		if version != in.Version {
			return nil, fmt.Errorf("%w: somebody else changed this line. Open it again to see what they did", ErrConflict)
		}
		if _, err := tx.Exec(ctx, `
			UPDATE mes_lines SET section_id = $2, name = $3, kind = $4, status = $5, updated_by = $6, version = version + 1, updated_at = NOW()
			WHERE id = $1`, id, sectionID, in.Name, in.Kind, in.Status, actor); err != nil {
			return nil, err
		}
	}

	// Machines already on this line may be retired; new ones may not.
	had := map[string]bool{}
	rows, err := tx.Query(ctx, `
		SELECT a.tag FROM mes_line_machines m JOIN mes_line_steps st ON st.id = m.step_id JOIN mes_assets a ON a.id = m.machine_id
		WHERE st.line_id = $1`, id)
	if err != nil {
		return nil, err
	}
	tags, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	for _, t := range tags {
		had[t] = true
	}
	if _, err := tx.Exec(ctx, `DELETE FROM mes_line_steps WHERE line_id = $1`, id); err != nil {
		return nil, err
	}
	for i, st := range in.Steps {
		var stepID uuid.UUID
		if err := tx.QueryRow(ctx, `
			INSERT INTO mes_line_steps (line_id, position, name, takes_part, is_storage, counts_output, own_products)
			VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING id`, id, i+1, st.Name, st.TakesPart, st.IsStorage, st.CountsOutput, st.OwnProducts).Scan(&stepID); err != nil {
			return nil, err
		}
		for _, tag := range st.Machines {
			if err := putOnStep(ctx, tx, stepID, plantID, tag, had[tag]); err != nil {
				return nil, err
			}
		}
		for _, to := range st.Feeds {
			if err := feed(ctx, tx, stepID, id, plantID, to); err != nil {
				return nil, err
			}
		}
	}
	var circle bool
	if err := tx.QueryRow(ctx, `
		WITH RECURSIVE link AS (
			SELECT st.line_id AS a, f.to_line_id AS b FROM mes_line_feeds f JOIN mes_line_steps st ON st.id = f.step_id
		), reach AS (
			SELECT b FROM link WHERE a = $1 UNION SELECT link.b FROM link JOIN reach ON link.a = reach.b
		) SELECT EXISTS (SELECT 1 FROM reach WHERE b = $1)`, id).Scan(&circle); err != nil {
		return nil, err
	}
	if circle {
		return nil, badLine("these lines would feed each other in a circle")
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	for _, st := range in.Steps {
		for _, tag := range st.Machines {
			if had[tag] {
				delete(had, tag) // it was on this line already
			} else {
				s.publishMachine(ctx, tag)
			}
		}
	}
	for tag := range had {
		s.publishMachine(ctx, tag)
	}
	l, err := s.GetLine(ctx, code)
	if err == nil {
		s.publishLine(ctx, l)
	}
	return l, err
}

// publishLine sends the line whole.
func (s *Store) publishLine(ctx context.Context, l *Line) {
	if s.bus != nil {
		s.bus.Publish(ctx, events.TypeLineSaved, map[string]any{"line": l, "timestamp": time.Now().UTC().Format(time.RFC3339)}, l.Code)
	}
}

func (s *Store) publishLineRemoved(ctx context.Context, code string) {
	if s.bus != nil {
		s.bus.Publish(ctx, events.TypeLineRemoved, map[string]any{"code": code, "timestamp": time.Now().UTC().Format(time.RFC3339)}, code)
	}
}

// publishMachine sends the machine as it is now, its line included.
func (s *Store) publishMachine(ctx context.Context, tag string) {
	if s.bus == nil {
		return
	}
	a, err := s.GetAssetByTag(ctx, tag)
	if err != nil {
		slog.Warn("machine not announced after its line changed", "tag", tag, "err", err)
		return
	}
	s.publishAsset(ctx, events.TypeAssetUpdated, a)
}

// PublishLines announces every line, those that are gone, and every machine on
// one. Run on boot, so a reader that started listening later, or missed an
// event, catches up.
func (s *Store) PublishLines(ctx context.Context) error {
	lines, err := s.ListLines(ctx, "")
	if err != nil {
		return err
	}
	for i := range lines {
		s.publishLine(ctx, &lines[i])
	}
	gone, err := s.RemovedLines(ctx, "")
	if err != nil {
		return err
	}
	for _, l := range gone {
		s.publishLineRemoved(ctx, l.Code)
	}
	rows, err := s.pool.Query(ctx, `SELECT a.tag FROM mes_line_machines m JOIN mes_assets a ON a.id = m.machine_id ORDER BY a.tag`)
	if err != nil {
		return err
	}
	tags, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, tag := range tags {
		s.publishMachine(ctx, tag)
	}
	return nil
}

// machineLineCode is the number of the line a machine is on, or "".
func (s *Store) machineLineCode(ctx context.Context, tag string) (string, error) {
	var code string
	err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(max(l.code), '') FROM mes_line_machines m JOIN mes_assets a ON a.id = m.machine_id
		JOIN mes_line_steps st ON st.id = m.step_id JOIN mes_lines l ON l.id = st.line_id WHERE a.tag = $1`, tag).Scan(&code)
	return code, err
}

func putOnStep(ctx context.Context, tx pgx.Tx, stepID, plantID uuid.UUID, tag string, had bool) error {
	var machineID, plant uuid.UUID
	var status, line string
	err := tx.QueryRow(ctx, `
		SELECT a.id, sec.plant_id, a.status, COALESCE((
			SELECT l.name || ' (' || l.code || ')' FROM mes_line_machines m
			JOIN mes_line_steps st ON st.id = m.step_id JOIN mes_lines l ON l.id = st.line_id
			WHERE m.machine_id = a.id), '')
		FROM mes_assets a JOIN mes_sections sec ON sec.id = a.section_id
		WHERE a.tag = $1 FOR SHARE OF a`, tag).Scan(&machineID, &plant, &status, &line)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return badLine("there is no machine %s", tag)
	case err != nil:
		return err
	case plant != plantID:
		return badLine("%s is in another factory", tag)
	case status == "retired" && !had:
		return badLine("%s is retired", tag)
	case line != "":
		return fmt.Errorf("%w: %s is already on %s", ErrConflict, tag, line)
	}
	_, err = tx.Exec(ctx, `INSERT INTO mes_line_machines (machine_id, step_id) VALUES ($1, $2)`, machineID, stepID)
	return err
}

func feed(ctx context.Context, tx pgx.Tx, stepID, lineID, plantID uuid.UUID, to string) error {
	var toID, plant uuid.UUID
	err := tx.QueryRow(ctx, `
		SELECT l.id, sec.plant_id FROM mes_lines l JOIN mes_sections sec ON sec.id = l.section_id WHERE l.code = $1`, to).Scan(&toID, &plant)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return badLine("there is no line %s to feed", to)
	case err != nil:
		return err
	case toID == lineID:
		return badLine("a line cannot feed itself")
	case plant != plantID:
		return badLine("%s is in another factory", to)
	}
	_, err = tx.Exec(ctx, `INSERT INTO mes_line_feeds (step_id, to_line_id) VALUES ($1, $2)`, stepID, toID)
	return err
}

// RemovedLine is what is kept of a line once it is removed.
type RemovedLine struct {
	Code      string `json:"code"`
	Name      string `json:"name"`
	PlantCode string `json:"plant_code"`
}

// RemovedLines names the lines that are gone, for records that still quote them.
func (s *Store) RemovedLines(ctx context.Context, plantCode string) ([]RemovedLine, error) {
	rows, err := s.pool.Query(ctx, `SELECT code, name, plant_code FROM mes_removed_lines WHERE $1 = '' OR plant_code = $1 ORDER BY code`, plantCode)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[RemovedLine])
}

// DeleteLine removes a line. Its machines stay, on no line, and its number and
// name are kept: Production's packing runs quote them, unseen from here.
// One another line feeds is refused: that line's setup would change unseen.
func (s *Store) DeleteLine(ctx context.Context, code, actor string) error {
	l, err := s.GetLine(ctx, code)
	if err != nil {
		return err
	}
	if len(l.FedBy) > 0 {
		return fmt.Errorf("%w: %s feeds this line. Take that off first", ErrConflict, l.FedBy[0].Name)
	}
	done, err := s.pool.Exec(ctx, `
		WITH gone AS (DELETE FROM mes_lines WHERE code = $1 RETURNING code, name, kind, section_id)
		INSERT INTO mes_removed_lines (code, name, kind, plant_code, section_name, removed_by)
		SELECT gone.code, gone.name, gone.kind, p.code, sec.name, $2
		FROM gone JOIN mes_sections sec ON sec.id = gone.section_id JOIN mes_plants p ON p.id = sec.plant_id`, code, actor)
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23503" {
		return fmt.Errorf("%w: another line feeds this one. Take that off first", ErrConflict)
	}
	if err == nil && done.RowsAffected() == 0 {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	s.publishLineRemoved(ctx, code)
	for _, st := range l.Steps {
		for _, m := range st.Machines {
			s.publishMachine(ctx, m.Tag)
		}
	}
	return nil
}

// machineLine names the line a machine is on, or "".
func (s *Store) machineLine(ctx context.Context, tag string) (string, error) {
	var name string
	err := s.pool.QueryRow(ctx, `
		SELECT l.name FROM mes_line_machines m JOIN mes_assets a ON a.id = m.machine_id
		JOIN mes_line_steps st ON st.id = m.step_id JOIN mes_lines l ON l.id = st.line_id WHERE a.tag = $1`, tag).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return name, err
}
