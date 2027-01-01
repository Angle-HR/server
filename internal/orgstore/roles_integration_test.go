package orgstore

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Angle-HR/server/internal/region"
)

// Giving out the Co-reviewer and DPO roles against a real database; set TEST_REGIONAL_ADMIN_DB.
func TestMemberRolesIntegration(t *testing.T) {
	url := os.Getenv("TEST_REGIONAL_ADMIN_DB")
	if url == "" {
		t.Skip("TEST_REGIONAL_ADMIN_DB is not set")
	}
	ctx := context.Background()
	db, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	id := func(sql string, args ...any) (out string) {
		t.Helper()
		if err := db.QueryRow(ctx, sql, args...).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	const user = `INSERT INTO accounts.users (email, password_hash) VALUES ($1, 'x') RETURNING id::text`
	owner, member := id(user, "roles-1@example.test"), id(user, "roles-2@example.test")
	co := id(`INSERT INTO accounts.organizations (owner_user_id, legal_name, company_role_id) VALUES ($1::uuid, 'Roles Ltd', gen_random_uuid()) RETURNING id::text`, owner)
	t.Cleanup(func() {
		_, _ = db.Exec(ctx, `DELETE FROM accounts.organizations WHERE id = $1::uuid`, co)
		_, _ = db.Exec(ctx, `DELETE FROM accounts.users WHERE id = ANY($1::uuid[])`, []string{owner, member})
	})
	st := &Store{Regional: func(region.Region) (DB, error) { return db, nil }}
	uk := region.Region("uk")

	for _, roles := range [][]string{{"co_reviewer"}, {"dpo"}, {"dpo", "employee"}} {
		if _, err = st.AddMember(ctx, uk, co, member, roles); err != nil {
			t.Errorf("%v: %v", roles, err)
		}
	}
	for _, with := range []string{"founder", "hr_1", "legal"} {
		if err = st.SetMemberRoles(ctx, uk, co, member, []string{"dpo", with}); !errors.Is(err, ErrInvalid) {
			t.Errorf("dpo with %s: %v", with, err)
		}
	}
	// A refused change leaves the roles as they were.
	m, err := st.Resolve(ctx, uk, member)
	if err != nil || len(m.Roles) != 2 || !contains(m.Roles, "dpo") || !contains(m.Roles, "employee") {
		t.Errorf("roles after a refusal: %+v %v", m, err)
	}
	// The owner is a Founder without a row that says so.
	if _, err = st.AddMember(ctx, uk, co, owner, []string{"dpo"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("owner as DPO: %v", err)
	}
	if _, err = st.AddMember(ctx, uk, co, owner, []string{"legal"}); err != nil {
		t.Errorf("owner as Legal: %v", err)
	}
}
