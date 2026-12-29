package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNormalizePairingCode(t *testing.T) {
	cases := map[string]string{
		"abcd-1234":     "ABCD-1234",
		"abcd1234":      "ABCD-1234",
		" AB CD 12 34 ": "ABCD-1234",
		"short":         "SHORT",
	}
	for in, want := range cases {
		if got := NormalizePairingCode(in); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
}

func TestClassifyAndChoose(t *testing.T) {
	colour := Classify(RawPrinter{Name: "Canon G3010", Colour: true, Duplex: false, PaperNames: []string{"A4", "4x6"}})
	mono := Classify(RawPrinter{Name: "HP LaserJet", Colour: false, Duplex: true, PaperNames: []string{"A4"}, IsDefault: true})
	a3 := Classify(RawPrinter{Name: "Epson A3", Colour: true, PaperNames: []string{"A4", "A3"}})
	jam := Classify(RawPrinter{Name: "Brother", Colour: true, PaperNames: []string{"A4"}, StatusBits: 0x8})
	if colour.Kind != "colour" || !colour.Photo {
		t.Errorf("colour classify: %+v", colour)
	}
	if mono.Kind != "bw" || a3.Kind != "a3" || jam.Status != "paper_jam" {
		t.Errorf("kinds: %s %s %s", mono.Kind, a3.Kind, jam.Status)
	}
	printers := []Printer{mono, colour, a3, jam}
	// Colour A4 -> colour ya a3 (jam wala nahi, mono nahi)
	p := ChoosePrinter(printers, PrintSettings{Paper: "A4", Colour: true, Copies: 1})
	if p == nil || !p.Colour || p.Status != "ready" {
		t.Errorf("colour choose: %+v", p)
	}
	// A3 -> sirf a3 printer
	p = ChoosePrinter(printers, PrintSettings{Paper: "A3", Colour: false, Copies: 1})
	if p == nil || p.Name != "Epson A3" {
		t.Errorf("a3 choose: %+v", p)
	}
	// B&W -> default mono preference
	p = ChoosePrinter(printers, PrintSettings{Paper: "A4", Colour: false, Copies: 1})
	if p == nil || p.Name != "HP LaserJet" {
		t.Errorf("bw choose: %+v", p)
	}
	// Photo -> photo capable
	p = ChoosePrinter(printers, PrintSettings{Paper: "photo", Colour: true, Kind: "passport", Copies: 1})
	if p == nil || p.Name != "Canon G3010" {
		t.Errorf("photo choose: %+v", p)
	}
	// Sab offline -> nil
	off := Classify(RawPrinter{Name: "X", Colour: true, PaperNames: []string{"A4"}, StatusBits: 0x80})
	if ChoosePrinter([]Printer{off}, PrintSettings{Paper: "A4", Colour: true}) != nil {
		t.Error("offline printer chosen")
	}
	// Basit rule (2026-12-23): queue mein atke jobs wala online
	// printer Busy NAHI, Ready + queueCount hai; par test print
	// (ChooseReadyPrinter) us par kabhi job nahi bhejega — atki
	// queue ke peeche nahi latkega.
	queued := Classify(RawPrinter{Name: "QueuedColour", Colour: true, PaperNames: []string{"A4"}, QueueCount: 2})
	if queued.Status != "ready" || queued.QueueCount != 2 {
		t.Errorf("queue>0 classify: %+v", queued)
	}
	if ChooseReadyPrinter([]Printer{queued}, PrintSettings{Paper: "A4", Colour: true}) != nil {
		t.Error("queued printer chosen for test print")
	}
	// Default ki queue atki ho to dusra saaf ready printer mile.
	queuedDef := Classify(RawPrinter{Name: "QueuedDefault", Colour: true, PaperNames: []string{"A4"}, QueueCount: 1, IsDefault: true})
	p = ChooseReadyPrinter([]Printer{queuedDef, colour}, PrintSettings{Paper: "A4", Colour: true})
	if p == nil || p.Name != "Canon G3010" {
		t.Errorf("clean ready over queued default: %+v", p)
	}
	// Screenshot wala case (2026-12-23): ek offline, ek ready par
	// queue atki -> test print ke liye koi printer nahi.
	if ChooseReadyPrinter([]Printer{off, queued}, PrintSettings{Paper: "A4", Colour: true}) != nil {
		t.Error("offline+queued chosen for test print")
	}
	// Paused printer: status Ready (Busy sirf asal printing par)
	// + Paused flag + wajah, par test print ke liye kabhi nahi.
	paused := Classify(RawPrinter{Name: "Paused", Colour: true, PaperNames: []string{"A4"}, StatusBits: 0x1})
	if paused.Status != "ready" || !paused.Paused || paused.AlertMessage == "" ||
		ChooseReadyPrinter([]Printer{paused}, PrintSettings{Paper: "A4", Colour: true}) != nil {
		t.Errorf("paused classify/choose: %+v", paused)
	}
	if !IsVirtualPrinter("Microsoft Print to PDF") || IsVirtualPrinter("Canon G3010") {
		t.Error("virtual filter")
	}
}

func TestSumatraSettings(t *testing.T) {
	got := SumatraSettings(PrintSettings{Paper: "A4", Colour: false, Duplex: "double", Copies: 3, AutoDuplex: true})
	want := "shrink,monochrome,duplexlong,3x,paper=A4"
	if got != want {
		t.Errorf("%q want %q", got, want)
	}
	got = SumatraSettings(PrintSettings{Paper: "photo", Colour: true, Duplex: "single", Copies: 0})
	if got != "noscale,color,simplex,1x,paper=102mm x 152mm" {
		t.Errorf("photo: %q", got)
	}
}

func TestJournalIdempotency(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.SetJob(JobRecord{JobID: "j1", OrderToken: "EMP-1", State: "printing", File: filepath.Join(dir, "jobs", "j1.pdf")})
	// Restart simulate: naya Store
	s2, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	rec := s2.Job("j1")
	if rec == nil || rec.State != "printing" {
		t.Fatalf("journal restart: %+v", rec)
	}
	if len(s2.PendingJobs()) != 1 {
		t.Fatal("pending jobs")
	}
	s2.SetJob(JobRecord{JobID: "j1", OrderID: "j1", OrderToken: "EMP-1", State: "done", DocsDone: []int{0, 2}, CurrentDoc: -1, UncertainDoc: -1})
	if s2.Job("j1").State != "done" {
		t.Fatal("done state")
	}
}

func TestVersionNewer(t *testing.T) {
	if !VersionNewer("1.0.1", "1.0.0") || VersionNewer("1.0.0", "1.0.0") || VersionNewer("0.9.9", "1.0.0") {
		t.Error("version compare")
	}
}

func TestTestPagePDF(t *testing.T) {
	pdf := TestPagePDF("Test Shop (Main)")
	if !strings.HasPrefix(string(pdf), "%PDF-1.4") || !strings.Contains(string(pdf), "%%EOF") {
		t.Error("bad pdf")
	}
	_ = os.WriteFile(filepath.Join(t.TempDir(), "t.pdf"), pdf, 0o600)
}

func TestPrinterWireShapeCapabilitiesAndPaperSizes(t *testing.T) {
	// Driver naam "A4 210 x 297 mm" / "4 x 6 in" server whitelist
	// (A4/A3/A5/Letter/Legal/4x6/5x7/6x8/8x10) mein normalize hon,
	// capabilities{color,duplex,photo} jayein.
	p := Classify(RawPrinter{Name: "Canon G3010", Colour: true, Duplex: false,
		PaperNames: []string{"A4 210 x 297 mm", "4 x 6 in", "Letter", "Envelope DL"}})
	want := []string{"A4", "4x6", "Letter"}
	if len(p.PaperSizes) != len(want) {
		t.Fatalf("paperSizes=%v want %v", p.PaperSizes, want)
	}
	for i := range want {
		if p.PaperSizes[i] != want[i] {
			t.Fatalf("paperSizes=%v want %v", p.PaperSizes, want)
		}
	}
	if !p.Capabilities.Color || p.Capabilities.Duplex || !p.Capabilities.Photo {
		t.Fatalf("capabilities: %+v", p.Capabilities)
	}
	mono := Classify(RawPrinter{Name: "HP LaserJet", Colour: false, Duplex: true,
		PaperNames: []string{"A4", "A3"}})
	if mono.Capabilities.Color || !mono.Capabilities.Duplex || mono.Capabilities.Photo {
		t.Fatalf("mono capabilities: %+v", mono.Capabilities)
	}
	if len(mono.PaperSizes) != 2 || mono.PaperSizes[1] != "A3" {
		t.Fatalf("mono papers: %v", mono.PaperSizes)
	}
}

func TestDocSettingsConversionAndSumatraPaperSizes(t *testing.T) {
	d := DocSettings{PaperSize: "4x6", PaperType: "photo", ColorMode: "color",
		Sides: "single", Copies: 3, Orientation: "portrait", Kind: "passport"}
	s := d.ToPrintSettings()
	if s.Paper != "4x6" || !s.Colour || s.Duplex != "single" || s.Copies != 3 {
		t.Fatalf("convert: %+v", s)
	}
	if got := SumatraSettings(s); got != "noscale,color,simplex,3x,paper=102mm x 152mm" {
		t.Fatalf("sumatra 4x6: %q", got)
	}
	// Double order, lekin printer proven auto-duplex nahi
	// (conversion mein AutoDuplex hamesha false; agent printer
	// dekh kar set karta hai) -> duplexlong token nahi, single-side.
	bw := DocSettings{PaperSize: "A3", ColorMode: "bw", Sides: "double", Copies: 1}.ToPrintSettings()
	if got := SumatraSettings(bw); got != "shrink,monochrome,simplex,1x,paper=A3" {
		t.Fatalf("sumatra A3: %q", got)
	}
	letter := DocSettings{PaperSize: "Letter", ColorMode: "bw", Sides: "single", Copies: 1}.ToPrintSettings()
	if got := SumatraSettings(letter); got != "shrink,monochrome,simplex,1x,paper=Letter" {
		t.Fatalf("sumatra Letter: %q", got)
	}
	// Khali/galat settings safe defaults
	def := DocSettings{}.ToPrintSettings()
	if def.Paper != "A4" || def.Colour || def.Copies != 1 || def.Duplex != "single" {
		t.Fatalf("defaults: %+v", def)
	}
}
