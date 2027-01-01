package applications

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Angle-HR/server/internal/hiring/apply"
	"github.com/Angle-HR/server/internal/sensitive"
	"github.com/Angle-HR/server/pkg/formschema"
	"github.com/Angle-HR/server/pkg/rbac"
)

// Special category answers (health, race, religion, criminal records) are sealed in a store of their own and are
// never part of an application's answers. There are three ways to read them, all recorded in the audit log:
//
//   - what adjustments a candidate needs, by the people hiring for the job (Adjustments);
//   - one candidate's health and criminal records answers, as a case: with a reason, by whoever holds the permission for
//     the category, which is Legal and the DPO (SpecialAnswers);
//   - a job's race and religion answers as totals, with small groups hidden: Founder, Legal and the DPO (SpecialSummary).
//
// Nobody reads a named candidate's race or religion answer (rbac.FormEDIViewNamed is never granted), and biometric
// answers cannot be read at all.

// Special categories that can be read.
const (
	categoryHealth   = "health_disability"
	categoryCriminal = "criminal_records"
	categoryRace     = "race_ethnicity"
	categoryReligion = "religion_belief"
)

// namedCategories are the categories readable for one candidate, each with the permission it takes.
var namedCategories = []struct {
	category string
	perm     rbac.Permission
}{
	{categoryCriminal, rbac.FormVettingViewReport},
	{categoryHealth, rbac.FormAdjustmentsViewHealth},
}

// totalledCategories are the categories readable only as totals.
var totalledCategories = []string{categoryRace, categoryReligion}

// MinSpecialGroup is the smallest group a summary gives a number for.
const MinSpecialGroup = 10

// SpecialReasons are the reasons for opening a candidate's answers. They are a list because the audit log outlives the
// candidate's data: words typed there could name them or say what the answer was.
var SpecialReasons = []string{
	"arrange_adjustments", // working out an adjustment the candidate needs
	"candidate_request",   // the candidate asked for their data, or to correct or erase it
	"complaint_or_claim",  // a complaint or a legal claim, made or expected
	"legal_duty",          // a check the law asks for in this role
	"compliance_review",   // checking that the data is collected and kept as it should be
}

// ErrNoSpecial: this region cannot open special category answers.
var ErrNoSpecial = errors.New("applications: special category answers cannot be read here")

// Opener decrypts special category answers with the keys of a region. *sensitive.Keyring implements it.
type Opener interface {
	Has(region string) bool
	Open(region string, s sensitive.Sealed, aad string) ([]byte, error)
}

// SealedAnswer is a special category answer as the store returns it, still encrypted.
type SealedAnswer struct {
	AppID, FormID           string
	FormVersion             int
	QuestionID, Category    string
	LegalCondition, Purpose string
	RetentionUntil          time.Time
	Sealed                  sensitive.Sealed
}

// SpecialRead asks the store for one application's special category answers and to record the read.
type SpecialRead struct {
	JobID, AppID, ActorID string
	Categories            []string // the only ones returned
	Reason                string
	// Adjustments records a read of what the candidate needs, which takes no reason, and not a case.
	Adjustments bool
}

// SpecialTotals asks the store for a job's special category answers, to be counted, and to record the read.
type SpecialTotals struct {
	JobID, ActorID string
	Categories     []string
}

// SpecialStore keeps the sealed answers. Both reads write their audit entry in the same transaction: when it cannot
// be written, nothing is returned. Deleted applications are left out.
type SpecialStore interface {
	// SpecialAnswers returns ErrNotFound when the application is not on the job.
	SpecialAnswers(ctx context.Context, tenantID string, in SpecialRead) ([]SealedAnswer, error)
	JobSpecialAnswers(ctx context.Context, tenantID string, in SpecialTotals) ([]SealedAnswer, error)
}

// SpecialAnswer is one opened answer, with why the company may hold it.
type SpecialAnswer struct {
	QuestionID     string `json:"question_id"`
	Label          string `json:"label"`
	Type           string `json:"type"`
	Category       string `json:"category"`
	LegalCondition string `json:"legal_condition"`
	Purpose        string `json:"purpose"`
	// Answer is what the candidate sent: text, an option id or a list of option ids, by the question's type.
	Answer json.RawMessage `json:"answer" swaggertype:"object"`
	// Choices are the labels of the chosen options, for a choice question.
	Choices        []string  `json:"choices,omitempty"`
	RetentionUntil time.Time `json:"retention_until"`
}

// SpecialAnswers are the answers of one candidate the caller may read.
type SpecialAnswers struct {
	// Categories are the ones the caller may read, answered or not.
	Categories []string        `json:"categories"`
	Answers    []SpecialAnswer `json:"answers"`
}

// Adjustments is what a candidate said they need for the interview.
type Adjustments struct {
	// Needs is empty when they asked for nothing, or were not asked.
	Needs string `json:"needs"`
}

// SpecialGroup is how many candidates chose an option. Count is missing when the group is hidden.
type SpecialGroup struct {
	OptionID string `json:"option_id"`
	Label    string `json:"label"`
	Count    *int   `json:"count,omitempty"`
	Hidden   bool   `json:"hidden"`
}

// SpecialQuestion is one question's totals.
type SpecialQuestion struct {
	QuestionID string         `json:"question_id"`
	Label      string         `json:"label"`
	Category   string         `json:"category"`
	Groups     []SpecialGroup `json:"groups"`
}

// SpecialSummary is a job's race and religion answers as totals.
type SpecialSummary struct {
	// MinGroup is the smallest group shown: a hidden one is smaller, or is hidden so a smaller one cannot be worked out.
	MinGroup  int               `json:"min_group"`
	Questions []SpecialQuestion `json:"questions"`
}

func (s *Service) canOpenSpecial(region string) bool {
	return s.Special != nil && s.Opener != nil && s.Opener.Has(region)
}

// SpecialAnswers opens one candidate's special category answers, of the categories the caller holds a permission for.
// The reason is one of SpecialReasons and goes to the audit log with who asked and the categories, never an answer.
func (s *Service) SpecialAnswers(ctx context.Context, c Caller, jobID, appID, reason string) (*SpecialAnswers, error) {
	if _, err := s.jobAccess(ctx, c, jobID); err != nil {
		return nil, err
	}
	categories := []string{}
	for _, n := range namedCategories {
		if has(c, n.perm) {
			categories = append(categories, n.category)
		}
	}
	if len(categories) == 0 {
		return nil, forbidden("you cannot read sensitive answers")
	}
	if !slices.Contains(SpecialReasons, reason) {
		return nil, invalid("reason", "choose a reason: "+strings.Join(SpecialReasons, ", "))
	}
	answers, err := s.readSpecial(ctx, c, SpecialRead{JobID: jobID, AppID: appID, ActorID: c.UserID,
		Categories: categories, Reason: reason}, nil)
	if err != nil {
		return nil, err
	}
	return &SpecialAnswers{Categories: categories, Answers: answers}, nil
}

// Adjustments returns what adjustments a candidate needs: the answer to the adjustments question, and no other health
// answer. The people hiring for the job read it, and whoever may on every job.
func (s *Service) Adjustments(ctx context.Context, c Caller, jobID, appID string) (*Adjustments, error) {
	a, err := s.jobAccess(ctx, c, jobID)
	if err != nil {
		return nil, err
	}
	if !has(c, rbac.FormAdjustmentsViewNeeds) || (!onJob(c, a) && !has(c, rbac.FormAdjustmentsViewNeedsAny)) {
		return nil, forbidden("you can see adjustments only for candidates of jobs you are assigned to")
	}
	answers, err := s.readSpecial(ctx, c, SpecialRead{JobID: jobID, AppID: appID, ActorID: c.UserID,
		Categories: []string{categoryHealth}, Adjustments: true}, formschema.IsAdjustments)
	if err != nil {
		return nil, err
	}
	out := &Adjustments{}
	for _, v := range answers {
		if err = json.Unmarshal(v.Answer, &out.Needs); err != nil {
			return nil, fmt.Errorf("applications: adjustments answer of application %s is not text", appID)
		}
	}
	return out, nil
}

// readSpecial reads and opens the answers of one application. With only, an answer to any other question stays sealed.
func (s *Service) readSpecial(ctx context.Context, c Caller, in SpecialRead, only func(*formschema.FormQuestion) bool) ([]SpecialAnswer, error) {
	if !formschema.IsUUID(in.AppID) {
		return nil, ErrNotFound
	}
	if !s.canOpenSpecial(c.Region) {
		return nil, ErrNoSpecial
	}
	rows, err := s.Special.SpecialAnswers(ctx, c.OrgID, in)
	if err != nil {
		return nil, err
	}
	out, forms := []SpecialAnswer{}, s.frozenForms(c.OrgID)
	for _, row := range rows {
		q, err := forms.question(ctx, row)
		if err != nil {
			return nil, err
		}
		if only != nil && !only(&q) {
			continue
		}
		raw, err := s.openSpecial(c, row)
		if err != nil {
			return nil, err
		}
		a := SpecialAnswer{QuestionID: row.QuestionID, Label: q.Label, Type: q.Type, Category: row.Category,
			LegalCondition: row.LegalCondition, Purpose: row.Purpose, Answer: raw, RetentionUntil: row.RetentionUntil}
		if opts := questionOptions(q); len(opts) > 0 {
			chosen := chosenOptions(raw)
			for _, o := range opts {
				if chosen[o.ID] {
					a.Choices = append(a.Choices, o.Label)
				}
			}
		}
		out = append(out, a)
	}
	return out, nil
}

// SpecialSummary counts a job's race and religion answers by option. Groups under MinSpecialGroup are hidden, and no
// total is given, so a hidden group cannot be worked out. Written answers are not counted or mentioned.
func (s *Service) SpecialSummary(ctx context.Context, c Caller, jobID string) (*SpecialSummary, error) {
	if _, err := s.jobAccess(ctx, c, jobID); err != nil {
		return nil, err
	}
	if !has(c, rbac.FormEDIViewAggregate) {
		return nil, forbidden("you cannot read diversity totals")
	}
	if !s.canOpenSpecial(c.Region) {
		return nil, ErrNoSpecial
	}
	rows, err := s.Special.JobSpecialAnswers(ctx, c.OrgID, SpecialTotals{JobID: jobID, ActorID: c.UserID,
		Categories: totalledCategories})
	if err != nil {
		return nil, err
	}
	// The newest version of a form comes last, so its labels are the ones kept. Option ids outlive a label.
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].FormVersion < rows[j].FormVersion })
	type tally struct {
		q      SpecialQuestion
		order  []string
		labels map[string]string
		counts map[string]int
	}
	forms := s.frozenForms(c.OrgID)
	byID := map[string]*tally{}
	var ids []string
	for _, row := range rows {
		q, err := forms.question(ctx, row)
		if err != nil {
			return nil, err
		}
		opts := questionOptions(q)
		if len(opts) == 0 {
			continue
		}
		raw, err := s.openSpecial(c, row)
		if err != nil {
			return nil, err
		}
		t := byID[row.QuestionID]
		if t == nil {
			t = &tally{labels: map[string]string{}, counts: map[string]int{}}
			byID[row.QuestionID] = t
			ids = append(ids, row.QuestionID)
		}
		t.q = SpecialQuestion{QuestionID: row.QuestionID, Label: q.Label, Category: row.Category}
		for _, o := range opts {
			if _, known := t.labels[o.ID]; !known {
				t.order = append(t.order, o.ID)
			}
			t.labels[o.ID] = o.Label
		}
		for id := range chosenOptions(raw) {
			t.counts[id]++
		}
	}
	out := &SpecialSummary{MinGroup: MinSpecialGroup, Questions: []SpecialQuestion{}}
	for _, id := range ids {
		t := byID[id]
		for _, o := range t.order {
			n := t.counts[o]
			t.q.Groups = append(t.q.Groups, SpecialGroup{OptionID: o, Label: t.labels[o], Count: &n})
		}
		hideSmallGroups(t.q.Groups)
		out.Questions = append(out.Questions, t.q)
	}
	sort.SliceStable(out.Questions, func(i, j int) bool { return out.Questions[i].Category < out.Questions[j].Category })
	return out, nil
}

// hideSmallGroups hides every group under MinSpecialGroup, none included: that nobody chose an option says something
// about everybody. When only one is hidden the smallest shown goes too, because one alone can be worked out from the
// number of applicants.
func hideSmallGroups(groups []SpecialGroup) {
	hidden, smallest := 0, -1
	for i := range groups {
		if *groups[i].Count < MinSpecialGroup {
			groups[i].Count, groups[i].Hidden = nil, true
			hidden++
			continue
		}
		if smallest < 0 || *groups[i].Count < *groups[smallest].Count {
			smallest = i
		}
	}
	if hidden == 1 && smallest >= 0 {
		groups[smallest].Count, groups[smallest].Hidden = nil, true
	}
}

// openSpecial decrypts one answer. Errors name the question, never what is in it.
func (s *Service) openSpecial(c Caller, row SealedAnswer) (json.RawMessage, error) {
	raw, err := s.Opener.Open(c.Region, row.Sealed, apply.SealAAD(c.OrgID, row.AppID, row.QuestionID))
	if errors.Is(err, sensitive.ErrNoKey) {
		return nil, ErrNoSpecial
	}
	if err != nil {
		return nil, fmt.Errorf("applications: open special category answer of application %s, question %s: %w", row.AppID, row.QuestionID, err)
	}
	return raw, nil
}

// frozenForms reads each frozen form version once.
type frozenForms struct {
	s        *Service
	tenantID string
	seen     map[string]map[string]formschema.FormQuestion
}

func (s *Service) frozenForms(tenantID string) *frozenForms {
	return &frozenForms{s: s, tenantID: tenantID, seen: map[string]map[string]formschema.FormQuestion{}}
}

func (f *frozenForms) question(ctx context.Context, row SealedAnswer) (formschema.FormQuestion, error) {
	key := fmt.Sprintf("%s/%d", row.FormID, row.FormVersion)
	byID, ok := f.seen[key]
	if !ok {
		qs, err := f.s.Jobs.FrozenQuestions(ctx, f.tenantID, row.FormID, row.FormVersion)
		// A version this service no longer knows leaves the answer without its label; it can still be read.
		if err != nil && !errors.Is(err, ErrNotFound) {
			return formschema.FormQuestion{}, fmt.Errorf("applications: form of application: %w", err)
		}
		byID = make(map[string]formschema.FormQuestion, len(qs))
		for _, q := range qs {
			byID[q.ID] = q
		}
		f.seen[key] = byID
	}
	return byID[row.QuestionID], nil
}

// questionOptions returns the options of a choice question, and none for any other.
func questionOptions(q formschema.FormQuestion) []formschema.Option {
	var cfg struct {
		Options []formschema.Option `json:"options"`
	}
	if len(q.Config) == 0 || json.Unmarshal(q.Config, &cfg) != nil {
		return nil
	}
	return cfg.Options
}

// chosenOptions reads the answer of a choice question: one option id, or a list of them.
func chosenOptions(raw json.RawMessage) map[string]bool {
	var ids []string
	if json.Unmarshal(raw, &ids) != nil {
		var id string
		if json.Unmarshal(raw, &id) != nil {
			return nil
		}
		ids = []string{id}
	}
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out
}
