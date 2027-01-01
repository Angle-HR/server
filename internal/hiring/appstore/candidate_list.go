package appstore

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Angle-HR/server/internal/hiring/applications"
)

var _ applications.CandidateListStore = (*Store)(nil)

// JobsWithApplications implements applications.CandidateListStore.
func (s *Store) JobsWithApplications(ctx context.Context, tenantID string) ([]string, error) {
	var out []string
	err := s.inTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT DISTINCT job_id::text FROM hiring.applications WHERE tenant_id = $1::uuid`, tenantID)
		if err != nil {
			return fmt.Errorf("appstore: jobs with applications: %w", err)
		}
		if out, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			return fmt.Errorf("appstore: jobs with applications: %w", err)
		}
		return nil
	})
	return out, err
}

// Every candidates query starts here. visible is each application of the jobs the caller may see ($2), with the
// person it belongs to and its group: active, hired or closed (rejected or withdrawn). An open application without a stage is in Applied; a withdrawn one never has a stage.
const candidatesCTE = `
WITH visible AS (
    SELECT a.id, a.job_id, a.candidate_name, a.candidate_email, a.candidate_country, a.source, a.submitted_at,
           lower(a.candidate_email) AS person,
           CASE WHEN a.status = 'hired' THEN 'hired' WHEN a.status IN ('rejected', 'withdrawn') THEN 'closed' ELSE 'active' END AS grp,
           CASE a.status WHEN 'withdrawn' THEN 'Withdrawn' WHEN 'hired' THEN 'Hired' WHEN 'rejected' THEN 'Disqualified'
                ELSE COALESCE(s.name, 'Applied') END AS stage,
           CASE a.status WHEN 'withdrawn' THEN 'withdrawn' WHEN 'hired' THEN 'hired' WHEN 'rejected' THEN 'disqualified'
                ELSE COALESCE(s.kind, 'applied') END AS stage_kind,
           COALESCE(s.position, 0) AS stage_position
    FROM hiring.applications a
    LEFT JOIN hiring.app_job_stages s ON s.id = a.stage_id
    WHERE a.tenant_id = $1::uuid AND a.job_id = ANY($2::uuid[])
)`

// The one tab a person is in, over all their visible applications.
const candidateTab = `CASE WHEN bool_or(grp = 'active') %[1]s THEN 'active' WHEN bool_or(grp = 'hired') %[1]s THEN 'hired' ELSE 'disqualified' END`

// Every filter is checked against the same application. $3 search, $4 whether jobs are filtered, $5 job ids,
// $6 stage names, $7 sources, $8 applied from.
const candidatesMatch = `
      ($3::text = '' OR v.candidate_name ILIKE '%' || $3::text || '%' OR v.candidate_email ILIKE '%' || $3::text || '%')
  AND (NOT $4::boolean OR v.job_id = ANY($5::uuid[]))
  AND (cardinality($6::text[]) = 0 OR lower(v.stage) = ANY($6::text[]))
  AND (cardinality($7::text[]) = 0 OR v.source = ANY($7::text[]))
  AND ($8::timestamptz IS NULL OR v.submitted_at >= $8::timestamptz)`

// shown picks the application of each person's row: the newest match, and in All an active one before a hired one
// before any other. In the Active and Hired tabs only applications of that group can be shown, and in Interview only
// those in an interview stage, which are always open (a closed one has its own stage kind). The person's tab and
// number of applications are window functions: joining them back made a search slow, as its size cannot be estimated.
var listCandidatesSQL = candidatesCTE + `, placed AS (
    SELECT *, count(*) OVER person_window - 1 AS others, ` + fmt.Sprintf(candidateTab, "OVER person_window") + ` AS tab
    FROM visible WINDOW person_window AS (PARTITION BY person)
), shown AS (
    SELECT DISTINCT ON (v.person) v.*
    FROM placed v
    WHERE ($9::text IN ('all', 'interview') OR v.tab = $9::text)
      AND ($9::text <> 'interview' OR v.stage_kind = 'interview')
      AND ($9::text NOT IN ('active', 'hired') OR v.grp = $9::text)
      AND ` + candidatesMatch + `
    ORDER BY v.person, CASE v.grp WHEN 'active' THEN 0 WHEN 'hired' THEN 1 ELSE 2 END, v.submitted_at DESC, v.id DESC
)
SELECT candidate_name, candidate_email, candidate_country::text, id::text, job_id::text, stage, stage_kind, submitted_at, others
FROM shown `

// The page after the cursor ($10 submitted at, or the name; $11 id), per order. $12 is the page size.
var candidatesOrder = map[string]string{
	applications.SortNewest: `WHERE $11::text = '' OR (submitted_at, id) < (NULLIF($10::text, '')::timestamptz, NULLIF($11::text, '')::uuid)
ORDER BY submitted_at DESC, id DESC LIMIT $12::int`,
	applications.SortOldest: `WHERE $11::text = '' OR (submitted_at, id) > (NULLIF($10::text, '')::timestamptz, NULLIF($11::text, '')::uuid)
ORDER BY submitted_at, id LIMIT $12::int`,
	applications.SortName: `WHERE $11::text = '' OR (lower(candidate_name), id) > (lower($10::text), NULLIF($11::text, '')::uuid)
ORDER BY lower(candidate_name), id LIMIT $12::int`,
}

var countCandidatesSQL = candidatesCTE + `, people AS (
    SELECT ` + fmt.Sprintf(candidateTab, "") + ` AS tab, bool_or(stage_kind = 'interview') AS interview FROM visible GROUP BY person
)
SELECT count(*) FILTER (WHERE tab = 'active')::int, count(*) FILTER (WHERE interview)::int, count(*) FILTER (WHERE tab = 'hired')::int,
       count(*) FILTER (WHERE tab = 'disqualified')::int, count(*)::int FROM people`

const candidateStagesSQL = candidatesCTE + `
SELECT min(stage), stage_kind FROM visible GROUP BY lower(stage), stage_kind
ORDER BY CASE stage_kind WHEN 'hired' THEN 1 WHEN 'disqualified' THEN 2 WHEN 'withdrawn' THEN 3 ELSE 0 END,
         min(stage_position), lower(min(stage))`

const candidateSourcesSQL = `
SELECT DISTINCT source FROM hiring.applications WHERE tenant_id = $1::uuid AND job_id = ANY($2::uuid[]) ORDER BY source`

// The jobs of the other applications of a page's people, in one query. $3 people, $4 the applications their rows show.
const candidateOtherJobsSQL = candidatesCTE + `
SELECT person, job_id::text FROM visible WHERE person = ANY($3::text[]) AND id <> ALL($4::uuid[])
GROUP BY person, job_id ORDER BY person, max(submitted_at) DESC, job_id`

// Everything one person ($3) applied to except one application ($4).
const personApplicationsSQL = candidatesCTE + `
SELECT id::text, job_id::text, stage, stage_kind, submitted_at FROM visible WHERE person = $3::text AND id <> $4::uuid
ORDER BY CASE grp WHEN 'active' THEN 0 WHEN 'hired' THEN 1 ELSE 2 END, submitted_at DESC, id DESC`

const anyCandidateSQL = candidatesCTE + `
SELECT EXISTS (SELECT 1 FROM visible v WHERE ` + candidatesMatch + `)`

// ListCandidates implements applications.CandidateListStore.
func (s *Store) ListCandidates(ctx context.Context, tenantID string, q applications.CandidateStoreQuery) (*applications.CandidatePage, error) {
	order, ok := candidatesOrder[q.Sort]
	if !ok {
		return nil, fmt.Errorf("appstore: unknown candidates order %q", q.Sort)
	}
	page := &applications.CandidatePage{}
	err := s.inTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		var from *time.Time
		if !q.AppliedFrom.IsZero() {
			from = &q.AppliedFrom
		}
		match := []any{tenantID, q.VisibleJobs, likeEscaper.Replace(q.Search), q.JobIDs != nil, list(q.JobIDs), list(q.Stages), list(q.Sources), from}
		after := ""
		switch {
		case q.AfterID == "":
		case q.Sort == applications.SortName:
			err := tx.QueryRow(ctx, `SELECT candidate_name FROM hiring.applications WHERE id = $1::uuid AND tenant_id = $2::uuid`, q.AfterID, tenantID).Scan(&after)
			if errors.Is(err, pgx.ErrNoRows) {
				return applications.ErrCandidateCursor
			}
			if err != nil {
				return fmt.Errorf("appstore: candidates cursor: %w", err)
			}
		default:
			after = q.AfterTime.UTC().Format(time.RFC3339Nano)
		}
		rows, err := tx.Query(ctx, listCandidatesSQL+order, append(match[:len(match):len(match)], q.Tab, after, q.AfterID, q.Limit)...)
		if err != nil {
			return fmt.Errorf("appstore: list candidates: %w", err)
		}
		page.Items, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (c applications.Candidate, err error) {
			err = r.Scan(&c.Name, &c.Email, &c.Country, &c.ApplicationID, &c.JobID, &c.Stage, &c.StageKind, &c.SubmittedAt, &c.OtherApplications)
			return c, err
		})
		if err != nil {
			return fmt.Errorf("appstore: list candidates: %w", err)
		}
		if err = otherJobs(ctx, tx, tenantID, q.VisibleJobs, page.Items); err != nil {
			return err
		}
		if q.AfterID != "" {
			return nil
		}
		if len(page.Items) == 0 && q.Tab != applications.TabAll {
			if err = tx.QueryRow(ctx, anyCandidateSQL, match...).Scan(&page.MatchesInOtherTabs); err != nil {
				return fmt.Errorf("appstore: match candidates in other tabs: %w", err)
			}
		}
		var n applications.CandidateCounts
		if err = tx.QueryRow(ctx, countCandidatesSQL, tenantID, q.VisibleJobs).Scan(&n.Active, &n.Interview, &n.Hired, &n.Disqualified, &n.All); err != nil {
			return fmt.Errorf("appstore: count candidates: %w", err)
		}
		page.Counts = &n
		opts := &applications.CandidateOptions{}
		if rows, err = tx.Query(ctx, candidateStagesSQL, tenantID, q.VisibleJobs); err != nil {
			return fmt.Errorf("appstore: candidate stages: %w", err)
		}
		if opts.Stages, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (st applications.CandidateStage, err error) {
			err = r.Scan(&st.Name, &st.Kind)
			return st, err
		}); err != nil {
			return fmt.Errorf("appstore: candidate stages: %w", err)
		}
		if rows, err = tx.Query(ctx, candidateSourcesSQL, tenantID, q.VisibleJobs); err != nil {
			return fmt.Errorf("appstore: candidate sources: %w", err)
		}
		if opts.Sources, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			return fmt.Errorf("appstore: candidate sources: %w", err)
		}
		page.Options = opts
		return nil
	})
	if err != nil {
		return nil, err
	}
	return page, nil
}

// OtherApplications implements applications.CandidateListStore.
func (s *Store) OtherApplications(ctx context.Context, tenantID string, visibleJobs []string, jobID, appID string) ([]applications.PersonApplication, error) {
	var out []applications.PersonApplication
	err := s.inTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		var person string
		err := tx.QueryRow(ctx, `SELECT lower(candidate_email) FROM hiring.applications WHERE id = $1::uuid AND job_id = $2::uuid AND tenant_id = $3::uuid`,
			appID, jobID, tenantID).Scan(&person)
		if errors.Is(err, pgx.ErrNoRows) {
			return applications.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("appstore: other applications: %w", err)
		}
		rows, err := tx.Query(ctx, personApplicationsSQL, tenantID, visibleJobs, person, appID)
		if err != nil {
			return fmt.Errorf("appstore: other applications: %w", err)
		}
		if out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (a applications.PersonApplication, err error) {
			err = r.Scan(&a.ApplicationID, &a.JobID, &a.Stage, &a.StageKind, &a.SubmittedAt)
			return a, err
		}); err != nil {
			return fmt.Errorf("appstore: other applications: %w", err)
		}
		return nil
	})
	return out, err
}

// otherJobs sets OtherJobIDs of the people who have other applications.
func otherJobs(ctx context.Context, tx pgx.Tx, tenantID string, visible []string, items []applications.Candidate) error {
	rowOf := map[string]*applications.Candidate{}
	people, shown := []string{}, []string{}
	for i := range items {
		if items[i].OtherApplications > 0 {
			person := strings.ToLower(items[i].Email)
			rowOf[person] = &items[i]
			people, shown = append(people, person), append(shown, items[i].ApplicationID)
		}
	}
	if len(people) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, candidateOtherJobsSQL, tenantID, visible, people, shown)
	if err != nil {
		return fmt.Errorf("appstore: candidates' other jobs: %w", err)
	}
	var person, job string
	if _, err = pgx.ForEachRow(rows, []any{&person, &job}, func() error {
		if row := rowOf[person]; row != nil {
			row.OtherJobIDs = append(row.OtherJobIDs, job)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("appstore: candidates' other jobs: %w", err)
	}
	return nil
}

// list is v, or an empty list instead of nil, which the driver would send as NULL.
func list(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}
