package core

import (
	"testing"
	"time"
)

// Basit test 2026-12-23 14:19 IST: 3 sheets safalta se chhap
// gayin, par dashboard par "the print job could not be found in
// the Windows print queue, so printing could not be confirmed"
// aur order Printing par atka, Ready popup/sound nahi aaya.
// Wajah: JOB_INFO_1.Submitted UTC hota hai, code use Local
// parse karta tha — IST par har job submit se 5.5 ghante purana
// lag kar MatchOwnSpoolJob se hamesha reject ho jata tha, job
// kabhi identify hi nahi hota tha. Ye test wahi haalat hai.
func TestSpoolSubmittedUTCISTMatch(t *testing.T) {
	ist := time.FixedZone("IST", 5*3600+1800)
	submitStart := time.Date(2026, 12, 23, 14, 19, 0, 0, ist)
	// Spooler Submitted UTC mein deta hai: 14:19 IST = 08:49 UTC.
	st := [8]uint16{2026, 12, 3, 23, 8, 49, 5, 0}
	submitted := SpoolSubmittedTime(st)
	if !submitted.Equal(submitStart.Add(5 * time.Second)) {
		t.Fatalf("submitted=%v, want submit ke 5s baad (%v)", submitted, submitStart)
	}
	jobs := []SpoolJob{{ID: 42, Document: "EaseMyPrints-order-doc0.pdf",
		Status: JobStatusPrinting, Submitted: submitted}}
	got := MatchOwnSpoolJob(map[uint32]bool{}, "EaseMyPrints-order-doc0.pdf",
		submitStart, jobs)
	if got == nil || got.ID != 42 {
		t.Fatalf("IST par apna job match nahi hua: %+v", got)
	}
	// Purana local-parse wala hisaab isiliye fail tha: wahi
	// fields local samjho to job 5.5 ghante purana lagta hai.
	localParsed := time.Date(2026, 12, 23, 8, 49, 5, 0, ist)
	if MatchOwnSpoolJob(map[uint32]bool{}, "EaseMyPrints-order-doc0.pdf",
		submitStart, []SpoolJob{{ID: 42,
			Document:  "EaseMyPrints-order-doc0.pdf",
			Submitted: localParsed}}) != nil {
		t.Fatal("local-parse wala purana job match ho gaya — test ki buniyaad galat hai")
	}
}

// Gayab job ka saboot v1.2.6: Canon PRINTING+Error mein chhapta
// hai, pagesPrinted 0 par atka rehta hai. Kaafi der progressing
// printing + bina fault gayab = chhap gaya. Bahut jaldi gayab
// (cancel/hataya) ya partial pages ya fault ke saath gayab =
// saboot nahi, jhoota Ready kabhi nahi.
func TestVanishedEvidenceProgressingCanon(t *testing.T) {
	cases := []struct {
		name string
		ev   VanishedEvidence
		want bool
	}{
		{"canon 3 sheet printing+error gayab",
			VanishedEvidence{ExpectedPages: 3, ProgressingPrintingFor: 45 * time.Second}, true},
		{"canon 1 sheet printing+error gayab",
			VanishedEvidence{ExpectedPages: 1, ProgressingPrintingFor: 10 * time.Second}, true},
		{"3 sheet 2s mein gayab = cancel, print nahi",
			VanishedEvidence{ExpectedPages: 3, ProgressingPrintingFor: 2 * time.Second}, false},
		{"saaf printing 3 sheet kaafi der",
			VanishedEvidence{ExpectedPages: 3, CleanPrintingFor: 30 * time.Second}, true},
		{"saaf printing 3 sheet bahut jaldi gayab",
			VanishedEvidence{ExpectedPages: 3, CleanPrintingFor: 1500 * time.Millisecond}, false},
		{"fault ke saath gayab saboot nahi (grace caller karega)",
			VanishedEvidence{ExpectedPages: 3, ProgressingPrintingFor: 45 * time.Second,
				PrinterFault: "printer is offline"}, false},
		{"pakka partial pages",
			VanishedEvidence{PagesPrinted: 1, TotalPages: 3, ExpectedPages: 3,
				ProgressingPrintingFor: 45 * time.Second}, false},
		{"spooling akela, printing kabhi nahi",
			VanishedEvidence{ExpectedPages: 1}, false},
		{"printed bit pakka saboot",
			VanishedEvidence{ExpectedPages: 3, SawPrintedBit: true,
				PrinterFault: "printer is offline"}, true},
	}
	for _, c := range cases {
		if got := VanishedJobPrintedEvidence(c.ev); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

// Tracker submit ke dauraan watcher + monitor dono ki haalat
// jama karta hai: PRINTING+Error muddat, gayab hona, pages.
func TestSpoolTrackerCanonChunk(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 14, 19, 0, 0, time.UTC)
	var tr SpoolTracker
	job := &SpoolJob{ID: 7, Document: "EaseMyPrints-order-doc0.pdf",
		Status: JobStatusSpooling, TotalPages: 3}
	tr.Observe(job, t0)
	job.Status = JobStatusPrinting | JobStatusError // Canon Error bit
	for i := 1; i <= 9; i++ {
		tr.Observe(job, t0.Add(time.Duration(i*5)*time.Second))
	}
	tr.Observe(nil, t0.Add(50*time.Second)) // chhap kar queue se gaya
	if !tr.Seen || !tr.Gone || !tr.SawAnyPrinting {
		t.Fatalf("tracker haalat galat: %+v", tr)
	}
	ev := tr.Evidence(3, "", t0.Add(50*time.Second))
	if ev.ProgressingPrintingFor < 40*time.Second {
		t.Fatalf("progressing muddat=%v, want >=40s", ev.ProgressingPrintingFor)
	}
	if !VanishedJobPrintedEvidence(ev) {
		t.Fatalf("canon chunk saboot nahi bana: %+v", ev)
	}
	// Usi pal offline flicker ho to saboot rukega — caller
	// VanishedFaultGrace mein fault saaf hone ka intezaar karke
	// fault="" se dobara jaanchega, tabhi done hoga.
	if VanishedJobPrintedEvidence(tr.Evidence(3, "printer is offline", t0.Add(50*time.Second))) {
		t.Fatal("offline flicker ke saath saboot ban gaya")
	}
}

// Offline flap damping: print ke aas-paas ka kuch-second
// offline flicker dashboard tak nahi jayega; idle disconnect
// foran Offline; sustained offline hold ke baad Offline hi.
func TestDampPrinterFlap(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 14, 19, 0, 0, time.UTC)
	busy := Printer{Name: "Canon G2010 series", Status: "busy", Printing: true, QueueCount: 1}
	offline := Printer{Name: "Canon G2010 series", Status: "offline",
		QueueCount: 1, QueueError: true, AlertMessage: "Printer offline"}

	st := &PrinterFlapState{}
	if p := DampPrinterFlap(st, busy, t0, true); p.Status != "busy" {
		t.Fatalf("busy: %+v", p)
	}
	// Sheet ke baad flicker: Busy hi rahega, alert/queueError saaf.
	p := DampPrinterFlap(st, offline, t0.Add(5*time.Second), true)
	if p.Status != "busy" || !p.Printing || p.QueueError || p.AlertMessage != "" {
		t.Fatalf("flap damp nahi hua: %+v", p)
	}
	// Flicker saaf: Ready wapas, ghadi reset.
	ready := Printer{Name: "Canon G2010 series", Status: "ready"}
	if p = DampPrinterFlap(st, ready, t0.Add(10*time.Second), false); p.Status != "ready" {
		t.Fatalf("ready wapas nahi: %+v", p)
	}
	// Aakhri sheet ke turant baad (current job khatm, par haal
	// ka Busy hai) offline flicker phir bhi damp hoga.
	p = DampPrinterFlap(st, offline, t0.Add(15*time.Second), false)
	if p.Status != "ready" && p.Status != "busy" {
		t.Fatalf("sheet-baad flicker damp nahi: %+v", p)
	}
	// Sustained offline hold paar: asal Offline hi jayega.
	p = DampPrinterFlap(st, offline, t0.Add(15*time.Second+PrinterFlapHold+time.Second), false)
	if p.Status != "offline" {
		t.Fatalf("sustained offline damp ho gaya: %+v", p)
	}

	// Idle printer disconnect: koi haal ka print nahi, foran
	// Offline — damping sach ko kabhi nahi rokegi.
	st2 := &PrinterFlapState{}
	DampPrinterFlap(st2, ready, t0, false)
	if p = DampPrinterFlap(st2, offline, t0.Add(5*time.Second), false); p.Status != "offline" {
		t.Fatalf("idle disconnect damp ho gaya: %+v", p)
	}
	// Paper jam kabhi damp nahi, print ke beech bhi nahi.
	st3 := &PrinterFlapState{}
	DampPrinterFlap(st3, busy, t0, true)
	jam := Printer{Name: "Canon G2010 series", Status: "paper_jam", AlertMessage: "Paper jam"}
	if p = DampPrinterFlap(st3, jam, t0.Add(5*time.Second), true); p.Status != "paper_jam" {
		t.Fatalf("paper jam damp ho gaya: %+v", p)
	}
}

func TestVanishedNotPrinted(t *testing.T) {
	cases := []struct {
		sawPrinting bool
		pages       int
		observed    time.Duration
		want        bool
	}{
		{false, 0, time.Second, true},       // khada job driver ne hataya
		{false, 0, 3 * time.Second, true},   // abhi bhi chhota pal
		{false, 0, 10 * time.Second, false}, // sheet nikal chuki ho sakti hai
		{true, 0, time.Second, false},       // PRINTING dikha tha
		{false, 1, time.Second, false},      // page chhapa hai
	}
	for _, c := range cases {
		if got := VanishedNotPrinted(c.sawPrinting, c.pages, c.observed); got != c.want {
			t.Errorf("VanishedNotPrinted(%v,%d,%v)=%v want %v",
				c.sawPrinting, c.pages, c.observed, got, c.want)
		}
	}
}
