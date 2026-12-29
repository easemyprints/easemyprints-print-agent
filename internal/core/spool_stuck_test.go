package core

import (
	"log"
	"strings"
	"testing"
	"time"
)

// v1.3.6 (Basit 2026-12-26, Canon G2010): passport sheet chhap
// gayi par job queue mein PRINTING "1 of 0 pages" atka raha,
// printer hamesha Busy, haath se cancel karna pada. Saath mein
// photo driver ki saved Page Layout/scaling se ~1.26x stretch
// hokar 6th row dusri sheet par gayi. Ye tests dono fix ke
// core faisle band rakhte hain.

// Cumulative ghadi: Canon Error bit flicker kare, saaf PRINTING
// baar-baar aaye — pages static ghadi reset nahi hogi. Pehle
// har saaf transition 120s ghadi nayi kar deta tha aur atka
// job kabhi pakda hi nahi gaya.
func TestSpoolProgressClockCumulativeAcrossFlicker(t *testing.T) {
	t0 := time.Date(2026, 12, 26, 0, 30, 0, 0, time.UTC)
	clock := NewSpoolProgressClock(0)
	// Har 30s par haalat badalti hai: saaf -> Error -> saaf…
	statuses := []uint32{
		JobStatusPrinting,
		JobStatusPrinting | JobStatusError,
		JobStatusPrinting,
		JobStatusPrinting | JobStatusUserIntervention,
		JobStatusPrinting,
	}
	for i, st := range statuses {
		clock.Observe(st, 1, t0.Add(time.Duration(i)*30*time.Second))
	}
	if got := clock.PagesStaticFor(t0.Add(119 * time.Second)); got != 119*time.Second {
		t.Fatalf("pages static muddat %s, want 119s (flicker par reset hua)", got)
	}
	if clock.NoProgressDue(true, 1, t0.Add(119*time.Second)) {
		t.Fatal("119s par no-progress due — hadd 120s hai")
	}
	if !clock.NoProgressDue(true, 1, t0.Add(120*time.Second)) {
		t.Fatal("120s static PRINTING par action due nahi — atka job phir chipkega")
	}
	// PRINTING roop mein na ho to ye ghadi action nahi degi
	// (khade job ka 90s stuck timer alag hai).
	if clock.NoProgressDue(false, 1, t0.Add(10*time.Minute)) {
		t.Fatal("PRINTING na hote hue no-progress due")
	}
	// Pages badhna hi ekmatra reset hai.
	clock.Observe(JobStatusPrinting, 2, t0.Add(130*time.Second))
	if clock.NoProgressDue(true, 1, t0.Add(249*time.Second)) {
		t.Fatal("pages badhne ke baad bhi purani ghadi se due")
	}
	if !clock.NoProgressDue(true, 1, t0.Add(250*time.Second)) {
		t.Fatal("pages badhne ke 120s baad due nahi")
	}
	// Lamba chunk: hadd page-count ke saath badhti hai, asal
	// colour print beech mein cancel nahi hoga.
	if got := SpoolNoProgressLimit(5); got != 360*time.Second {
		t.Fatalf("5-page hadd %s, want 360s", got)
	}
	if got := SpoolNoProgressLimit(0); got != 120*time.Second {
		t.Fatalf("expected pata na ho to hadd %s, want 120s", got)
	}
}

// Spooling ke dauraan pagesPrinted jump ho jaye (kuch driver
// spool hote hi kul pages likh dete hain) to static ghadi
// PRINTING shuru hone se chalegi, spool jump se nahi — warna
// proof-clear asal print ke beech mein cancel kar sakta hai.
func TestSpoolProgressClockStartsAtPrinting(t *testing.T) {
	t0 := time.Date(2026, 12, 26, 0, 30, 0, 0, time.UTC)
	clock := NewSpoolProgressClock(0)
	clock.Observe(JobStatusSpooling, 1, t0)
	clock.Observe(JobStatusPrinting, 1, t0.Add(60*time.Second))
	if got := clock.PagesStaticFor(t0.Add(60 * time.Second)); got != 0 {
		t.Fatalf("PRINTING shuru hote hi static %s, want 0", got)
	}
	if got := clock.PagesStaticFor(t0.Add(75 * time.Second)); got != 15*time.Second {
		t.Fatalf("static %s, want 15s", got)
	}
}

// Naram-fault ghadi bhi cumulative hai: beech ka saaf pal use
// reset nahi karta, sirf pages badhna karta hai.
func TestSpoolProgressClockSoftFaultCumulative(t *testing.T) {
	t0 := time.Date(2026, 12, 26, 0, 30, 0, 0, time.UTC)
	clock := NewSpoolProgressClock(0)
	clock.Observe(JobStatusPrinting|JobStatusError, 0, t0)
	clock.Observe(JobStatusPrinting, 0, t0.Add(60*time.Second)) // flicker saaf
	clock.Observe(JobStatusPrinting|JobStatusError, 0, t0.Add(170*time.Second))
	if clock.SoftFaultDue(1, t0.Add(179*time.Second)) {
		t.Fatal("hadd (180s) se pehle soft-fault due")
	}
	if !clock.SoftFaultDue(1, t0.Add(180*time.Second)) {
		t.Fatal("flicker ke baad bhi cumulative ghadi se due nahi — atka job chipkega")
	}
	// Pages badha = asal progress, ghadi nayi.
	clock.Observe(JobStatusPrinting|JobStatusError, 1, t0.Add(180*time.Second))
	if clock.SoftFaultDue(1, t0.Add(300*time.Second)) {
		t.Fatal("pages badhne ke baad bhi purani soft-fault ghadi due hai")
	}
}

// In-queue proof-clear ka faisla: saboot pakka ho tabhi queue
// wala job saaf karke done; warna purana uncertain raasta.
func TestInQueueProofClear(t *testing.T) {
	cases := []struct {
		name        string
		maxPages    int
		expected    int
		printingFor time.Duration
		staticFor   time.Duration
		fault       string
		printing    bool
		want        bool
	}{
		{"passport atka 1/1, saboot poora", 1, 1, 45 * time.Second, 20 * time.Second, "", true, true},
		{"expected pata nahi", 1, 0, time.Minute, time.Minute, "", true, false},
		{"pages saboot adhoora", 0, 1, time.Minute, time.Minute, "", true, false},
		{"aadha chhapa", 2, 5, 5 * time.Minute, time.Minute, "", true, false},
		{"printing muddat kam", 1, 1, time.Second, 20 * time.Second, "", true, false},
		{"driver ne page-start par pages badhaya, sheet abhi chhap rahi hogi", 1, 1, 20 * time.Second, 20 * time.Second, "", true, false},
		{"pages abhi-abhi badha, static kam", 1, 1, time.Minute, 14 * time.Second, "", true, false},
		{"printer fault hai", 1, 1, time.Minute, time.Minute, "paper has finished", true, false},
		// v1.3.7: paper-out saboot poora hone par rok nahi
		// hai — aakhri sheet ke baad tray khali aam hai.
		{"paper-out par saboot poora", 1, 1, time.Minute, time.Minute, "paper_out", true, true},
		{"paper-out par saboot adhoora", 0, 1, time.Minute, time.Minute, "paper_out", true, false},
		{"job PRINTING roop mein nahi", 1, 1, time.Minute, time.Minute, "", false, false},
		{"multi-page saboot poora", 5, 5, 3 * time.Minute, 15 * time.Second, "", true, true},
		{"copies saboot poora", 4, 4, 2 * time.Minute, 30 * time.Second, "", true, true},
	}
	for _, c := range cases {
		if got := InQueueProofClear(c.maxPages, c.expected, c.printingFor,
			c.staticFor, c.fault, c.printing); got != c.want {
			t.Errorf("%s: InQueueProofClear = %v, want %v", c.name, got, c.want)
		}
	}
}

// Reaper sirf apne naam-pattern wale job ko haath lagata hai.
func TestIsOwnSpoolDocument(t *testing.T) {
	cases := []struct {
		doc  string
		want bool
	}{
		{"EaseMyPrints-abc123-doc0.pdf", true},
		{"EaseMyPrints-order-9-doc12.pdf", true},
		{`C:\Users\shop\EaseMyPrints-xyz-doc3.pdf`, true},
		{"test-page.pdf", false},
		{"EaseMyPrints-doc0.pdf", false},     // order hissa khali
		{"EaseMyPrints-abc-doc.pdf", false},  // index nahi
		{"EaseMyPrints-abc-docx.pdf", false}, // index ank nahi
		{"EaseMyPrints-abc.pdf", false},      // doc hissa nahi
		{"MyDocument.pdf", false},            // dusre ka job
		{"EaseMyPrints-abc-doc0.pdf.bak", false},
		{"", false},
	}
	for _, c := range cases {
		if got := IsOwnSpoolDocument(c.doc); got != c.want {
			t.Errorf("IsOwnSpoolDocument(%q) = %v, want %v", c.doc, got, c.want)
		}
	}
}

// Post-completion reaper ki eligibility: naam-pattern + printed
// saboot + umar hadd, teeno lazmi. Purana atka job update ke
// baad bhi saaf hoga; taaza asal print aur dusre ka job kabhi
// haath nahi lagega; saboot na ho to bhi nahi.
func TestReapableStuckJob(t *testing.T) {
	now := time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC)
	own := "EaseMyPrints-abc123-doc0.pdf"
	cases := []struct {
		name string
		job  SpoolJob
		want bool
	}{
		{"passport purana atka 1 of 0", SpoolJob{Status: JobStatusPrinting,
			PagesPrinted: 1, TotalPages: 0, Document: own,
			Submitted: now.Add(-time.Hour)}, true},
		{"taaza asal print", SpoolJob{Status: JobStatusPrinting,
			PagesPrinted: 1, TotalPages: 0, Document: own,
			Submitted: now.Add(-time.Minute)}, false},
		{"dusre ka purana job", SpoolJob{Status: JobStatusPrinting,
			PagesPrinted: 1, TotalPages: 1, Document: "Invoice.pdf",
			Submitted: now.Add(-time.Hour)}, false},
		{"saboot nahi, pages 0 (Canon aam haal)", SpoolJob{Status: JobStatusPrinting,
			PagesPrinted: 0, TotalPages: 0, Document: own,
			Submitted: now.Add(-time.Hour)}, false},
		{"PRINTED bit purana", SpoolJob{Status: 0x00000080,
			PagesPrinted: 0, TotalPages: 0, Document: own,
			Submitted: now.Add(-time.Hour)}, true},
		{"pages kul tak purana", SpoolJob{Status: JobStatusPrinting | JobStatusError,
			PagesPrinted: 5, TotalPages: 5, Document: own,
			Submitted: now.Add(-time.Hour)}, true},
		// v1.3.7: printed saboot ke saath paper-out purana
		// atka job reap hoga — Canon sheet ke baad paper-out
		// chipka deta hai, warna job hamesha queue mein rahega.
		{"paper-out saboot ke saath purana atka", SpoolJob{Status: JobStatusPrinting | JobStatusPaperOut,
			PagesPrinted: 1, TotalPages: 0, Document: own,
			Submitted: now.Add(-time.Hour)}, true},
		{"paper-out bina saboot", SpoolJob{Status: JobStatusPrinting | JobStatusPaperOut,
			PagesPrinted: 0, TotalPages: 0, Document: own,
			Submitted: now.Add(-time.Hour)}, false},
		{"paused job owner ka kaam hai", SpoolJob{Status: JobStatusPrinting | JobStatusPaused,
			PagesPrinted: 1, TotalPages: 0, Document: own,
			Submitted: now.Add(-time.Hour)}, false},
		{"submitted pata nahi", SpoolJob{Status: JobStatusPrinting,
			PagesPrinted: 1, TotalPages: 0, Document: own}, false},
		{"lamba chunk abhi hadd ke andar", SpoolJob{Status: JobStatusPrinting,
			PagesPrinted: 10, TotalPages: 10, Document: own,
			Submitted: now.Add(-5 * time.Minute)}, false},
		{"lamba chunk hadd paar atka", SpoolJob{Status: JobStatusPrinting,
			PagesPrinted: 10, TotalPages: 10, Document: own,
			Submitted: now.Add(-13 * time.Minute)}, true},
	}
	for _, c := range cases {
		if got := ReapableStuckJob(c.job, now); got != c.want {
			t.Errorf("%s: ReapableStuckJob = %v, want %v", c.name, got, c.want)
		}
	}
}

// Classify defense: saaf PRINTING job bhi umar-hadd paar kar
// jaye to Busy nahi, Error/QueueError. Taaza saaf PRINTING aur
// hadd ke andar ka lamba chunk Busy hi rahenge.
func TestClassifyCleanPrintingAgeCap(t *testing.T) {
	now := time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC)
	mk := func(job SpoolJob) Printer {
		return Classify(RawPrinter{
			Name: "Canon G2010 series", Colour: true,
			PaperNames: []string{"A4"}, QueueCount: 1,
			Jobs: []SpoolJob{job}, Now: now,
		})
	}
	// Passport case: saaf PRINTING, 1 of 0, ghanta purana.
	p := mk(SpoolJob{Status: jobPrinting, PagesPrinted: 1, TotalPages: 0,
		Document: "EaseMyPrints-abc-doc0.pdf", Submitted: now.Add(-time.Hour)})
	if p.Status != "error" || !p.QueueError || p.Printing || p.JobPrinting {
		t.Fatalf("purana saaf PRINTING: status=%s queueError=%v printing=%v jobPrinting=%v, want error/true/false/false",
			p.Status, p.QueueError, p.Printing, p.JobPrinting)
	}
	// Taaza saaf PRINTING asal print hai: Busy.
	p = mk(SpoolJob{Status: jobPrinting, PagesPrinted: 0, TotalPages: 1,
		Submitted: now.Add(-30 * time.Second)})
	if p.Status != "busy" || p.QueueError || !p.Printing {
		t.Fatalf("taaza saaf PRINTING: %+v, want busy", p)
	}
	// Lamba colour chunk hadd ke andar: Busy, Error nahi.
	p = mk(SpoolJob{Status: jobPrinting, PagesPrinted: 0, TotalPages: 10,
		Submitted: now.Add(-5 * time.Minute)})
	if p.Status != "busy" || p.QueueError {
		t.Fatalf("lamba chunk hadd ke andar: %+v, want busy", p)
	}
	// Wahi chunk hadd paar: atka hai, Error.
	p = mk(SpoolJob{Status: jobPrinting, PagesPrinted: 0, TotalPages: 10,
		Submitted: now.Add(-13 * time.Minute)})
	if p.Status != "error" || !p.QueueError {
		t.Fatalf("lamba chunk hadd paar: %+v, want error+queueError", p)
	}
	// Submitted pata na ho to taaza mana jayega (purana caller).
	p = mk(SpoolJob{Status: jobPrinting, TotalPages: 1})
	if p.Status != "busy" {
		t.Fatalf("submitted anjaan: %+v, want busy", p)
	}
}

// DEVMODE roop: scale hamesha 100, copies 1, orientation
// portrait (Sumatra auto-rotation), paper settings ke hisaab
// se; photo par custom width/length; duplex sirf proven
// auto-duplex par.
func TestDevModeForSettings(t *testing.T) {
	passport := DevModeForSettings(PrintSettings{
		Paper: "A4", Colour: true, Duplex: "single", Copies: 1,
		Pages: 1, Orientation: "portrait", ExactSize: true})
	// Standard A4: width/length 0 (driver form chune) —
	// v1.3.7, width/length dene se Canon landscape form
	// resolve karke sheet ghuma deta tha.
	if passport.Scale != 100 || passport.Copies != 1 ||
		passport.PaperSize != 9 || passport.PaperWidth != 0 ||
		passport.PaperLength != 0 || passport.Orientation != 1 ||
		!passport.Colour || passport.Duplex != 1 {
		t.Fatalf("passport DEVMODE galat: %+v", passport)
	}
	photo := DevModeForSettings(PrintSettings{
		Paper: "4x6", Colour: true, Duplex: "single", Copies: 3, ExactSize: true})
	if photo.PaperSize != 256 || photo.PaperWidth != 1020 ||
		photo.PaperLength != 1520 || photo.Copies != 1 || photo.Scale != 100 {
		t.Fatalf("photo DEVMODE galat: %+v", photo)
	}
	// Landscape document: DEVMODE portrait hi rahega, Sumatra
	// page ghuma kar fit karega (confirmed flow).
	land := DevModeForSettings(PrintSettings{
		Paper: "A4", Orientation: "landscape", Duplex: "single"})
	if land.Orientation != 1 {
		t.Fatalf("landscape DEVMODE orientation %d, want portrait 1", land.Orientation)
	}
	// Double sirf proven auto-duplex par; manual-duplex Canon
	// par simplex pakka.
	manual := DevModeForSettings(PrintSettings{
		Paper: "A4", Duplex: "double", AutoDuplex: false})
	if manual.Duplex != 1 {
		t.Fatalf("manual duplex DEVMODE %d, want simplex 1", manual.Duplex)
	}
	auto := DevModeForSettings(PrintSettings{
		Paper: "A4", Duplex: "double", AutoDuplex: true, Orientation: "landscape"})
	if auto.Duplex != 3 {
		t.Fatalf("auto duplex landscape DEVMODE %d, want short-edge 3", auto.Duplex)
	}
	bw := DevModeForSettings(PrintSettings{Paper: "A3", Colour: false})
	if bw.Colour || bw.PaperSize != 8 || bw.PaperWidth != 0 || bw.PaperLength != 0 {
		t.Fatalf("A3 bw DEVMODE galat: %+v", bw)
	}
}

// Heartbeat scan wala reaper: purana atka apna job cancel
// hoga, dusre ka aur taaza apna job nahi; apna print chal raha
// ho to us printer ko chhod dega; cancel fail ho to retry hadd
// ke faasle se hoga, har scan par nahi.
func TestAgentReaperOnScan(t *testing.T) {
	now := time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC)
	stuck := SpoolJob{ID: 7, Status: JobStatusPrinting, PagesPrinted: 1,
		TotalPages: 0, Document: "EaseMyPrints-abc123-doc0.pdf",
		Submitted: now.Add(-time.Hour)}
	other := SpoolJob{ID: 8, Status: JobStatusPrinting, PagesPrinted: 1,
		TotalPages: 1, Document: "Invoice.pdf", Submitted: now.Add(-time.Hour)}
	fresh := SpoolJob{ID: 9, Status: JobStatusPrinting, PagesPrinted: 1,
		TotalPages: 0, Document: "EaseMyPrints-def456-doc1.pdf",
		Submitted: now.Add(-time.Minute)}
	raw := []RawPrinter{{
		Name: "Canon G2010 series", Colour: true, IsDefault: true,
		PaperNames: []string{"A4"}, QueueCount: 3,
		Jobs: []SpoolJob{stuck, other, fresh},
	}, {
		// Delete kiya printer pending-deletion mein atka hai
		// sirf is job ki wajah se: reaper ise bhi saaf karega,
		// list mein ye printer phir bhi nahi aayega.
		Name: "Canon G4080 series", Colour: true,
		PaperNames: []string{"A4"}, QueueCount: 1,
		StatusBits: stPendingDeletion,
		Jobs: []SpoolJob{{ID: 10, Status: JobStatusPrinting, PagesPrinted: 1,
			TotalPages: 0, Document: "EaseMyPrints-ghi789-doc0.pdf",
			Submitted: now.Add(-2 * time.Hour)}},
	}}
	plat := &fakePlatform{rawPrinters: raw} // cancelResult false = cancel fail
	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a := &Agent{
		Store: store, Platform: plat,
		Log:     log.New(&strings.Builder{}, "", 0),
		now:     func() time.Time { return now },
		prnGone: map[string]time.Time{},
	}
	scan := func() {
		a.prnMu.Lock()
		a.prnFetchGen++
		gen := a.prnFetchGen
		a.prnMu.Unlock()
		done := make(chan struct{})
		a.fetchPrinters(gen, done)
		<-done
	}
	cancelCount := func() int {
		plat.mu.Lock()
		defer plat.mu.Unlock()
		return len(plat.cancelled)
	}

	scan()
	if cancelCount() != 2 {
		t.Fatalf("pehli scan par cancel koshish %d, want 2 (purana atka apna job + delete kiye printer wala)", cancelCount())
	}
	plat.mu.Lock()
	got := plat.cancelled[0]
	plat.mu.Unlock()
	if !strings.Contains(got, "|7|") {
		t.Fatalf("galat job cancel hua: %s", got)
	}
	// Turant dusri scan: retry faasla hadd hai, dobara nahi.
	scan()
	if cancelCount() != 2 {
		t.Fatalf("retry faasle ke andar dusri koshish ho gayi: %d", cancelCount())
	}
	// Faasla paar: cancel fail hua tha, retry hoga.
	now = now.Add(reapRetryInterval + time.Second)
	scan()
	if cancelCount() != 4 {
		t.Fatalf("faasle ke baad retry nahi hua: %d", cancelCount())
	}
	// Apna print usi printer par chal raha ho to reaper haath
	// nahi lagayega (monitor malik hai).
	now = now.Add(reapRetryInterval + time.Second)
	a.printingPrn = "Canon G2010 series"
	scan()
	if cancelCount() != 5 {
		// Sirf delete kiye printer wala retry hua; G2010 par
		// apna print chal raha hai, use chhoda gaya.
		t.Fatalf("apna print chalte hue reaper ne us printer ko cancel kiya: %d", cancelCount())
	}
	a.printingPrn = ""
	scan()
	if cancelCount() != 6 {
		t.Fatalf("print khatm hone ke baad reaper retry nahi: %d", cancelCount())
	}
}

// v1.3.7: print ke dauraan paper-out bit Busy ko nahi
// rokega (Canon sheet ke baad chipka deta hai); idle
// paper-out foran dikhega; purana atka paper-out job bhi
// Busy nahi banega.
func TestClassifyPaperOutWhilePrinting(t *testing.T) {
	now := time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC)
	// Taaza PRINTING|PaperOut job + printer paper-out bit: Busy.
	p := Classify(RawPrinter{
		Name: "Canon G2010 series", Colour: true,
		PaperNames: []string{"A4"}, QueueCount: 1,
		StatusBits: stPaperOut, Now: now,
		Jobs: []SpoolJob{{Status: jobPrinting | jobPaperOut,
			PagesPrinted: 1, TotalPages: 1,
			Submitted: now.Add(-40 * time.Second)}},
	})
	if p.Status != "busy" || !p.JobPrinting || p.PaperStatus == "out" {
		t.Fatalf("printing paper-out: %+v, want busy", p)
	}
	// Idle paper-out, koi job nahi: paper_out hi sach hai.
	p = Classify(RawPrinter{
		Name: "Canon G2010 series", Colour: true,
		PaperNames: []string{"A4"}, StatusBits: stPaperOut, Now: now,
	})
	if p.Status != "paper_out" || p.PaperStatus != "out" {
		t.Fatalf("idle paper-out: %+v, want paper_out", p)
	}
	// Purana atka PRINTING|PaperOut: Busy nahi.
	p = Classify(RawPrinter{
		Name: "Canon G2010 series", Colour: true,
		PaperNames: []string{"A4"}, QueueCount: 1,
		StatusBits: stPaperOut, Now: now,
		Jobs: []SpoolJob{{Status: jobPrinting | jobPaperOut,
			PagesPrinted: 1, TotalPages: 0,
			Submitted: now.Add(-time.Hour)}},
	})
	if p.Status == "busy" {
		t.Fatalf("purana atka paper-out busy ban gaya: %+v", p)
	}
}
