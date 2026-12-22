package store

import (
	"math"
	"testing"

	"github.com/alvor-technologies/iag-platform-go/uom"
)

// A unit Finance adds after this service was built must be understood without
// a redeploy: its label canonicalises and a reading converts into the metric's
// unit.
func TestFinanceUnitCanonicalisesAndNormalises(t *testing.T) {
	t.Cleanup(func() { uom.Apply(nil, nil) })

	if got := canonicalUnit("ppb"); got != "ppb" {
		t.Fatalf("before apply: %q", got)
	}
	if _, _, ok := normaliseReading(50, "ppb", "ppm"); ok {
		t.Fatal("ppb should not normalise before Finance lists it")
	}

	uom.Apply(
		[]uom.Unit{{Code: "ppb", Name: "Parts per billion", Symbol: "ppb", Family: uom.Ratio, ToRef: 0.0000001, Decimals: 2, Active: true}},
		map[string]string{"parts per billion": "ppb"},
	)
	if got := canonicalUnit("Parts per Billion"); got != "ppb" {
		t.Fatalf("alias: canonicalUnit = %q", got)
	}
	v, u, ok := normaliseReading(50, "ppb", "ppm")
	if !ok || u != "ppm" || math.Abs(v-0.05) > 1e-9 {
		t.Fatalf("50 ppb -> %v %q %v", v, u, ok)
	}

	uom.Apply(nil, map[string]string{"deg c": "degC"})
	if got := canonicalUnit("deg C"); got != "degC" {
		t.Fatalf("deg C -> %q", got)
	}
}
