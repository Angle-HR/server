package identityhttp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"net/http"
	"strings"

	"github.com/Angle-HR/server/internal/admin"
	"github.com/Angle-HR/server/internal/apidoc"
	"github.com/Angle-HR/server/internal/auth"
	"github.com/Angle-HR/server/internal/mailer"
	"github.com/Angle-HR/server/internal/queue"
	"github.com/Angle-HR/server/pkg/apperror"
	"github.com/Angle-HR/server/pkg/besteffort"
	"github.com/Angle-HR/server/pkg/response"
)

var _ = apidoc.ErrorEnvelope{}

// Audit actions of the admin password reset.
const (
	AuditPasswordResetRequest = "admin.password.reset_request"
	AuditPasswordReset        = "admin.password.reset"
)

type adminForgotPasswordBody struct {
	Email string `json:"email" validate:"required,email,max=254"`
}

type adminResetPasswordBody struct {
	Token    string `json:"token" validate:"required"`
	Password string `json:"password" validate:"required,min=8,max=128"`
}

// forgotPassword godoc
//
//	@Summary		Request admin password reset
//	@Description	Returns the same 200 whether or not the email belongs to an admin. An active admin with a password is emailed a single-use link (token TTL 1 hour).
//	@Tags			admin/auth
//	@Accept			json
//	@Produce		json
//	@Param			body	body		identityhttp.AdminForgotPasswordRequest	true	"Email"
//	@Success		200		{object}	identityhttp.AuthMessageEnvelope
//	@Failure		400		{object}	apidoc.ErrorEnvelope
//	@Failure		500		{object}	apidoc.ErrorEnvelope
//	@Router			/admin/auth/forgot-password [post]
func (h *AdminHandler) forgotPassword(w http.ResponseWriter, r *http.Request) {
	var req adminForgotPasswordBody
	if err := decodeJSON(r, &req); err != nil {
		response.Error(w, r, apperror.InvalidBody(err))
		return
	}
	req.Email = strings.TrimSpace(strings.ToLower(req.Email))
	if err := h.validate.Struct(req); err != nil {
		response.Error(w, r, validationError(err))
		return
	}

	ctx := r.Context()
	msg := AuthMessageData{Message: "If an account exists for that email, a reset link has been sent."}

	allowed, err := h.Resetter.AllowForgotRequest(ctx, req.Email)
	if err != nil {
		response.Error(w, r, apperror.ErrInternal)
		return
	}
	if !allowed {
		response.Success(w, r, http.StatusOK, msg)
		return
	}

	user, err := h.Store.GetUserByEmail(ctx, req.Email)
	if err != nil || !user.IsActive || user.PasswordHash == nil {
		response.Success(w, r, http.StatusOK, msg)
		return
	}

	token, err := h.Resetter.CreateToken(ctx, auth.ResetSession{
		UserID:              user.ID,
		Email:               user.Email,
		PasswordFingerprint: passwordFingerprint(*user.PasswordHash),
	})
	if err != nil {
		response.Error(w, r, apperror.ErrInternal)
		return
	}

	h.enqueuePasswordResetEmail(ctx, user, token)
	h.auditAs(r, user.ID, AuditPasswordResetRequest, user.ID.String(), nil)
	response.Success(w, r, http.StatusOK, msg)
}

// resetPassword godoc
//
//	@Summary		Reset admin password
//	@Description	Sets a new password with a forgot-password token, ends every session of the admin and lifts the password lockout. It does not sign in, and two-factor authentication stays as it was.
//	@Tags			admin/auth
//	@Accept			json
//	@Produce		json
//	@Param			body	body		identityhttp.AdminResetPasswordRequest	true	"Token and new password"
//	@Success		200		{object}	identityhttp.AuthMessageEnvelope
//	@Failure		400		{object}	apidoc.ErrorEnvelope
//	@Failure		500		{object}	apidoc.ErrorEnvelope
//	@Router			/admin/auth/reset-password [post]
func (h *AdminHandler) resetPassword(w http.ResponseWriter, r *http.Request) {
	var req adminResetPasswordBody
	if err := decodeJSON(r, &req); err != nil {
		response.Error(w, r, apperror.InvalidBody(err))
		return
	}
	req.Token = strings.TrimSpace(req.Token)
	if err := h.validate.Struct(req); err != nil {
		response.Error(w, r, validationError(err))
		return
	}
	if err := auth.ValidatePassword(req.Password); err != nil {
		response.Error(w, r, passwordPolicyError("password"))
		return
	}

	ctx := r.Context()
	expired := apperror.New(apperror.CodeVerificationExpired, "reset token invalid or expired")

	reset, err := h.Resetter.LoadToken(ctx, req.Token)
	if err != nil {
		response.Error(w, r, expired)
		return
	}
	user, err := h.Store.GetUserByID(ctx, reset.UserID)
	if err != nil {
		response.Error(w, r, err)
		return
	}
	// A deactivated account, or a password changed since the link was sent, makes the link dead.
	if !user.IsActive || user.PasswordHash == nil ||
		passwordFingerprint(*user.PasswordHash) != reset.PasswordFingerprint {
		response.Error(w, r, expired)
		return
	}
	if auth.CheckPassword(*user.PasswordHash, req.Password) {
		response.Error(w, r, apperror.New(apperror.CodeValidationError, "New password can’t be the same as your current one."))
		return
	}
	hash, err := auth.HashPassword(req.Password)
	if err != nil {
		response.Error(w, r, apperror.ErrInternal)
		return
	}
	// Consume only after validation so the user can retry with a different password.
	if _, consumeErr := h.Resetter.ConsumeToken(ctx, req.Token); consumeErr != nil {
		response.Error(w, r, expired)
		return
	}
	updated, err := h.Store.SetPassword(ctx, user.ID, hash)
	if err != nil {
		response.Error(w, r, apperror.ErrInternal)
		return
	}
	if !updated {
		response.Error(w, r, expired)
		return
	}
	besteffort.Log(ctx, "h.PasswordLockout.Reset", h.PasswordLockout.Reset(ctx, user.Email))
	h.auditAs(r, user.ID, AuditPasswordReset, user.ID.String(), nil)
	if revokeErr := h.Sessions.RevokeAll(ctx, user.ID); revokeErr != nil {
		response.Error(w, r, apperror.ErrInternal)
		return
	}
	response.Success(w, r, http.StatusOK, AuthMessageData{Message: "password updated"})
}

func passwordFingerprint(passwordHash string) string {
	sum := sha256.Sum256([]byte(passwordHash))
	return hex.EncodeToString(sum[:])
}

func (h *AdminHandler) enqueuePasswordResetEmail(ctx context.Context, user admin.User, token string) {
	if h.Enqueuer == nil {
		return
	}
	tx, err := h.GlobalDB.Begin(ctx)
	if err != nil {
		slog.Error("admin password reset email begin failed", "admin_id", user.ID, "error", err)
		return
	}
	defer func() { besteffort.Log(ctx, "tx.Rollback", tx.Rollback(ctx)) }()

	_, err = h.Enqueuer.EnqueueTx(ctx, tx, mailer.EmailArgs{
		Type:             mailer.TypeAdminPasswordReset,
		Recipient:        user.Email,
		FullName:         user.Name,
		Token:            token,
		ExpiresInSeconds: auth.ResetTTLSeconds(),
	}, queue.EmailEnqueueOptions()...)
	if err != nil {
		slog.Error("admin password reset email enqueue failed", "admin_id", user.ID, "error", err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		slog.Error("admin password reset email commit failed", "admin_id", user.ID, "error", err)
	}
}
