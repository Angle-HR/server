package formschema

import "encoding/json"

// The adjustments question asks what a candidate needs for the interview. It is special category data, and the one
// health question whose answers the hiring team may read, so what it asks is fixed: a question an employer worded to ask
// for the condition behind the need must not reach them. It is marked in its config, {"adjustments": true}.
// The wording is for counsel to confirm.
const (
	AdjustmentsLabel       = "Do you need any adjustments for the interview?"
	AdjustmentsDescription = "For example, step-free access or extra time. The hiring team will see your answer. You do not need to say why, and you can leave this blank."

	categoryHealth = "health_disability"
)

// IsAdjustments reports whether q is the adjustments question. Anything unclear is not.
func IsAdjustments(q *FormQuestion) bool {
	return q.SpecialCategory == categoryHealth && q.Type == "long_text" && markedAdjustments(q)
}

func markedAdjustments(q *FormQuestion) bool {
	var c struct {
		Adjustments bool `json:"adjustments"`
	}
	return len(q.Config) > 0 && json.Unmarshal(q.Config, &c) == nil && c.Adjustments
}

// fixAdjustments gives the adjustments question its wording, and makes it optional.
func fixAdjustments(q *FormQuestion) {
	if IsAdjustments(q) {
		q.Label, q.Description, q.HelperText, q.Required = AdjustmentsLabel, AdjustmentsDescription, "", false
	}
}

// checkAdjustments refuses the mark on any other question, and a second adjustments question.
func checkAdjustments(qs []FormQuestion) []FieldError {
	var errs []FieldError
	seen := false
	for i := range qs {
		if !markedAdjustments(&qs[i]) {
			continue
		}
		switch {
		case !IsAdjustments(&qs[i]):
			errs = append(errs, pathErr(i, "config", "only a long text question about health or disability can ask for adjustments"))
		case seen:
			errs = append(errs, pathErr(i, "config", "the form already asks for adjustments"))
		}
		seen = true
	}
	return errs
}
