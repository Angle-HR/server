package applications

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/Angle-HR/server/pkg/formschema"
	"github.com/Angle-HR/server/pkg/platform/blob"
)

// Limits of uploaded contracts.
const (
	// MaxContractFileBytes is what the gateway lets through (MAX_BODY_BYTES).
	MaxContractFileBytes = 10 << 20
	// MaxOfferFiles is how many files can be uploaded to one draft: every "choose another" is one more.
	MaxOfferFiles = 20
	// contractURLTTL is how long the link to an uploaded contract works: long enough to write the offer beside it.
	contractURLTTL = time.Hour
	// contractFileTime is for all the work on one file, once it is here: under the gateway's 30 seconds.
	contractFileTime = 27 * time.Second
	// maxStoredContract is more than any PDF that is kept: one made from a Word file can be larger than it.
	maxStoredContract = 32 << 20
	letterName        = "Offer-letter.pdf"
	pdfType           = "application/pdf"
)

// contractSlots bounds how many files are worked on at once: each one takes memory.
var contractSlots = make(chan struct{}, 4)

// Errors of uploaded contracts.
var (
	// ErrUnreadableFile: the PDF is damaged, protected or too long.
	ErrUnreadableFile = errors.New("applications: the file cannot be read")
	// ErrActiveFile: the PDF has scripts, files or actions in it.
	ErrActiveFile = errors.New("applications: the file has active content")
	// ErrNoWord: Word files cannot be converted here (no converter), or not now.
	ErrNoWord = errors.New("applications: word files cannot be converted")
	// ErrFilesBusy: too many files are being worked on.
	ErrFilesBusy = errors.New("applications: too many files at once")
	// ErrTooManyFiles: the draft already has MaxOfferFiles.
	ErrTooManyFiles = errors.New("applications: too many files on the offer")
)

// ContractData is what the PDF of a contract is made from: its words, or the PDF that was uploaded.
type ContractData struct {
	Title, Company, CandidateName string
	Body                          string
	File                          []byte
	Fields                        []ContractField
	// Values are what the candidate put in their fields, by field id.
	Values map[string]string
	// SignedName and SignedAt are the candidate's, once they signed.
	SignedName string
	SignedAt   *time.Time
}

// ContractPDF makes PDFs of contracts.
type ContractPDF interface {
	Write(ctx context.Context, d *ContractData) ([]byte, error)
	// Pages checks an uploaded PDF and counts its pages. ErrUnreadableFile when fields could not be put on it,
	// ErrActiveFile when it is more than pages.
	Pages(ctx context.Context, pdf []byte) (int, error)
}

// WordConverter turns a Word file into a PDF.
type WordConverter interface {
	ToPDF(ctx context.Context, filename string, data []byte) ([]byte, error)
}

func contractKey(tenantID, offerID string) string {
	return "offers/" + tenantID + "/" + offerID + "/contract.pdf"
}

// UploadOfferFile checks, scans and stores a contract for a draft: a PDF, or a Word file, which is made into one. It is
// on the offer once the offer is saved with it. A file that cannot be scanned is refused.
func (s *Service) UploadOfferFile(ctx context.Context, c Caller, jobID, appID, offerID, filename string, data []byte) (*ContractFile, error) {
	os, err := s.offerDecider(ctx, c, jobID, appID)
	if err != nil {
		return nil, err
	}
	if s.Docs == nil || s.Scanner == nil || s.ContractPDF == nil {
		return nil, ErrNoAttachments
	}
	if !formschema.IsUUID(offerID) {
		return nil, ErrNotFound
	}
	o, err := os.Offer(ctx, c.OrgID, jobID, appID, offerID, s.now())
	if err != nil {
		return nil, err
	}
	if o.Status != OfferDraft {
		return nil, ErrOfferNotDraft
	}
	name := path.Base(strings.ReplaceAll(strings.TrimSpace(filename), "\\", "/"))
	if name == "." || name == "/" || utf8.RuneCountInString(name) > 120 || plainText("file", name, 120, false) != nil {
		return nil, invalid("file", "give the file a shorter name without special characters")
	}
	if len(data) == 0 || len(data) > MaxContractFileBytes {
		return nil, invalid("file", fmt.Sprintf("the file must be between 1 byte and %d MB", MaxContractFileBytes>>20))
	}
	ext := strings.ToLower(path.Ext(name))
	word := ext == ".docx" || ext == ".dotx"
	if !word && ext != ".pdf" {
		return nil, invalid("file", "send a Word (.docx or .dotx) or PDF file")
	}
	if word && s.Word == nil {
		return nil, ErrNoWord
	}
	if err = os.RoomForOfferFile(ctx, c.OrgID, offerID); err != nil { // before the work, and again when it is saved
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, contractFileTime)
	defer cancel()
	select {
	case contractSlots <- struct{}{}:
		defer func() { <-contractSlots }()
	case <-ctx.Done():
		return nil, ErrFilesBusy
	}
	// Scanned before anything reads what is in it.
	if err = s.scanContract(ctx, data); err != nil {
		return nil, err
	}
	if word {
		if !isWord(data) {
			return nil, invalid("file", "the file is not the type its name says")
		}
		if data, err = s.Word.ToPDF(ctx, name, data); err != nil {
			return nil, err
		}
		// The PDF is what candidates open, and holds what the scan may not have reached inside the Word file.
		if err = s.scanContract(ctx, data); err != nil {
			return nil, err
		}
	} else if !bytes.HasPrefix(data, []byte("%PDF-")) {
		return nil, invalid("file", "the file is not the type its name says")
	}
	pages, err := s.ContractPDF.Pages(ctx, data)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	f := &ContractFile{ID: uuid.NewString(), Filename: name, ContentType: pdfType, SizeBytes: int64(len(data)), SHA256: hex.EncodeToString(sum[:])}
	key := fileKey(c.OrgID, offerID, f.ID)
	if err = s.Docs.Put(ctx, key, bytes.NewReader(data), f.SizeBytes, pdfType); err != nil {
		return nil, fmt.Errorf("applications: store contract: %w", err)
	}
	if err = os.AddOfferFile(ctx, c.OrgID, jobID, appID, offerID, c.UserID, f, pages, key); err != nil {
		_ = s.Docs.Delete(context.WithoutCancel(ctx), key)
		return nil, err
	}
	if f.URL, err = s.fileURL(ctx, c.OrgID, offerID, f.ID); err != nil {
		return nil, err
	}
	return f, nil
}

func (s *Service) scanContract(ctx context.Context, data []byte) error {
	v, err := s.Scanner.Scan(ctx, bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("applications: scan contract: %w", err)
	}
	if !v.Clean {
		return ErrInfected
	}
	return nil
}

func fileKey(tenantID, offerID, id string) string {
	return "offers/" + tenantID + "/" + offerID + "/files/" + id + ".pdf"
}

// isWord reports whether data is a Word document or template without macros. The two differ in the type of their main
// part, and people rename one to the other, so either is fine.
func isWord(data []byte) bool {
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return false
	}
	f, err := z.Open("[Content_Types].xml")
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	var types struct {
		Parts []struct {
			Type string `xml:"ContentType,attr"`
		} `xml:"Override"`
	}
	if err = xml.NewDecoder(io.LimitReader(f, 1<<20)).Decode(&types); err != nil {
		return false
	}
	for _, p := range types.Parts {
		switch p.Type {
		case "application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml",
			"application/vnd.openxmlformats-officedocument.wordprocessingml.template.main+xml":
			return true
		}
	}
	return false
}

func (s *Service) fileURL(ctx context.Context, tenantID, offerID, id string) (string, error) {
	url, err := s.Docs.PresignGet(ctx, fileKey(tenantID, offerID, id), blob.GetOptions{TTL: contractURLTTL, ContentType: pdfType})
	if err != nil {
		return "", fmt.Errorf("applications: link to the contract: %w", err)
	}
	return url, nil
}

// linkFile puts a link on an offer's uploaded contract. It is never saved.
func (s *Service) linkFile(ctx context.Context, tenantID string, o *Offer) error {
	if o.Document == nil || o.Document.File == nil || s.Docs == nil {
		return nil
	}
	url, err := s.fileURL(ctx, tenantID, o.ID, o.Document.File.ID)
	if err != nil {
		return err
	}
	o.Document.File.URL = url
	return nil
}

// forgetFiles deletes the files of a draft that is gone. What cannot be deleted now goes with the application.
func (s *Service) forgetFiles(ctx context.Context, os OfferStore, tenantID string, keys []string) {
	if s.Docs == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	var gone []string
	for _, k := range keys {
		if s.Docs.Delete(ctx, k) == nil {
			gone = append(gone, k)
		}
	}
	_ = os.ForgetOfferFiles(ctx, tenantID, gone)
}

// contractFile reads the uploaded contract of an offer; nil when it has none. It must be the file that was uploaded, as
// its hash is part of what a candidate signs.
func (s *Service) contractFile(ctx context.Context, tenantID string, o *Offer) ([]byte, error) {
	if o.Document == nil || o.Document.File == nil {
		return nil, nil
	}
	r, err := s.Docs.Open(ctx, fileKey(tenantID, o.ID, o.Document.File.ID))
	if err != nil {
		return nil, fmt.Errorf("applications: open the contract: %w", err)
	}
	defer func() { _ = r.Close() }()
	b, err := io.ReadAll(io.LimitReader(r, maxStoredContract+1))
	if err != nil {
		return nil, fmt.Errorf("applications: read the contract: %w", err)
	}
	if sum := sha256.Sum256(b); hex.EncodeToString(sum[:]) != o.Document.File.SHA256 {
		return nil, errors.New("applications: the stored contract is not the one that was uploaded")
	}
	return b, nil
}

// contractPDF makes the PDF of an offer that is not signed yet.
func (s *Service) contractPDF(ctx context.Context, tenantID string, o *Offer, company, candidate string) ([]byte, error) {
	d := &ContractData{Title: o.Title, Company: company, CandidateName: candidate, Body: o.Body}
	if o.Document != nil {
		d.Fields = o.Document.Fields
		var err error
		if d.File, err = s.contractFile(ctx, tenantID, o); err != nil {
			return nil, err
		}
	} else { // a letter without a contract says these beside it
		d.Body = "# " + strings.TrimSpace(o.Title) + "\n\n" + d.Body
		if o.Compensation != "" {
			d.Body += "\n\nCompensation: " + o.Compensation
		}
		if o.StartDate != "" {
			d.Body += "\n\nStart date: " + o.StartDate
		}
	}
	pdf, err := s.ContractPDF.Write(ctx, d)
	if err != nil {
		return nil, fmt.Errorf("applications: write the contract: %w", err)
	}
	return pdf, nil
}

// contractLink makes the PDF of an offer as it is now, and links to it.
func (s *Service) contractLink(ctx context.Context, tenantID string, o *Offer, company, candidate string) (*FileLink, error) {
	if s.Docs == nil || s.ContractPDF == nil {
		return nil, ErrNoOffers
	}
	if strings.TrimSpace(o.Body) == "" && (o.Document == nil || o.Document.File == nil) {
		return nil, ErrNotFound
	}
	pdf, err := s.contractPDF(ctx, tenantID, o, company, candidate)
	if err != nil {
		return nil, err
	}
	key := contractKey(tenantID, o.ID)
	if err = s.Docs.Put(ctx, key, bytes.NewReader(pdf), int64(len(pdf)), pdfType); err != nil {
		return nil, fmt.Errorf("applications: store the contract: %w", err)
	}
	url, err := s.Docs.PresignGet(ctx, key, blob.GetOptions{TTL: FileLinkTTL, Filename: letterName, ContentType: pdfType})
	if err != nil {
		return nil, fmt.Errorf("applications: link to the contract: %w", err)
	}
	return &FileLink{URL: url, Filename: letterName, ExpiresAt: s.now().Add(FileLinkTTL)}, nil
}

// attachContract puts the contract on the email that carries its link. It does not count as one of the files a person
// can attach.
func (s *Service) attachContract(ctx context.Context, c Caller, st *ChangeState, o *Offer, msg *NewMessage) error {
	if o.Document == nil || s.Docs == nil || s.ContractPDF == nil {
		return nil
	}
	pdf, err := s.contractPDF(ctx, c.OrgID, o, st.Company, st.Name)
	if err != nil {
		return err
	}
	if len(pdf) > MaxAttachmentBytes {
		return invalid("document", fmt.Sprintf("the contract is over %d MB as a PDF, too large to email", MaxAttachmentBytes>>20))
	}
	sum := sha256.Sum256(pdf)
	a := Attachment{ID: uuid.NewString(), Filename: letterName, ContentType: pdfType, Size: int64(len(pdf)), SHA256: hex.EncodeToString(sum[:])}
	a.ObjectKey = AttachmentKey(c.OrgID, o.ApplicationID, a.ID)
	if err = s.Docs.Put(ctx, a.ObjectKey, bytes.NewReader(pdf), a.Size, a.ContentType); err != nil {
		return fmt.Errorf("applications: store the contract: %w", err)
	}
	msg.Files = append(msg.Files, a)
	return nil
}
