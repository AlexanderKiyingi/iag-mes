package store

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestRequestReasons(t *testing.T) {
	st, ctx := phase2Store(t)
	code := "T" + strings.ToUpper(uuid.NewString()[:6])
	label := "Reason " + code
	str := func(v string) *string { return &v }

	made, err := st.SaveRequestReason(ctx, "", RequestReasonInput{Code: " " + strings.ToLower(code) + " ", Label: str(" " + label + " ")}, "Sup")
	if err != nil || made.Code != code || made.Label != label || !made.Active {
		t.Fatalf("make: %+v %v", made, err)
	}
	for name, in := range map[string]RequestReasonInput{
		"no label":   {Code: "ZZ"},
		"blank":      {Code: "ZZ", Label: str(" ")},
		"no code":    {Label: str("x")},
		"odd code":   {Code: "A B", Label: str("x")},
		"long label": {Code: "ZZ", Label: str(strings.Repeat("x", 121))},
	} {
		if _, err := st.SaveRequestReason(ctx, "", in, "Sup"); !errors.Is(err, ErrBadInput) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if _, err := st.SaveRequestReason(ctx, "", RequestReasonInput{Code: code, Label: str("Another " + code)}, "Sup"); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "code "+code) {
		t.Fatalf("same code: %v", err)
	}
	if _, err := st.SaveRequestReason(ctx, "", RequestReasonInput{Code: code + "B", Label: str(strings.ToLower(label))}, "Sup"); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "on the list") {
		t.Fatalf("same words: %v", err)
	}
	if _, err := st.SaveRequestReason(ctx, "NOPE-"+code[:4], RequestReasonInput{Label: str("x " + code)}, "Sup"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown: %v", err)
	}

	// A request keeps the code and the words, and hands both to its work order.
	_, tag := machine(t, st, ctx)
	if _, err := st.CreateFaultReport(ctx, FaultReportInput{AssetTag: tag, Title: "Noisy", ReasonCode: "NOT-THERE"}, "Op"); !errors.Is(err, ErrBadInput) {
		t.Fatalf("unknown reason: %v", err)
	}
	off := false
	if r, err := st.SaveRequestReason(ctx, strings.ToLower(code), RequestReasonInput{Active: &off}, "Sup"); err != nil || r.Active || r.Label != label {
		t.Fatalf("switch off: %+v %v", r, err)
	}
	report, err := st.CreateFaultReport(ctx, FaultReportInput{AssetTag: tag, Title: "Noisy", ReasonCode: strings.ToLower(code)}, "Op")
	if err != nil || report.Attrs["reason_code"] != code || report.Attrs["reason"] != label {
		t.Fatalf("report: %+v %v", report, err)
	}
	wo, _, err := st.ConvertFaultReport(ctx, report.ID, FaultReportConvert{}, "Sup")
	if err != nil || wo.Attrs["reason_code"] != code || wo.Attrs["reason"] != label {
		t.Fatalf("work order: %+v %v", wo, err)
	}
	plain, err := st.CreateFaultReport(ctx, FaultReportInput{AssetTag: tag, Title: "Older app"}, "Op")
	if err != nil {
		t.Fatal(err)
	}
	if _, has := plain.Attrs["reason_code"]; has {
		t.Fatalf("no reason given: %+v", plain.Attrs)
	}

	list, err := st.ListRequestReasons(ctx)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for i, r := range list {
		seen[r.Code] = true
		if i > 0 && r.Active && !list[i-1].Active {
			t.Fatal("reasons in use come first")
		}
	}
	if !seen["BRG"] || !seen["OTH"] || !seen[code] {
		t.Fatalf("list: %v", seen)
	}
}
