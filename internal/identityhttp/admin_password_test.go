package identityhttp

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/pashagolub/pgxmock/v4"

	"github.com/Angle-HR/server/internal/auth"
)

func TestAdminResetPassword(t *testing.T) {
	e := newAdminTOTPEnv(t, false)
	rdb := testRedisClient(t)
	e.h.Resetter = auth.NewAdminResetStore(rdb)
	id := uuid.New()
	hash, err := auth.HashPassword("old-passw0rd")
	if err != nil {
		t.Fatal(err)
	}
	session := auth.ResetSession{UserID: id, Email: adminTOTPEmail, PasswordFingerprint: passwordFingerprint(hash)}
	reset := func(token string) int {
		body := `{"token":"` + token + `","password":"new-passw0rd"}`
		return e.do(t, http.MethodPost, "/auth/reset-password", body, "").Code
	}

	// A product token is not accepted for an admin account.
	product, err := auth.NewResetStore(rdb).CreateToken(t.Context(), session)
	if err != nil {
		t.Fatal(err)
	}
	if code := reset(product); code == http.StatusOK {
		t.Fatal("product reset token was accepted")
	}

	token, err := e.h.Resetter.CreateToken(t.Context(), session)
	if err != nil {
		t.Fatal(err)
	}
	e.expectAdminUser(t, id, false, hash, "", false)
	e.mock.ExpectExec("UPDATE admin.users SET password_hash").WithArgs(id, pgxmock.AnyArg()).
		WillReturnResult(pgxmock.NewResult("UPDATE", 1))
	e.expectAudit()
	if code := reset(token); code != http.StatusOK {
		t.Fatalf("reset = %d want 200", code)
	}
	// Single use.
	if code := reset(token); code == http.StatusOK {
		t.Fatal("reset token was accepted twice")
	}
	if err := e.mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
