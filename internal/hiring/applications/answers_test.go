package applications

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image"
	"image/png"
	"io"
	"strings"
	"testing"

	"github.com/Angle-HR/server/internal/hiring/uploads"
	"github.com/Angle-HR/server/pkg/apperror"
)

type countScan struct {
	n     int
	clean bool
	err   error
}

func (c *countScan) Scan(_ context.Context, r io.Reader) (uploads.Verdict, error) {
	c.n++
	_, _ = io.Copy(io.Discard, r)
	return uploads.Verdict{Clean: c.clean}, c.err
}

func TestAnswers(t *testing.T) {
	const drawn = "data:image/svg+xml,%3Csvg%20viewBox%3D%220%200%209%209%22%3E%3Cpath%20d%3D%22M1%201L2%202%22%2F%3E%3C%2Fsvg%3E"
	var b bytes.Buffer
	_ = png.Encode(&b, image.NewNRGBA(image.Rect(0, 0, 40, 20)))
	photo := "data:image/png;base64," + base64.StdEncoding.EncodeToString(b.Bytes())
	fields := []ContractField{{ID: "s", Party: "candidate", Kind: "signature"}, {ID: "s2", Party: "candidate", Kind: "signature"}, {ID: "d", Party: "candidate", Kind: "date"},
		{ID: "t", Party: "candidate", Kind: "text"}, {ID: "c", Party: "candidate", Kind: "checkbox"}, {ID: "n", Party: "candidate", Kind: "full_name"},
		{ID: "co", Party: "company", Kind: "signature"}}
	with := func(k, v string) map[string]string {
		m := map[string]string{"s": drawn, "s2": drawn, "d": "2027-02-01", "t": " 12 High Street ", "c": "true"}
		if v == "" {
			delete(m, k)
		} else {
			m[k] = v
		}
		return m
	}
	scan := &countScan{clean: true}
	s := &Service{Scanner: scan}
	got, err := s.cleanAnswers(context.Background(), fields, with("t", " 12 High Street "))
	if err != nil || len(got) != 5 || got["t"] != "12 High Street" || !strings.Contains(got["s"], "stroke-linecap") || scan.n != 0 {
		t.Fatalf("answers = %v, %v", got, err)
	}
	for name, in := range map[string]map[string]string{
		"nothing": nil, "no signature": with("s", ""), "no date": with("d", ""), "no words": with("t", ""), "blank words": with("t", "  "), "no tick": with("c", ""),
		"not a tick": with("c", "yes"), "not a date": with("d", "1 Feb"), "no such day": with("d", "2027-02-30"), "long words": with("t", strings.Repeat("a", 501)),
		"control character": with("t", "a\x00b"), "not a signature": with("s", "Ada"), "a page": with("s", "data:text/html,x"),
		"the company's": with("co", drawn), "automatic": with("n", "Somebody Else"), "unknown": with("zz", "x"),
	} {
		if _, err := s.cleanAnswers(context.Background(), fields, in); !isCode(err, apperror.CodeValidationError) {
			t.Errorf("%s: %v", name, err)
		}
	}

	// A picture is scanned, once however often it is used, and refused when it cannot be.
	both := with("s", photo)
	both["s2"] = photo
	if got, err = s.cleanAnswers(context.Background(), fields, both); err != nil || scan.n != 1 || !strings.HasPrefix(got["s"], "data:image/png;base64,") {
		t.Errorf("picture: %d scans, %v", scan.n, err)
	}
	s.Scanner = &countScan{}
	if _, err = s.cleanAnswers(context.Background(), fields, both); !errors.Is(err, ErrInfected) {
		t.Errorf("infected: %v", err)
	}
	s.Scanner = &countScan{clean: true, err: errors.New("down")}
	if _, err = s.cleanAnswers(context.Background(), fields, both); err == nil {
		t.Error("taken while the scanner is down")
	}
	s.Scanner = nil
	if _, err = s.cleanAnswers(context.Background(), fields, both); !errors.Is(err, ErrNoAttachments) {
		t.Errorf("no scanner: %v", err)
	}
	if AnswersHash(got) == AnswersHash(with("d", "2027-02-02")) || AnswersHash(nil) != "" {
		t.Error("hash of the answers")
	}
}
