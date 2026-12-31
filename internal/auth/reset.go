package auth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	goredis "github.com/redis/go-redis/v9"
)

// randomTokenBytes is the entropy of generated tokens (256 bits).
const randomTokenBytes = 32

const (
	resetKeyPrefix = "auth:reset:"
	resetTTL       = time.Hour

	forgotCooldownPrefix = "auth:forgot:cooldown:"
	forgotCooldown       = 60 * time.Second
)

// ResetStore persists password-reset tokens in Redis.
type ResetStore struct {
	client         *goredis.Client
	keyPrefix      string
	cooldownPrefix string
}

// NewResetStore returns a Redis-backed password reset store.
func NewResetStore(client *goredis.Client) *ResetStore {
	return &ResetStore{client: client, keyPrefix: resetKeyPrefix, cooldownPrefix: forgotCooldownPrefix}
}

// NewAdminResetStore returns the reset store of admin accounts. Its keys are separate from the product ones, so a
// token of one side is never accepted by the other.
func NewAdminResetStore(client *goredis.Client) *ResetStore {
	return &ResetStore{client: client, keyPrefix: "auth:admin_reset:", cooldownPrefix: "auth:admin_forgot:cooldown:"}
}

// ResetSession binds a reset token to a user.
type ResetSession struct {
	UserID uuid.UUID `json:"user_id"`
	Email  string    `json:"email"`
	Region string    `json:"region"`
	// PasswordFingerprint, when set, ties the token to the password it was issued for (admin resets).
	PasswordFingerprint string `json:"password_fingerprint,omitempty"`
}

// CreateToken stores a new opaque reset token and returns the raw token.
func (s *ResetStore) CreateToken(ctx context.Context, session ResetSession) (string, error) {
	if s == nil || s.client == nil {
		return "", errors.New("reset store unavailable")
	}

	raw, err := newOpaqueToken()
	if err != nil {
		return "", err
	}

	payload, err := json.Marshal(session)
	if err != nil {
		return "", fmt.Errorf("marshal reset session: %w", err)
	}

	if err := s.client.Set(ctx, s.keyPrefix+raw, payload, resetTTL).Err(); err != nil {
		return "", fmt.Errorf("store reset token: %w", err)
	}

	return raw, nil
}

// LoadToken loads a reset token without consuming it so validation can be retried.
func (s *ResetStore) LoadToken(ctx context.Context, token string) (ResetSession, error) {
	return s.loadToken(ctx, token, false)
}

// ConsumeToken loads and deletes a reset token.
func (s *ResetStore) ConsumeToken(ctx context.Context, token string) (ResetSession, error) {
	return s.loadToken(ctx, token, true)
}

func (s *ResetStore) loadToken(ctx context.Context, token string, consume bool) (ResetSession, error) {
	if s == nil || s.client == nil {
		return ResetSession{}, errors.New("reset store unavailable")
	}
	if token == "" {
		return ResetSession{}, ErrVerificationExpired
	}

	key := s.keyPrefix + token
	var raw []byte
	var err error
	if consume {
		raw, err = s.client.GetDel(ctx, key).Bytes()
	} else {
		raw, err = s.client.Get(ctx, key).Bytes()
	}
	if errors.Is(err, goredis.Nil) {
		return ResetSession{}, ErrVerificationExpired
	}
	if err != nil {
		return ResetSession{}, fmt.Errorf("load reset token: %w", err)
	}

	var session ResetSession
	if err := json.Unmarshal(raw, &session); err != nil {
		return ResetSession{}, fmt.Errorf("parse reset session: %w", err)
	}
	return session, nil
}

// ResetTTLSeconds returns the reset token lifetime shown to clients / emails.
func ResetTTLSeconds() int {
	return int(resetTTL.Seconds())
}

func newOpaqueToken() (string, error) {
	buf := make([]byte, randomTokenBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate reset token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// AllowForgotRequest reserves the per-email forgot-password cooldown. It
// returns false when a request for the same (normalized) email was already
// accepted within the cooldown, whether or not that email has an account.
func (s *ResetStore) AllowForgotRequest(ctx context.Context, email string) (bool, error) {
	if s == nil || s.client == nil {
		return false, errors.New("reset store unavailable")
	}
	ok, err := s.client.SetNX(ctx, s.cooldownPrefix+email, "1", forgotCooldown).Result()
	if err != nil {
		return false, fmt.Errorf("forgot-password cooldown: %w", err)
	}
	return ok, nil
}
