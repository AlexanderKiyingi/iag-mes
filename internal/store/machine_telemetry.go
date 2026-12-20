package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// MachineReading is one row from mes_machine_telemetry (device ingest hypertable).
type MachineReading struct {
	AssetTag     string          `json:"assetTag"`
	DeviceID     *int64          `json:"deviceId,omitempty"`
	TS           time.Time       `json:"ts"`
	State        string          `json:"state"`
	SpindleRPM   *float64        `json:"spindleRpm,omitempty"`
	FeedRate     *float64        `json:"feedRate,omitempty"`
	TemperatureC *float64        `json:"temperatureC,omitempty"`
	VibrationMmS *float64        `json:"vibrationMmS,omitempty"`
	PressureBar  *float64        `json:"pressureBar,omitempty"`
	PowerKW      *float64        `json:"powerKw,omitempty"`
	GoodCount    *int64          `json:"goodCount,omitempty"`
	RejectCount  *int64          `json:"rejectCount,omitempty"`
	CycleCount   *int64          `json:"cycleCount,omitempty"`
	FaultCode    *string         `json:"faultCode,omitempty"`
	Raw          json.RawMessage `json:"raw,omitempty"`
}

// MachineOEEDaily is one mes_machine_oee_daily rollup row.
type MachineOEEDaily struct {
	AssetTag        string     `json:"assetTag"`
	Day             time.Time  `json:"day"`
	ReadingCount    int        `json:"readingCount"`
	RunningMinutes  int        `json:"runningMinutes"`
	IdleMinutes     int        `json:"idleMinutes"`
	DownMinutes     int        `json:"downMinutes"`
	SetupMinutes    int        `json:"setupMinutes"`
	GoodTotal       int64      `json:"goodTotal"`
	RejectTotal     int64      `json:"rejectTotal"`
	CyclesTotal     int64      `json:"cyclesTotal"`
	Availability    *float64   `json:"availability,omitempty"`
	Performance     *float64   `json:"performance,omitempty"`
	Quality         *float64   `json:"quality,omitempty"`
	OEE             *float64   `json:"oee,omitempty"`
	MaxTemperatureC *float64   `json:"maxTemperatureC,omitempty"`
	AvgSpindleRPM   *float64   `json:"avgSpindleRpm,omitempty"`
	FirstReading    *time.Time `json:"firstReading,omitempty"`
	LastReading     *time.Time `json:"lastReading,omitempty"`
}

const (
	sqlMachineReadingCols = `asset_tag, device_id, ts, state, spindle_rpm, feed_rate,
		temperature_c, vibration_mm_s, pressure_bar, power_kw,
		good_count, reject_count, cycle_count, fault_code, raw`
	maxMachineTrackRows = 50000
)

type scannable interface {
	Scan(dest ...any) error
}

func scanMachineReading(row scannable) (*MachineReading, error) {
	var r MachineReading
	var raw []byte
	err := row.Scan(
		&r.AssetTag, &r.DeviceID, &r.TS, &r.State,
		&r.SpindleRPM, &r.FeedRate, &r.TemperatureC, &r.VibrationMmS,
		&r.PressureBar, &r.PowerKW, &r.GoodCount, &r.RejectCount,
		&r.CycleCount, &r.FaultCode, &raw,
	)
	if err != nil {
		return nil, err
	}
	if len(raw) > 0 {
		r.Raw = json.RawMessage(raw)
	}
	return &r, nil
}

// LatestMachineReading returns the newest hypertable sample for an asset.
func (s *Store) LatestMachineReading(ctx context.Context, assetTag string) (*MachineReading, error) {
	q := `SELECT ` + sqlMachineReadingCols + `
		FROM mes_machine_telemetry WHERE asset_tag = $1
		ORDER BY ts DESC LIMIT 1`
	r, err := scanMachineReading(s.pool.QueryRow(ctx, q, assetTag))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return r, err
}

// TrackMachineReadings returns readings in [from, to], oldest first.
// When after is set, only rows with ts > after are returned (cursor pagination).
func (s *Store) TrackMachineReadings(ctx context.Context, assetTag string, from, to time.Time, limit int, after *time.Time) ([]MachineReading, error) {
	if limit <= 0 {
		limit = 5000
	}
	if limit > maxMachineTrackRows {
		limit = maxMachineTrackRows
	}
	var rows pgx.Rows
	var err error
	if after != nil && !after.IsZero() {
		rows, err = s.pool.Query(ctx, `
			SELECT `+sqlMachineReadingCols+`
			FROM mes_machine_telemetry
			WHERE asset_tag = $1 AND ts > $2 AND ts BETWEEN $3 AND $4
			ORDER BY ts ASC LIMIT $5`, assetTag, *after, from, to, limit)
	} else {
		rows, err = s.pool.Query(ctx, `
			SELECT `+sqlMachineReadingCols+`
			FROM mes_machine_telemetry
			WHERE asset_tag = $1 AND ts BETWEEN $2 AND $3
			ORDER BY ts ASC LIMIT $4`, assetTag, from, to, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MachineReading
	for rows.Next() {
		r, err := scanMachineReading(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

// ListMachineOEEDaily returns mes_machine_oee_daily for one asset in [from, to] (UTC dates).
func (s *Store) ListMachineOEEDaily(ctx context.Context, assetTag string, from, to time.Time) ([]MachineOEEDaily, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT asset_tag, day, reading_count, running_minutes, idle_minutes,
		       down_minutes, setup_minutes, good_total, reject_total, cycles_total,
		       availability, performance, quality, oee,
		       max_temperature_c, avg_spindle_rpm, first_reading, last_reading
		FROM mes_machine_oee_daily
		WHERE asset_tag = $1 AND day >= $2::date AND day <= $3::date
		ORDER BY day ASC`, assetTag, from.UTC(), to.UTC())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MachineOEEDaily
	for rows.Next() {
		var sum MachineOEEDaily
		if err := rows.Scan(
			&sum.AssetTag, &sum.Day, &sum.ReadingCount, &sum.RunningMinutes, &sum.IdleMinutes,
			&sum.DownMinutes, &sum.SetupMinutes, &sum.GoodTotal, &sum.RejectTotal, &sum.CyclesTotal,
			&sum.Availability, &sum.Performance, &sum.Quality, &sum.OEE,
			&sum.MaxTemperatureC, &sum.AvgSpindleRPM, &sum.FirstReading, &sum.LastReading,
		); err != nil {
			return nil, err
		}
		out = append(out, sum)
	}
	return out, rows.Err()
}
