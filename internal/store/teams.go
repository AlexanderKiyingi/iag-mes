package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Team is a group a work order can be sent to (migration 036).
type Team struct {
	ID        uuid.UUID    `json:"id"`
	Name      string       `json:"name"`
	Active    bool         `json:"active"`
	Members   []TeamMember `json:"members"`
	UpdatedBy string       `json:"updated_by,omitempty"`
	UpdatedAt time.Time    `json:"updated_at"`
}

type TeamMember struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
	Role string    `json:"role"`
}

// TeamInput is a new team, or a change to one: what is not sent stays.
type TeamInput struct {
	Name    *string      `json:"name"`
	Active  *bool        `json:"active"`
	Members *[]uuid.UUID `json:"members"`
}

// ListTeams lists every team with its people, those in use first.
func (s *Store) ListTeams(ctx context.Context) ([]Team, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT t.id, t.name, t.active, t.updated_by, t.updated_at, p.id, p.name, p.role
		FROM mes_teams t
		LEFT JOIN mes_team_members m ON m.team_id = t.id
		LEFT JOIN mes_technicians p ON p.id = m.technician_id AND p.active
		ORDER BY t.active DESC, lower(t.name), t.id, p.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Team{}
	for rows.Next() {
		var (
			t    Team
			id   *uuid.UUID
			name *string
			role *string
		)
		if err := rows.Scan(&t.ID, &t.Name, &t.Active, &t.UpdatedBy, &t.UpdatedAt, &id, &name, &role); err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].ID != t.ID {
			t.Members = []TeamMember{}
			out = append(out, t)
		}
		if id != nil {
			last := &out[len(out)-1]
			last.Members = append(last.Members, TeamMember{ID: *id, Name: *name, Role: *role})
		}
	}
	return out, rows.Err()
}

func (s *Store) getTeam(ctx context.Context, id uuid.UUID) (*Team, error) {
	teams, err := s.ListTeams(ctx)
	if err != nil {
		return nil, err
	}
	for i := range teams {
		if teams[i].ID == id {
			return &teams[i], nil
		}
	}
	return nil, ErrNotFound
}

// SaveTeam makes a team (id nil) or changes one. A new name also shows on the
// work orders the team already has.
func (s *Store) SaveTeam(ctx context.Context, id *uuid.UUID, in TeamInput, by string) (*Team, error) {
	if in.Name != nil {
		n := strings.TrimSpace(*in.Name)
		in.Name = &n
	}
	if (id == nil && in.Name == nil) || (in.Name != nil && *in.Name == "") {
		return nil, fmt.Errorf("%w: give the team a name", ErrBadInput)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var saved uuid.UUID
	if id == nil {
		err = tx.QueryRow(ctx, `INSERT INTO mes_teams (name, active, updated_by) VALUES ($1, COALESCE($2, TRUE), $3) RETURNING id`,
			in.Name, in.Active, by).Scan(&saved)
	} else {
		err = tx.QueryRow(ctx, `
			UPDATE mes_teams SET name = COALESCE($2, name), active = COALESCE($3, active), updated_by = $4, updated_at = NOW()
			WHERE id = $1 RETURNING id`, *id, in.Name, in.Active, by).Scan(&saved)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if _, taken := IsUniqueViolation(err); taken {
		return nil, fmt.Errorf("%w: there is already a team called %s", ErrConflict, *in.Name)
	}
	if err != nil {
		return nil, err
	}
	if id != nil && in.Name != nil {
		if _, err := tx.Exec(ctx, `
			UPDATE mes_work_orders SET attrs = attrs || jsonb_build_object('team', $2::text)
			WHERE attrs->>'team_id' = $1 AND attrs->>'team' IS DISTINCT FROM $2`, saved.String(), *in.Name); err != nil {
			return nil, err
		}
	}
	if in.Members != nil {
		if _, err := tx.Exec(ctx, `DELETE FROM mes_team_members WHERE team_id = $1`, saved); err != nil {
			return nil, err
		}
		tag, err := tx.Exec(ctx, `
			INSERT INTO mes_team_members (team_id, technician_id)
			SELECT $1, id FROM mes_technicians WHERE id = ANY($2)`, saved, *in.Members)
		if err != nil {
			return nil, err
		}
		if int(tag.RowsAffected()) != len(*in.Members) {
			return nil, fmt.Errorf("%w: a team is made of people on the maintenance list", ErrBadInput)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return s.getTeam(ctx, saved)
}

// ResolveTeam checks the team named in a work order's attrs and writes its
// name beside it. An empty team_id takes the team off.
func (s *Store) ResolveTeam(ctx context.Context, attrs map[string]any) error {
	raw, sent := attrs["team_id"]
	if !sent {
		delete(attrs, "team") // the name follows the id
		return nil
	}
	text, _ := raw.(string)
	if strings.TrimSpace(text) == "" {
		attrs["team_id"], attrs["team"] = "", ""
		return nil
	}
	id, err := uuid.Parse(strings.TrimSpace(text))
	if err != nil {
		return fmt.Errorf("%w: pick a team from the list", ErrBadInput)
	}
	t, err := s.getTeam(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return fmt.Errorf("%w: pick a team from the list", ErrBadInput)
	}
	if err != nil {
		return err
	}
	attrs["team_id"], attrs["team"] = t.ID.String(), t.Name
	return nil
}

func teamIDOf(attrs map[string]any) string {
	id, _ := attrs["team_id"].(string)
	return id
}

// NotifyTeam tells a team a work order is theirs: each member who has a login,
// and the assignments audience.
func (s *Store) NotifyTeam(ctx context.Context, wo *WorkOrder) {
	id, err := uuid.Parse(teamIDOf(wo.Attrs))
	if err != nil {
		return
	}
	name, _ := wo.Attrs["team"].(string)
	n := Notice{
		Audience: AudienceAssignments,
		Title:    fmt.Sprintf("%s sent to %s", wo.Num, name),
		Message:  fmt.Sprintf("%s on %s (%s priority). Receive its job card to start.", wo.Title, wo.AssetTag, wo.Priority),
		Critical: wo.Priority == "critical",
		Key:      wo.AssetTag,
	}
	s.Notify(ctx, n)
	rows, err := s.pool.Query(ctx, `
		SELECT p.user_id::text FROM mes_team_members m JOIN mes_technicians p ON p.id = m.technician_id
		WHERE m.team_id = $1 AND p.active AND p.user_id IS NOT NULL`, id)
	if err != nil {
		return
	}
	users, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return
	}
	n.Audience = ""
	for _, u := range users {
		n.Recipient = u
		s.Notify(ctx, n)
	}
}
