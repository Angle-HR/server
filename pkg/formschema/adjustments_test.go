package formschema

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestAdjustmentsQuestion(t *testing.T) {
	marked := json.RawMessage(`{"adjustments":true}`)
	decls := []Declaration{{Category: "health_disability", LegalCondition: "employment_law", Purpose: "adjustments"},
		{Category: "religion_belief", LegalCondition: "explicit_consent", Purpose: "monitoring"}}
	build := func(qs ...FormQuestion) ([]FormQuestion, []FieldError) {
		out, _, errs := Build(append(DefaultForm(), qs...), decls, Policy{})
		return out, errs
	}
	// The wording is the product's, whatever was sent, and nobody has to answer.
	loaded := FormQuestion{Section: "eligibility", Type: "long_text", Label: "What is your condition?", HelperText: "In full",
		Required: true, SpecialCategory: "health_disability", Config: marked}
	out, errs := build(loaded)
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	if q := out[len(out)-1]; q.Label != AdjustmentsLabel || q.Description != AdjustmentsDescription || q.HelperText != "" || q.Required || !IsAdjustments(&q) {
		t.Errorf("question: %+v", q)
	}
	if err := ValidateAnswer("long_text", marked, json.RawMessage(`"extra time"`)); err != nil {
		t.Error(err)
	}
	// An ordinary health question keeps its words and is not one.
	plain := loaded
	plain.Config = nil
	if out, errs = build(plain); len(errs) > 0 || out[len(out)-1].Label != plain.Label || IsAdjustments(&out[len(out)-1]) {
		t.Errorf("health question: %+v %v", out[len(out)-1], errs)
	}
	wrong := func(category, typ string) FormQuestion {
		q := loaded
		q.SpecialCategory, q.Type = category, typ
		return q
	}
	for name, qs := range map[string][]FormQuestion{
		"not special":      {wrong("", "long_text")},
		"another category": {wrong("religion_belief", "long_text")},
		"another type":     {wrong("health_disability", "short_text")},
		"twice":            {loaded, loaded},
	} {
		if _, errs = build(qs...); len(errs) != 1 || !strings.HasSuffix(errs[0].Path, ".config") {
			t.Errorf("%s: %v", name, errs)
		}
	}
}
