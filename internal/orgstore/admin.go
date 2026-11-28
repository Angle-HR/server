package orgstore

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Angle-HR/server/internal/region"
)

// AdminCompany is one organization as the admin's Companies page lists it.
type AdminCompany struct {
	ID, Region, LegalName, Kind, Status, OwnerEmail string
	CreatedAt                                       time.Time
}

// AdminFilter narrows ListForAdmin. Empty fields match everything.
type AdminFilter struct {
	Query, Status, Kind string
	Limit, Offset       int
}

// MaxAdminPage is the most rows ListForAdmin returns.
const MaxAdminPage = 100

const adminListSQL = `
SELECT o.id::text, o.legal_name, o.kind, o.kyb_status, coalesce(u.email, ''), o.created_at
FROM accounts.organizations o LEFT JOIN accounts.users u ON u.id = o.owner_user_id
WHERE o.deleted_at IS NULL
  AND ($1 = '' OR o.legal_name ILIKE '%' || $1 || '%' OR u.email ILIKE '%' || $1 || '%')
  AND ($2 = '' OR o.kyb_status = $2)
  AND ($3 = '' OR o.kind = $3)
ORDER BY o.created_at DESC
LIMIT $4 OFFSET $5`

// ListForAdmin lists the organizations of a region, newest first. The query matches the legal name or the owner's email.
func (s *Store) ListForAdmin(ctx context.Context, reg region.Region, f AdminFilter) ([]AdminCompany, error) {
	d, err := s.db(reg)
	if err != nil {
		return nil, err
	}
	if f.Limit < 1 || f.Limit > MaxAdminPage {
		f.Limit = 50
	}
	if f.Offset < 0 {
		f.Offset = 0
	}
	// Characters that mean something to LIKE are matched as themselves.
	q := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(strings.TrimSpace(f.Query))
	rows, err := d.Query(ctx, adminListSQL, q, f.Status, f.Kind, f.Limit, f.Offset)
	if err != nil {
		return nil, fmt.Errorf("orgstore: list for admin: %w", err)
	}
	defer rows.Close()
	var out []AdminCompany
	for rows.Next() {
		c := AdminCompany{Region: string(reg)}
		if err = rows.Scan(&c.ID, &c.LegalName, &c.Kind, &c.Status, &c.OwnerEmail, &c.CreatedAt); err != nil {
			return nil, fmt.Errorf("orgstore: list for admin: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// LegalName is the name an organization is registered under, for a verification case that has none yet.
func (s *Store) LegalName(ctx context.Context, reg region.Region, id string) (string, error) {
	c, err := s.Company(ctx, reg, id)
	if err != nil {
		return "", err
	}
	return c.LegalName, nil
}
