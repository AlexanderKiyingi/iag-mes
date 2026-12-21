package store

import (
	"math"
	"testing"
	"time"
)

func TestCanonicalUnit(t *testing.T) {
	for in, want := range map[string]string{
		"°F": "degF", "°C": "degC", "hrs": "h", "%": "pct", "bar": "bar",
		"": "", "  ": "", "wobbles": "wobbles", // unknown labels are kept
	} {
		if got := canonicalUnit(in); got != want {
			t.Errorf("canonicalUnit(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNormaliseReading(t *testing.T) {
	v, u, ok := normaliseReading(212, "degF", "degC")
	if !ok || u != "degC" || math.Abs(v-100) > 1e-6 {
		t.Errorf("212 degF -> %v %q %v", v, u, ok)
	}
	if v, u, ok := normaliseReading(90, "min", "h"); !ok || u != "h" || math.Abs(v-1.5) > 1e-9 {
		t.Errorf("90 min -> %v %q %v", v, u, ok)
	}
	// First reading of a metric: it sets its own unit.
	if v, u, ok := normaliseReading(5, "bar", ""); !ok || u != "bar" || v != 5 {
		t.Errorf("first reading: %v %q %v", v, u, ok)
	}
	// bar to psi is not in the catalogue, and a cross-family pair is refused:
	// no normalised value, the reading stays as reported.
	if _, _, ok := normaliseReading(5, "bar", "psi"); ok {
		t.Error("bar -> psi should not normalise")
	}
	if _, _, ok := normaliseReading(5, "kg", "degC"); ok {
		t.Error("kg -> degC should not normalise")
	}
	// No unit at all: nothing to say.
	if _, _, ok := normaliseReading(5, "", ""); ok {
		t.Error("unitless reading should not normalise")
	}
}

func TestEffectiveValue(t *testing.T) {
	n := 100.0
	if (TelemetryPoint{Value: 212, ValueNormalised: &n}).EffectiveValue() != 100 {
		t.Error("normalised value should win")
	}
	if (TelemetryPoint{Value: 212}).EffectiveValue() != 212 {
		t.Error("reported value is the fallback")
	}
}

func TestTelemetryNormalisedOnWrite(t *testing.T) {
	s, ctx := assetDeletePool(t)
	tag := newMachine(t, s, ctx)
	at := time.Now().UTC()
	// First reading in °C fixes the metric's unit; a later one in °F is stored
	// as reported and also in °C.
	if err := s.InsertTelemetryPoint(ctx, TelemetryPoint{AssetTag: tag, Metric: "bearing_temp", Value: 80, Unit: "°C", RecordedAt: at.Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertTelemetryPoint(ctx, TelemetryPoint{AssetTag: tag, Metric: "bearing_temp", Value: 212, Unit: "°F", RecordedAt: at}); err != nil {
		t.Fatal(err)
	}
	latest, err := s.ListTelemetry(ctx, tag)
	if err != nil || len(latest) != 1 {
		t.Fatalf("latest: %v %v", latest, err)
	}
	p := latest[0]
	if p.Unit != "degF" || p.Value != 212 || p.UnitNormalised != "degC" || p.ValueNormalised == nil || math.Abs(*p.ValueNormalised-100) > 1e-3 {
		t.Errorf("latest: %+v", p)
	}
	hist, err := s.ListTelemetryHistory(ctx, tag, "bearing_temp", at.Add(-time.Hour), 10)
	if err != nil || len(hist) != 2 {
		t.Fatalf("history: %v %v", hist, err)
	}
}
