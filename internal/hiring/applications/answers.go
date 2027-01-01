package applications

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Angle-HR/server/internal/hiring/signature"
)

const (
	maxTextAnswer = 500
	// SignedLinkTTL is how long a link still shows the offer, and gives its PDF, after it was signed with.
	SignedLinkTTL = 24 * time.Hour
)

// pictureSlots bounds how many uploaded signatures are decoded at once: a photo takes about 100 MB.
var pictureSlots = make(chan struct{}, 2)

// FillsIn reports whether somebody fills a field in; the others show what is known.
func (f ContractField) FillsIn() bool {
	return contains([]string{"signature", "date", "text", "checkbox"}, f.Kind)
}

// cleanAnswers checks what a candidate put in the fields of a contract. All of theirs have to be filled in, as the web
// app asks, and there can be nothing else.
func (s *Service) cleanAnswers(ctx context.Context, fields []ContractField, in map[string]string) (map[string]string, error) {
	out := map[string]string{}
	drawn := map[string]string{} // the same signature is often on several fields
	for _, f := range fields {
		if f.Party != "candidate" || !f.FillsIn() {
			continue
		}
		at, v := "values."+f.ID, strings.TrimSpace(in[f.ID])
		if v == "" {
			return nil, invalid(at, map[string]string{"signature": "add your signature", "date": "enter a date",
				"text": "fill in every text box", "checkbox": "tick every box"}[f.Kind])
		}
		switch f.Kind {
		case "text":
			if err := plainText(at, v, maxTextAnswer, false); err != nil {
				return nil, err
			}
		case "date":
			d, err := cleanStartDate(at, v)
			if err != nil {
				return nil, err
			}
			v = d
		case "checkbox":
			if v != "true" {
				return nil, invalid(at, "tick every box")
			}
		case "signature":
			url, ok := drawn[v]
			if !ok {
				var err error
				if url, err = s.cleanSignature(ctx, at, v); err != nil {
					return nil, err
				}
				drawn[v] = url
			}
			v = url
		}
		out[f.ID] = v
	}
	for id := range in {
		if _, ok := out[id]; !ok {
			return nil, invalid("values", "there is no such field to fill in")
		}
	}
	return out, nil
}

func (s *Service) cleanSignature(ctx context.Context, at, v string) (string, error) {
	sig, err := signature.Parse(v)
	if err == nil && sig.Picture != nil {
		select {
		case pictureSlots <- struct{}{}:
			defer func() { <-pictureSlots }()
		case <-ctx.Done():
			return "", ErrFilesBusy
		}
		// Scanned like any other file somebody sends, before it is read.
		if s.Scanner == nil {
			return "", ErrNoAttachments
		}
		verdict, serr := s.Scanner.Scan(ctx, bytes.NewReader(sig.Picture))
		if serr != nil {
			return "", fmt.Errorf("applications: scan signature: %w", serr)
		}
		if !verdict.Clean {
			return "", ErrInfected
		}
		err = sig.Clean()
	}
	switch {
	case errors.Is(err, signature.ErrTooBig):
		return "", invalid(at, fmt.Sprintf("use a smaller picture of your signature, under %d MB", signature.MaxPictureBytes>>20))
	case err != nil:
		return "", invalid(at, "this signature cannot be read; draw or type it instead")
	}
	return sig.URL(), nil
}

// AnswersHash is the hash of what a candidate filled in, for the audit trail; empty for nothing.
func AnswersHash(values map[string]string) string {
	if len(values) == 0 {
		return ""
	}
	raw, _ := json.Marshal(values) // keys in order
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:])
}

// SignInput is what a candidate signs with.
type SignInput struct {
	FullName string
	Consent  bool
	// Values are what they put in the contract's fields, by field id.
	Values map[string]string
}

// CanAnswer returns an error unless the offer behind a link can be signed or declined. It is asked before a large
// answer is read.
func (s *Service) CanAnswer(ctx context.Context, tenantID, tokenHash string) error {
	os, err := s.offers()
	if err != nil {
		return err
	}
	ref, err := os.OfferByToken(ctx, tenantID, tokenHash)
	if err != nil {
		return err
	}
	if ref.Status != OfferSent && ref.Status != OfferViewed {
		return ErrOfferClosed
	}
	return nil
}
