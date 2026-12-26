package store

import (
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestDuplicateKeySaysWhichValueIsTaken(t *testing.T) {
	dup := func(detail string) error {
		return fmt.Errorf("insert: %w", &pgconn.PgError{Code: "23505", Detail: detail})
	}
	for _, c := range []struct {
		err  error
		want string
		ok   bool
	}{
		{dup("Key (code)=(PM-1) already exists."), `code "PM-1" is already used`, true},
		{dup("Key (serial_no)=(A (2)) already exists."), `serial no "A (2)" is already used`, true},
		{dup("Key (plant_code, code)=(acp, z1) already exists."), "this is already recorded", true},
		{dup("Key (lower(code))=(pm-1) already exists."), "this is already recorded", true},
		{dup(""), "this is already recorded", true},
		{dup("Key (num)=(WO-1) already exists."), "", false},
		{&pgconn.PgError{Code: "23514"}, "", false},
		{errors.New("other"), "", false},
	} {
		if got, ok := DuplicateKey(c.err); got != c.want || ok != c.ok {
			t.Errorf("DuplicateKey(%v) = %q, %v; want %q, %v", c.err, got, ok, c.want, c.ok)
		}
	}
}

func TestDuplicateProcedureCodeIsNamed(t *testing.T) {
	s, ctx := assetDeletePool(t)
	const code = "DUP-PROCEDURE-TEST"
	add := func() error {
		_, err := s.pool.Exec(ctx, `INSERT INTO mes_pm_templates (code, name) VALUES ($1, 'x')`, code)
		return err
	}
	t.Cleanup(func() { _, _ = s.pool.Exec(ctx, `DELETE FROM mes_pm_templates WHERE code = $1`, code) })
	if err := add(); err != nil {
		t.Fatal(err)
	}
	if msg, ok := DuplicateKey(add()); !ok || msg != `code "DUP-PROCEDURE-TEST" is already used` {
		t.Fatalf("message %q, %v", msg, ok)
	}
}
