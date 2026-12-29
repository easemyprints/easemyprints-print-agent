//go:build !windows

package platform

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"easemyprints/printagent/internal/core"
)

// Other Linux/macOS stub — sirf core logic test karne ke liye.
// Asli agent Windows ke liye hai.
type Other struct{ DataDir string }

func New() (*Other, error) {
	home, _ := os.UserHomeDir()
	dir := filepath.Join(home, ".easemyprints-print-agent")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return &Other{DataDir: dir}, nil
}

func (o *Other) OSName() string { return "Linux (test)" }

func (o *Other) ListPrinters() ([]core.RawPrinter, error) {
	return []core.RawPrinter{
		{Name: "Test Colour Printer", IsDefault: true, Colour: true, Duplex: true, PaperNames: []string{"A4", "A3", "4x6"}},
		{Name: "Test Mono Printer", Colour: false, PaperNames: []string{"A4"}},
	}, nil
}

func (o *Other) PrintPDF(ctx context.Context, file, printer string, s core.PrintSettings) error {
	return errors.New("printing is only available on Windows")
}

func (o *Other) SubmitPDF(file, printer string, s core.PrintSettings) error {
	return errors.New("printing is only available on Windows")
}

// CancelSpoolJob Linux stub: queue hai hi nahi, job mila hi nahi.
func (o *Other) CancelSpoolJob(printer string, jobID uint32, docName string) (bool, bool) {
	return false, false
}

func (o *Other) SaveToken(token string) error {
	// Atomic: tmp + rename, aadha token kabhi asal naam par nahi.
	tmp := filepath.Join(o.DataDir, "token.txt.tmp")
	if err := os.WriteFile(tmp, []byte(token), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(o.DataDir, "token.txt"))
}
func (o *Other) LoadToken() (string, error) {
	b, err := os.ReadFile(filepath.Join(o.DataDir, "token.txt"))
	return string(b), err
}
func (o *Other) DeleteToken() error {
	err := os.Remove(filepath.Join(o.DataDir, "token.txt"))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}
func (o *Other) RunUpdate(string) error { return errors.New("update is Windows only") }
