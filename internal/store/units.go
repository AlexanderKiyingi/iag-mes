package store

import (
	"context"
	"log"
	"strings"

	"github.com/alvor-technologies/iag-platform-go/uom"
	"github.com/jackc/pgx/v5"
)

// canonicalUnit maps a free-text unit to its catalogue code. A label the
// catalogue does not know is kept as typed (and logged): a reading is never
// refused over its unit.
func canonicalUnit(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if code, ok := uom.Default().Canonical(raw); ok {
		return code
	}
	log.Printf("mes: unit %q is not in the unit catalogue; kept as typed", raw)
	return raw
}

// normaliseReading expresses value (reported in unit) in anchor, the unit
// the metric was first recorded in. ok is false when there is nothing to
// convert to or the units are not in the same family; the caller then keeps
// the value as reported.
func normaliseReading(value float64, unit, anchor string) (float64, string, bool) {
	if unit == "" || anchor == "" {
		return value, unit, unit != ""
	}
	if unit == anchor {
		return value, anchor, true
	}
	v, err := uom.Default().ConvertValue(value, unit, anchor)
	if err != nil {
		log.Printf("mes: cannot convert a reading from %q to %q: %v", unit, anchor, err)
		return 0, "", false
	}
	return v, anchor, true
}

// prepareReading canonicalises the unit and fills the normalised value in
// the metric's established unit (the one on its latest reading).
func (s *Store) prepareReading(ctx context.Context, p *TelemetryPoint) {
	p.Unit = canonicalUnit(p.Unit)
	p.ValueNormalised, p.UnitNormalised = nil, ""
	var anchor string
	err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(NULLIF(unit_normalised, ''), unit)
		FROM mes_asset_telemetry_latest WHERE asset_tag = $1 AND metric = $2`,
		p.AssetTag, p.Metric).Scan(&anchor)
	if err != nil && err != pgx.ErrNoRows {
		log.Printf("mes: reading anchor lookup failed: %v", err)
		return
	}
	if v, u, ok := normaliseReading(p.Value, p.Unit, anchor); ok {
		p.ValueNormalised, p.UnitNormalised = &v, u
	}
}

// EffectiveValue is what rules and meter maths compare: the normalised
// value when there is one, else the value as reported.
func (p TelemetryPoint) EffectiveValue() float64 {
	if p.ValueNormalised != nil {
		return *p.ValueNormalised
	}
	return p.Value
}
