package core

import (
	"strings"
	"testing"
	"time"
)

// v1.1.7 print-engine suraksha (Basit Canon G2010/G4080 test,
// 2026-12-23): duplexlong sirf proven auto-duplex par, ID/passport
// sheet label se noscale, v1.2.0 se simplex lazmi (driver
// default manual duplex override), landscape token kabhi nahi,
// media/quality driver default (Sumatra se set hi nahi hote).

func TestProvenAutoDuplexSakhtJaanch(t *testing.T) {
	cases := []struct {
		name, driver string
		dc           bool
		want         bool
	}{
		// Manual-duplex Canon: driver DC_DUPLEX bolta hai, phir bhi nahi.
		{"Canon G2010 series", "Canon G2010 series", true, false},
		{"Canon G4080 series", "Canon G4080 series", true, false},
		{"Canon G3010 series", "Canon G3010 series", true, false},
		{"Epson L3150 Series", "Epson L3150 Series", true, false},
		{"HP Smart Tank 580", "HP Smart Tank 580", true, false},
		{"HP DeskJet 2720", "HP DeskJet 2720", true, false},
		{"Brother DCP-T420W", "Brother DCP-T420W", true, false},
		// Anjaan inkjet: saboot nahi, single-side hi surakshit hai.
		{"Canon TS6370 series", "Canon TS6370 series", true, false},
		{"Canon Test", "Canon Test", true, false},
		// Driver duplex bole hi na to kabhi nahi, laser ho tab bhi.
		{"HP LaserJet P1108", "HP LaserJet P1108", false, false},
		{"Canon G6070 series", "Canon G6070 series", false, false},
		// Proven auto-duplex: laser + mashhoor auto series.
		{"HP LaserJet Pro M404dn", "HP LaserJet Pro M404dn", true, true},
		{"HP Color LaserJet Pro M255dw", "HP Color LaserJet Pro M255dw", true, true},
		{"Brother DCP-L2540DW", "Brother DCP-L2540DW", true, true},
		{"Canon imageCLASS MF244dw", "Canon imageCLASS MF244dw", true, true},
		{"Canon G6070 series", "Canon G6070 series", true, true},
		{"Canon G7070 series", "Canon G7070 series", true, true},
		{"Epson L6270 Series", "Epson L6270 Series", true, true},
		{"HP OfficeJet Pro 9010", "HP OfficeJet Pro 9010", true, true},
		{"Kyocera ECOSYS P2040dn", "Kyocera ECOSYS P2040dn", true, true},
	}
	for _, c := range cases {
		if got := ProvenAutoDuplex(c.name, c.driver, c.dc); got != c.want {
			t.Errorf("ProvenAutoDuplex(%q, dc=%v) = %v, want %v", c.name, c.dc, got, c.want)
		}
	}
	// Classify mein AutoDuplex bane, lekin server ko jane wali
	// capabilities.duplex driver report jaisi hi rahe (warna server
	// double order is computer ko dega hi nahi aur order atkega;
	// agent use single-side chhap kar poora karta hai).
	p := Classify(RawPrinter{Name: "Canon G2010 series", DriverName: "Canon G2010 series",
		Colour: true, Duplex: true, PaperNames: []string{"A4"}})
	if p.AutoDuplex || !p.Duplex || !p.Capabilities.Duplex {
		t.Errorf("G2010 classify: AutoDuplex=%v Duplex=%v caps=%+v", p.AutoDuplex, p.Duplex, p.Capabilities)
	}
}

func TestSumatraSettingsHalkiAurExact(t *testing.T) {
	cases := []struct {
		name string
		s    PrintSettings
		want string
	}{
		// Aam document: shrink + simplex (driver default manual
		// duplex ON ho to bhi ek-side pakka), landscape nahi.
		{"document single landscape", PrintSettings{Paper: "A4", Colour: false, Duplex: "single", Copies: 1, Kind: "Document", Orientation: "landscape"},
			"shrink,monochrome,simplex,1x,paper=A4"},
		// Double order manual/unproven printer par: token nahi, single-side.
		{"document double unproven", PrintSettings{Paper: "A4", Colour: false, Duplex: "double", Copies: 2, Kind: "Document", Orientation: "landscape"},
			"shrink,monochrome,simplex,2x,paper=A4"},
		// Double order proven auto-duplex par: duplexlong bacha rahe.
		{"document double proven", PrintSettings{Paper: "A4", Colour: true, Duplex: "double", Copies: 1, Kind: "Document", AutoDuplex: true},
			"shrink,color,duplexlong,1x,paper=A4"},
		// Landscape double proven par duplexshort — peeche wali
		// side ulti na chhape; landscape token phir bhi kabhi nahi
		// (Sumatra chaudi page khud ghumata hai).
		{"landscape double proven", PrintSettings{Paper: "A4", Colour: true, Duplex: "double", Copies: 1, Kind: "Document", AutoDuplex: true, Orientation: "landscape"},
			"shrink,color,duplexshort,1x,paper=A4"},
		{"a3 document", PrintSettings{Paper: "A3", Colour: false, Duplex: "single", Copies: 1, Kind: "Document"},
			"shrink,monochrome,simplex,1x,paper=A3"},
		// ID/passport sheet insani label se noscale (purana bug:
		// label code-list se match nahi hota tha, sheet shrink hoti thi).
		{"aadhaar sheet A4", PrintSettings{Paper: "A4", Colour: true, Duplex: "single", Copies: 1, Kind: "Aadhaar card", Category: "id"},
			"noscale,color,simplex,1x,paper=A4"},
		{"pan sheet label only", PrintSettings{Paper: "A4", Colour: true, Duplex: "single", Copies: 1, Kind: "PAN card"},
			"noscale,color,simplex,1x,paper=A4"},
		{"passport photos sheet A4", PrintSettings{Paper: "A4", Colour: true, Duplex: "single", Copies: 1, Kind: "Passport photos · 8 copies on A4", Category: "photo", PaperType: "photo", Orientation: "landscape"},
			"noscale,color,simplex,1x,paper=A4"},
		{"category id generic label", PrintSettings{Paper: "A4", Colour: false, Duplex: "single", Copies: 1, Kind: "Card", Category: "id"},
			"noscale,monochrome,simplex,1x,paper=A4"},
		{"photo paper 4x6", PrintSettings{Paper: "4x6", Colour: true, Duplex: "single", Copies: 1, Kind: "Edited photo", PaperType: "photo"},
			"noscale,color,simplex,1x,paper=102mm x 152mm"},
		// Poori page wale document exact nahi: shrink hi surakshit.
		{"marksheet", PrintSettings{Paper: "A4", Colour: false, Duplex: "single", Copies: 1, Kind: "Marksheet", Category: "document"},
			"shrink,monochrome,simplex,1x,paper=A4"},
		{"edited photo A4 standard", PrintSettings{Paper: "A4", Colour: true, Duplex: "single", Copies: 1, Kind: "Edited photo", Category: "photo"},
			"shrink,color,simplex,1x,paper=A4"},
		{"video kind id substring nahi", PrintSettings{Paper: "A4", Colour: true, Duplex: "single", Copies: 1, Kind: "Video still"},
			"shrink,color,simplex,1x,paper=A4"},
		// Paper maloom na ho to paper token hi nahi (driver default).
		{"paper unknown", PrintSettings{Paper: "", Colour: true, Duplex: "single", Copies: 1, Kind: "Document"},
			"shrink,color,simplex,1x"},
	}
	for _, c := range cases {
		got := SumatraSettings(c.s)
		if got != c.want {
			t.Errorf("%s: %q want %q", c.name, got, c.want)
		}
		if strings.Contains(got, "landscape") {
			t.Errorf("%s: ghair-zaroori token gaya: %q", c.name, got)
		}
	}
	// Server exactSize flag aaye to label kuch bhi ho, noscale.
	s := DocSettings{PaperSize: "A4", ColorMode: "color", Sides: "single",
		Copies: 1, Kind: "Document", ExactSize: true}.ToPrintSettings()
	if got := SumatraSettings(s); got != "noscale,color,simplex,1x,paper=A4" {
		t.Errorf("exactSize flag: %q", got)
	}
	// Passport copies wala sheet bhi conversion se exact bane.
	s = DocSettings{PaperSize: "A4", PaperType: "photo", ColorMode: "color",
		Sides: "single", Copies: 1, PassportCopies: 8, Kind: "Passport photos"}.ToPrintSettings()
	if !s.ExactSize || SumatraSettings(s) != "noscale,color,simplex,1x,paper=A4" {
		t.Errorf("passport copies exact: %+v %q", s, SumatraSettings(s))
	}
}

// Offline ka farq: agent job Error par khud offline nahi banata.
// Offline sirf Windows ke PRINTER_STATUS_OFFLINE/NOT_AVAILABLE bit
// par aata hai; job error akela QueueError + status Error hai,
// Ready kabhi nahi (ghost queue routing/test se bahar rahe).
// Classify mein sticky state nahi: bit+queue saaf hote hi Ready
// wapas (fault yaad Agent level par hai, selection peeche rakhti hai).
func TestClassifyOfflineFarqAurRecovery(t *testing.T) {
	base := RawPrinter{Name: "Canon G2010 series", DriverName: "Canon G2010 series",
		Colour: true, Duplex: true, PaperNames: []string{"A4"}}

	// Taaza PRINTING+Error Canon ka asal print hai (v1.2.6):
	// Busy, QueueError nahi — warna har sheet par Error flap.
	jobErr := base
	jobErr.QueueCount = 1
	jobErr.JobStatuses = []uint32{jobPrinting | jobError}
	p := Classify(jobErr)
	if p.Status != "busy" || p.QueueError || !p.Printing {
		t.Errorf("taaza printing+error Busy hona chahiye: %+v", p)
	}
	// Wahi job hadd se purana ho to atka ghost: Error +
	// QueueError, Ready/Busy kabhi nahi.
	jobErr.Jobs = []SpoolJob{{Status: jobPrinting | jobError,
		Submitted: time.Now().Add(-time.Hour)}}
	jobErr.JobStatuses = nil
	if p = Classify(jobErr); p.Status != "error" || !p.QueueError {
		t.Errorf("purana atka job error Error hona chahiye, offline/ready/busy nahi: %+v", p)
	}
	jobErr.Jobs = nil
	jobErr.JobStatuses = []uint32{jobPrinting | jobError}

	winOffline := base
	winOffline.StatusBits = stOffline
	winOffline.QueueCount = 1
	winOffline.JobStatuses = []uint32{jobPrinting | jobError}
	if p = Classify(winOffline); p.Status != "offline" {
		t.Errorf("windows offline bit: %+v", p)
	}

	// Job cancel/fail ke baad queue saaf, bit saaf -> foran Ready.
	if p = Classify(base); p.Status != "ready" || p.QueueError || p.QueueCount != 0 {
		t.Errorf("recovery ready: %+v", p)
	}
}

// Poora flow: server double order manual-duplex Canon ko de to
// agent fail/latka nahi karta — single-side chhap kar jobDone.
func TestManualDuplexDoubleOrderSingleSidePrint(t *testing.T) {
	agent, _, plat, mock := newTestAgent(t)
	plat.mu.Lock()
	plat.rawPrinters = []RawPrinter{
		{Name: "Canon G2010 series", DriverName: "Canon G2010 series", Colour: true,
			Duplex: true, PaperNames: []string{"A4", "4 x 6 in"}, IsDefault: true},
	}
	plat.mu.Unlock()
	agent.prnMu.Lock()
	agent.prnCacheAt = time.Time{} // taaza printer list majboor karo
	agent.prnMu.Unlock()

	double := map[string]any{"paperSize": "A4", "paperType": "standard", "colorMode": "bw",
		"sides": "double", "copies": 1, "pages": 3, "orientation": "portrait",
		"passportCopies": 0, "kind": "Document", "category": "document"}
	mock.job = mock.makeJob(nil, mock.doc(0, false, "Canon G2010 series", double))
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle: %v", err)
	}
	if plat.printCount() != 1 || mock.doneCalls != 1 || mock.failedCalls != 0 {
		t.Fatalf("printed=%d done=%d failed=%d", plat.printCount(), mock.doneCalls, mock.failedCalls)
	}
	s := plat.settings[0]
	if s.Duplex != "single" || s.AutoDuplex {
		t.Fatalf("manual duplex downgrade nahi hua: %+v", s)
	}
	if got := SumatraSettings(s); got != "shrink,monochrome,simplex,1x,paper=A4" {
		t.Fatalf("sumatra settings: %q", got)
	}
}
