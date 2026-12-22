// Package pdftext extracts plain text from text-based PDFs.
package pdftext

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/ledongthuc/pdf"
)

// Extractor turns PDF bytes into text.
type Extractor interface {
	Extract(data []byte) (string, error)
}

// Default is the production Extractor.
type Default struct{}

// ErrNoText means the PDF parsed but held no extractable text (e.g. a scan).
var ErrNoText = errors.New("no extractable text found in PDF")

// Extract is panic-safe: the underlying parser can panic on malformed files.
func (Default) Extract(data []byte) (text string, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("pdf parse panic: %v", r)
		}
	}()
	r, err := pdf.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", err
	}
	plain, err := r.GetPlainText()
	if err != nil {
		return "", err
	}
	b, err := io.ReadAll(plain)
	if err != nil {
		return "", err
	}
	text = strings.TrimSpace(string(b))
	if text == "" {
		return "", ErrNoText
	}
	return text, nil
}

// IsPDF checks the magic header (the mimetype header alone is client-controlled).
func IsPDF(data []byte) bool { return bytes.HasPrefix(data, []byte("%PDF-")) }
