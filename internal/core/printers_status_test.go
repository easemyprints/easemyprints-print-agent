package core

import (
	"encoding/json"
	"log"
	"strings"
	"testing"
	"time"
)

// Basit ka locked printer-status rule (2026-12-23, v1.1.4):
//
//	offline              -> sirf Offline, queue kuch bhi ho
//	online + asal printing (job-level JOB_STATUS_PRINTING) -> Busy
//	online + aam queued jobs  -> Ready + queueCount alag
//	online + error/atka job   -> Error + queueCount, Ready kabhi nahi
//	online + koi job nahi     -> Ready
//
// Printer-level BUSY/PRINTING bits akela Busy ka saboot nahi —
// spooler atki queue par bhi woh bits laga deta hai (dashboard
// par galat "Printers busy 1, queue jobs 7" wahi tha).
func TestClassifyStatusRule(t *testing.T) {
	cases := []struct {
		name       string
		raw        RawPrinter
		wantStatus string
		wantQueue  int
	}{
		{
			name: "screenshot: offline + 7 atke jobs + busy/printing bits",
			raw: RawPrinter{Name: "P", Colour: true, PaperNames: []string{"A4"},
				StatusBits: stOffline | stBusy | stPrinting, QueueCount: 7,
				JobStatuses: []uint32{jobPrinting, jobError, 0, 0, 0, 0, 0}},
			wantStatus: "offline", wantQueue: 7,
		},
		{
			name: "not-available + queue",
			raw: RawPrinter{Name: "P", Colour: true, PaperNames: []string{"A4"},
				StatusBits: stNotAvailable, QueueCount: 3},
			wantStatus: "offline", wantQueue: 3,
		},
		{
			// Basit 2026-12-23 04:55 asal case: USB disconnect par
			// StatusBits 0 (Ready jaisa), sirf WORK_OFFLINE attribute.
			name: "disconnect: status 0 + WORK_OFFLINE attribute",
			raw: RawPrinter{Name: "P", Colour: true, PaperNames: []string{"A4"},
				StatusBits: 0, Attributes: attrWorkOffline},
			wantStatus: "offline", wantQueue: 0,
		},
		{
			name: "disconnect + queue + busy bits, WORK_OFFLINE",
			raw: RawPrinter{Name: "P", Colour: true, PaperNames: []string{"A4"},
				StatusBits: stBusy | stPrinting, Attributes: attrWorkOffline,
				QueueCount: 2, JobStatuses: []uint32{jobPrinting, 0}},
			wantStatus: "offline", wantQueue: 2,
		},
		{
			name: "server unknown (network printer gayab)",
			raw: RawPrinter{Name: "P", Colour: true, PaperNames: []string{"A4"},
				StatusBits: stServerUnknown},
			wantStatus: "offline", wantQueue: 0,
		},
		{
			name: "pending deletion",
			raw: RawPrinter{Name: "P", Colour: true, PaperNames: []string{"A4"},
				StatusBits: stPendingDeletion},
			wantStatus: "offline", wantQueue: 0,
		},
		{
			// Aam attributes (local/shared/default) offline nahi banate.
			name: "aam attributes + koi job nahi = ready",
			raw: RawPrinter{Name: "P", Colour: true, PaperNames: []string{"A4"},
				Attributes: 0x40 | 0x08 | 0x04},
			wantStatus: "ready", wantQueue: 0,
		},
		{
			name: "online + 7 atke jobs (error wale), printer bits busy/printing, koi job print nahi kar raha",
			raw: RawPrinter{Name: "P", Colour: true, PaperNames: []string{"A4"},
				StatusBits: stBusy | stPrinting, QueueCount: 7,
				JobStatuses: []uint32{jobError, jobPaused, jobOffline, jobSpooling, 0, jobRetained, jobBlockedDevQ}},
			wantStatus: "error", wantQueue: 7,
		},
		{
			name: "online + queue, job-level jaankari nahi mili (EnumJobs fail)",
			raw: RawPrinter{Name: "P", Colour: true, PaperNames: []string{"A4"},
				StatusBits: stBusy | stPrinting, QueueCount: 7},
			wantStatus: "ready", wantQueue: 7,
		},
		{
			name: "online + asal printing job",
			raw: RawPrinter{Name: "P", Colour: true, PaperNames: []string{"A4"},
				StatusBits: stBusy | stPrinting, QueueCount: 2,
				JobStatuses: []uint32{jobPrinting, 0}},
			wantStatus: "busy", wantQueue: 2,
		},
		{
			// Taaza PRINTING+Error = Canon asal mein chhap raha
			// hai (status monitor Error bit lagata hai) — Busy,
			// Error flap nahi (v1.2.6).
			name: "taaza printing + naram error bit (canon asal print)",
			raw: RawPrinter{Name: "P", Colour: true, PaperNames: []string{"A4"},
				QueueCount: 1, JobStatuses: []uint32{jobPrinting | jobError}},
			wantStatus: "busy", wantQueue: 1,
		},
		{
			// Wahi haalat hadd se purani = atka ghost, Error hi.
			name: "purana printing + error atka (ghost queue)",
			raw: RawPrinter{Name: "P", Colour: true, PaperNames: []string{"A4"},
				QueueCount: 1,
				Jobs: []SpoolJob{{Status: jobPrinting | jobError,
					Submitted: time.Now().Add(-time.Hour)}}},
			wantStatus: "error", wantQueue: 1,
		},
		{
			name: "printing bit par job paused/offline/paper-out (atki queue)",
			raw: RawPrinter{Name: "P", Colour: true, PaperNames: []string{"A4"},
				QueueCount:  3,
				JobStatuses: []uint32{jobPrinting | jobPaused, jobPrinting | jobOffline, jobPrinting | jobPaperOut}},
			wantStatus: "error", wantQueue: 3,
		},
		{
			name: "spooling + printing (asal bhej raha hai)",
			raw: RawPrinter{Name: "P", Colour: true, PaperNames: []string{"A4"},
				QueueCount: 1, JobStatuses: []uint32{jobSpooling | jobPrinting}},
			wantStatus: "busy", wantQueue: 1,
		},
		{
			name:       "online + koi job nahi",
			raw:        RawPrinter{Name: "P", Colour: true, PaperNames: []string{"A4"}},
			wantStatus: "ready", wantQueue: 0,
		},
		{
			name: "queue khali + sirf BUSY bit",
			raw: RawPrinter{Name: "P", Colour: true, PaperNames: []string{"A4"},
				StatusBits: stBusy},
			wantStatus: "ready", wantQueue: 0,
		},
		{
			name: "queue khali + PRINTING bit (direct print)",
			raw: RawPrinter{Name: "P", Colour: true, PaperNames: []string{"A4"},
				StatusBits: stPrinting},
			wantStatus: "busy", wantQueue: 0,
		},
		{
			name: "Windows paused + 7 atke jobs",
			raw: RawPrinter{Name: "P", Colour: true, PaperNames: []string{"A4"},
				StatusBits: stPaused | stBusy, QueueCount: 7,
				JobStatuses: []uint32{jobPaused, 0, 0, 0, 0, 0, 0}},
			wantStatus: "ready", wantQueue: 7,
		},
		{
			name: "paper jam printing ke beech bhi jam hi",
			raw: RawPrinter{Name: "P", Colour: true, PaperNames: []string{"A4"},
				StatusBits: stPaperJam | stPrinting, QueueCount: 1,
				JobStatuses: []uint32{jobPrinting}},
			wantStatus: "paper_jam", wantQueue: 1,
		},
		{
			name: "paper out",
			raw: RawPrinter{Name: "P", Colour: true, PaperNames: []string{"A4"},
				StatusBits: stPaperOut, QueueCount: 2},
			wantStatus: "paper_out", wantQueue: 2,
		},
		{
			name: "printer error",
			raw: RawPrinter{Name: "P", Colour: true, PaperNames: []string{"A4"},
				StatusBits: stError, QueueCount: 2},
			wantStatus: "error", wantQueue: 2,
		},
	}
	for _, c := range cases {
		p := Classify(c.raw)
		if p.Status != c.wantStatus || p.QueueCount != c.wantQueue {
			t.Errorf("%s: status=%q queue=%d, want %q/%d (%+v)",
				c.name, p.Status, p.QueueCount, c.wantStatus, c.wantQueue, p)
		}
	}
}

// Wire par status + queueCount alag-alag jayein, Paused local rahe.
func TestPrinterWireStatusAndQueueSeparate(t *testing.T) {
	p := Classify(RawPrinter{Name: "Canon G3010", Colour: true, PaperNames: []string{"A4"},
		StatusBits: stPaused | stBusy, QueueCount: 7})
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, want := range []string{`"status":"ready"`, `"queueCount":7`, "Printer paused in Windows"} {
		if !strings.Contains(s, want) {
			t.Errorf("wire mein %q nahi: %s", want, s)
		}
	}
	if strings.Contains(s, "Paused") || strings.Contains(s, `"busy"`) {
		t.Errorf("wire mein Paused/busy leak: %s", s)
	}
	if !p.Paused {
		t.Errorf("local Paused flag nahi: %+v", p)
	}
}

// Test print hifazat: Ready+atke jobs / paused / busy / offline —
// kisi par test page nahi; saaf ready mile to wahi, default atka
// ho tab bhi.
func TestChooseReadyPrinterStatusRule(t *testing.T) {
	s := PrintSettings{Paper: "A4", Colour: true, Copies: 1}
	queued := Classify(RawPrinter{Name: "Queued", Colour: true, PaperNames: []string{"A4"}, QueueCount: 7})
	paused := Classify(RawPrinter{Name: "Paused", Colour: true, PaperNames: []string{"A4"}, StatusBits: stPaused})
	busy := Classify(RawPrinter{Name: "Busy", Colour: true, PaperNames: []string{"A4"}, QueueCount: 1,
		JobStatuses: []uint32{jobPrinting}})
	off := Classify(RawPrinter{Name: "Off", Colour: true, PaperNames: []string{"A4"}, StatusBits: stOffline, QueueCount: 7})
	clean := Classify(RawPrinter{Name: "Clean", Colour: true, PaperNames: []string{"A4"}})
	queuedDef := Classify(RawPrinter{Name: "QueuedDef", Colour: true, PaperNames: []string{"A4"}, QueueCount: 7, IsDefault: true})

	for name, list := range map[string][]Printer{
		"queued only":  {queued},
		"paused only":  {paused},
		"busy only":    {busy},
		"offline only": {off},
		"sab atke":     {queued, paused, busy, off},
	} {
		if p := ChooseReadyPrinter(list, s); p != nil {
			t.Errorf("%s: test print ke liye %q chuna gaya", name, p.Name)
		}
	}
	if p := ChooseReadyPrinter([]Printer{queuedDef, paused, clean}, s); p == nil || p.Name != "Clean" {
		t.Errorf("saaf ready nahi mila: %+v", p)
	}
	// Wajah saaf ho: Ready + queue, Busy shabd nahi.
	reason := PrinterStatusReason(queued)
	if !strings.Contains(reason, "Ready") || !strings.Contains(reason, "7 job") ||
		strings.Contains(reason, "Busy") {
		t.Errorf("queued wajah: %q", reason)
	}
	if r := PrinterStatusReason(paused); !strings.Contains(r, "paused") {
		t.Errorf("paused wajah: %q", r)
	}
}

// Disconnect ke baad Ready kabhi nahi (Basit, 2026-12-23 04:55):
//  1. printer scan list se gayab -> Offline bankar jata hai,
//     chup-chaap list se hat nahi jata; wapas aaye to Ready.
//  2. safal scan purana ho jaye (scan fail/atka) -> cached Ready
//     Offline bankar jata hai, heartbeat purani Ready nahi bhejta.
//  3. job par sirf OFFLINE bit -> QueueError + status Error
//     (order/test is queue par nahi jayega, Ready kabhi nahi;
//     asal disconnect printer-level bit se Offline banta hai).
func TestPrinterDisconnectNeverReady(t *testing.T) {
	plat := &fakePlatform{rawPrinters: []RawPrinter{
		{Name: "Canon G2010", Colour: true, PaperNames: []string{"A4"}, IsDefault: true},
		{Name: "HP Mono", Colour: false, PaperNames: []string{"A4"}},
	}}
	a := &Agent{
		Platform: plat, Log: log.New(&strings.Builder{}, "", 0),
		now: time.Now, prnGone: map[string]time.Time{},
	}
	scan := func() []Printer {
		a.prnMu.Lock()
		a.prnFetchGen++
		gen := a.prnFetchGen
		a.prnMu.Unlock()
		done := make(chan struct{})
		a.fetchPrinters(gen, done)
		<-done
		return a.cachedPrinters()
	}
	byName := func(list []Printer, name string) *Printer {
		for i := range list {
			if list[i].Name == name {
				return &list[i]
			}
		}
		return nil
	}

	list := scan()
	if p := byName(list, "Canon G2010"); p == nil || p.Status != "ready" {
		t.Fatalf("pehli scan ready nahi: %+v", list)
	}

	// Canon disconnect: enumeration se hi gayab.
	plat.mu.Lock()
	plat.rawPrinters = []RawPrinter{
		{Name: "HP Mono", Colour: false, PaperNames: []string{"A4"}},
	}
	plat.mu.Unlock()
	list = scan()
	p := byName(list, "Canon G2010")
	if p == nil {
		t.Fatalf("gayab printer list se hat gaya, Offline dikhna chahiye tha: %+v", list)
	}
	if p.Status != "offline" || p.Printing || p.QueueCount != 0 ||
		!strings.Contains(p.AlertMessage, "disconnected") {
		t.Errorf("gayab printer Offline nahi: %+v", *p)
	}
	if q := byName(list, "HP Mono"); q == nil || q.Status != "ready" {
		t.Errorf("dusra printer ready rehna chahiye: %+v", list)
	}
	// Dobara scan par bhi Offline hi (bhoot Ready nahi banta).
	if p = byName(scan(), "Canon G2010"); p == nil || p.Status != "offline" {
		t.Errorf("dusri scan mein gayab printer: %+v", p)
	}

	// Canon wapas jud gaya -> foran Ready, tombstone saaf.
	plat.mu.Lock()
	plat.rawPrinters = []RawPrinter{
		{Name: "Canon G2010", Colour: true, PaperNames: []string{"A4"}, IsDefault: true},
		{Name: "HP Mono", Colour: false, PaperNames: []string{"A4"}},
	}
	plat.mu.Unlock()
	if p = byName(scan(), "Canon G2010"); p == nil || p.Status != "ready" {
		t.Errorf("wapas juda printer ready nahi: %+v", p)
	}

	// Scan fail/atka: safal scan 31s purana -> cached Ready
	// Offline bankar jayegi, taaza scan aate hi asal haalat.
	a.prnMu.Lock()
	a.prnSuccessAt = time.Now().Add(-31 * time.Second)
	a.prnMu.Unlock()
	for _, pr := range a.cachedPrinters() {
		if pr.Status != "offline" || pr.Printing {
			t.Errorf("stale scan par %s status=%q, Offline hona chahiye", pr.Name, pr.Status)
		}
	}
	list = scan()
	if p = byName(list, "Canon G2010"); p == nil || p.Status != "ready" {
		t.Errorf("taaza scan ke baad ready nahi: %+v", p)
	}

	// Job OFFLINE bit akela: QueueError + status Error, Ready nahi.
	jp := Classify(RawPrinter{Name: "P", Colour: true, PaperNames: []string{"A4"},
		QueueCount: 1, JobStatuses: []uint32{jobOffline}})
	if jp.Status != "error" || !jp.QueueError {
		t.Errorf("job offline bit: status=%q queueError=%v, want error/true", jp.Status, jp.QueueError)
	}
}
