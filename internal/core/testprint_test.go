package core

import (
	"errors"
	"io"
	"log"
	"strings"
	"testing"
	"time"
)

// Test print feedback (v1.1.2 bug): busy printer par job atke
// queue ke peeche jaata tha aur owner ko koi jawab nahi milta
// tha. Ab: sirf ready printer, spool-only submit, har haalat
// mein saaf message.

func newTestPrintAgent(t *testing.T, raw []RawPrinter) (*Agent, *fakePlatform) {
	t.Helper()
	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	plat := &fakePlatform{rawPrinters: raw}
	return NewAgent(store, plat, log.New(io.Discard, "", 0)), plat
}

// Basit wala asal case: ek printer Offline, dusra Ready par
// purana job queue mein atka (status Busy NAHI hoga). Test print
// us par BILKUL na jaye — wajah wala message aaye, koi job
// submit na ho.
func TestTestPrintOfflinePlusBusySendsNothing(t *testing.T) {
	agent, plat := newTestPrintAgent(t, []RawPrinter{
		{Name: "HP DeskJet", Colour: true, PaperNames: []string{"A4"}, StatusBits: stOffline},
		{Name: "Canon G3010", Colour: true, PaperNames: []string{"A4"}, QueueCount: 1},
	})
	name, err := agent.TestPrint()
	if err == nil {
		t.Fatalf("error expected, got success on %q", name)
	}
	if plat.submitCount() != 0 || plat.printCount() != 0 {
		t.Fatalf("job bheja gaya: submitted=%v printed=%v", plat.submitted, plat.printed)
	}
	msg := err.Error()
	for _, want := range []string{"not sent", "HP DeskJet", "Offline", "Canon G3010", "Ready", "1 job", "not printing"} {
		if strings.Contains(msg, "Busy") {
			t.Errorf("message mein galat Busy: %s", msg)
		}
		if !strings.Contains(msg, want) {
			t.Errorf("message mein %q nahi: %s", want, msg)
		}
	}
}

// Saaf ready printer khud chuna jaye (offline + queue-atki chhod kar), spool-
// only submit ho (PrintPDF ka queue-wait nahi), naam wapas aaye.
func TestTestPrintChoosesReadyPrinter(t *testing.T) {
	agent, plat := newTestPrintAgent(t, []RawPrinter{
		{Name: "HP DeskJet", Colour: true, PaperNames: []string{"A4"}, StatusBits: stOffline},
		{Name: "Canon G3010", Colour: true, PaperNames: []string{"A4"}, QueueCount: 2},
		{Name: "Epson L3210", Colour: true, PaperNames: []string{"A4"}},
	})
	name, err := agent.TestPrint()
	if err != nil {
		t.Fatalf("TestPrint: %v", err)
	}
	if name != "Epson L3210" {
		t.Errorf("printer = %q, want Epson L3210", name)
	}
	if plat.submitCount() != 1 || plat.submitted[0] != "Epson L3210" {
		t.Errorf("submitted = %v", plat.submitted)
	}
	if plat.printCount() != 0 {
		t.Errorf("PrintPDF (queue-wait wala) chala: %v", plat.printed)
	}
}

// Colour printer ki queue atki, mono saaf ready: mono par jaye.
func TestTestPrintFallsBackToReadyMono(t *testing.T) {
	agent, plat := newTestPrintAgent(t, []RawPrinter{
		{Name: "Canon Colour", Colour: true, PaperNames: []string{"A4"}, QueueCount: 1},
		{Name: "HP Mono", Colour: false, PaperNames: []string{"A4"}},
	})
	name, err := agent.TestPrint()
	if err != nil || name != "HP Mono" {
		t.Fatalf("name=%q err=%v", name, err)
	}
	if plat.submitCount() != 1 {
		t.Errorf("submitted = %v", plat.submitted)
	}
}

// Koi printer hi nahi: saaf message, kuch submit nahi.
func TestTestPrintNoPrinter(t *testing.T) {
	agent, plat := newTestPrintAgent(t, []RawPrinter{})
	_, err := agent.TestPrint()
	if err == nil || !strings.Contains(err.Error(), "No printer found") {
		t.Fatalf("err = %v", err)
	}
	if plat.submitCount() != 0 {
		t.Errorf("submitted = %v", plat.submitted)
	}
}

// Paper jam / paper out / paused: wajah message mein aaye.
func TestTestPrintProblemReasons(t *testing.T) {
	agent, _ := newTestPrintAgent(t, []RawPrinter{
		{Name: "Jam Printer", Colour: true, PaperNames: []string{"A4"}, StatusBits: stPaperJam},
		{Name: "Empty Printer", Colour: true, PaperNames: []string{"A4"}, StatusBits: stPaperOut},
		{Name: "Paused Printer", Colour: true, PaperNames: []string{"A4"}, StatusBits: stPaused},
	})
	_, err := agent.TestPrint()
	if err == nil {
		t.Fatal("error expected")
	}
	for _, want := range []string{"Paper jam", "Paper finished", "paused"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("message mein %q nahi: %s", want, err)
		}
	}
}

// Spool fail ho to printer ke naam ke saath error (khamoshi nahi).
func TestTestPrintSubmitErrorNamed(t *testing.T) {
	agent, plat := newTestPrintAgent(t, []RawPrinter{
		{Name: "Epson L3210", Colour: true, PaperNames: []string{"A4"}},
	})
	plat.submitErr = errors.New("print engine missing")
	_, err := agent.TestPrint()
	if err == nil || !strings.Contains(err.Error(), "Epson L3210") ||
		!strings.Contains(err.Error(), "print engine missing") {
		t.Fatalf("err = %v", err)
	}
}

// Dusra test print pehle ke chalte hue: turant "already being
// sent" jawab, dusra job nahi.
func TestTestPrintConcurrentRejected(t *testing.T) {
	agent, plat := newTestPrintAgent(t, []RawPrinter{
		{Name: "Epson L3210", Colour: true, PaperNames: []string{"A4"}},
	})
	release := make(chan struct{})
	plat.onSubmit = func() { <-release }
	done := make(chan error, 1)
	go func() {
		_, err := agent.TestPrint()
		done <- err
	}()
	// Pehla submit tak pahunche, phir dusra click.
	deadline := time.Now().Add(2 * time.Second)
	for plat.submitCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	_, err := agent.TestPrint()
	if err == nil || !strings.Contains(err.Error(), "already being sent") {
		t.Fatalf("dusra click err = %v", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("pehla TestPrint: %v", err)
	}
	if plat.submitCount() != 1 {
		t.Errorf("submitted = %v, want sirf 1", plat.submitted)
	}
}

// ChooseReadyPrinter: asal printing wala (Busy) printer kabhi
// nahi chuna jata.
func TestChooseReadyPrinterNeverBusy(t *testing.T) {
	busy := Classify(RawPrinter{Name: "Busy", Colour: true, PaperNames: []string{"A4"}, QueueCount: 1,
		JobStatuses: []uint32{jobPrinting}})
	if busy.Status != "busy" {
		t.Fatalf("asal printing classify: %+v", busy)
	}
	s := PrintSettings{Paper: "A4", Colour: true, Copies: 1}
	if ChooseReadyPrinter([]Printer{busy}, s) != nil {
		t.Error("busy printer ready ke naam par chuna gaya")
	}
}
