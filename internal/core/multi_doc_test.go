package core

import (
	"errors"
	"io"
	"log"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// Do-document order jaanch (Basit test 2026-12-23 13:01): order
// approve hua, sirf ek document ka print nikla, dusra nahi nikla,
// queue khali. Asal printer ek hai, purana ghost driver Windows
// default hai. Ye tests wohi raaste band karte hain jinse dusra
// document ghost par ja kar Error/cancel ho sakta tha, ya loop
// aadha chhod sakta tha.

func cleanGhostRaw() RawPrinter {
	r := ghostRaw()
	r.StatusBits = 0
	r.QueueCount = 0
	r.JobStatuses = nil
	return r
}

// Aam haalat: do document, dono ek hi cycle mein chhapein,
// progress [0 1], ek jobDone, koi fail nahi.
func TestTwoDocOrderBothPrintOneCycle(t *testing.T) {
	agent, _, plat, mock := newTestAgent(t)
	mock.job = mock.makeJob(nil,
		mock.doc(0, false, "Canon Test", nil),
		mock.doc(1, false, "Canon Test", nil))
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle: %v", err)
	}
	if plat.printCount() != 2 {
		t.Fatalf("printed=%d, want 2 (%v)", plat.printCount(), plat.printed)
	}
	if len(mock.progress) != 2 || mock.progress[0] != 0 || mock.progress[1] != 1 {
		t.Fatalf("progress=%v, want [0 1]", mock.progress)
	}
	if mock.doneCalls != 1 || mock.failedCalls != 0 {
		t.Fatalf("done=%d failed=%d, want 1/0", mock.doneCalls, mock.failedCalls)
	}
}

// Dusra document fail ho to loop rukta hai (jobFailed + cooldown)
// lekin order aadha nahi chhootta: cooldown ke baad resume par
// sirf dusra document chhapta hai, pehla dobara kabhi nahi.
func TestTwoDocSecondFailsThenResumeOnlySecond(t *testing.T) {
	agent, _, plat, mock := newTestAgent(t)
	prints := 0
	plat.onPrint = func() {
		prints++
		if prints == 1 {
			// Agla (dusra) document fail hoga; err PrintPDF
			// mein hook se pehle pakda jata hai, isliye ye
			// pehle document ko nahi lagta.
			plat.mu.Lock()
			plat.printErr = errors.New("printer error")
			plat.mu.Unlock()
		}
	}
	mock.job = mock.makeJob(nil,
		mock.doc(0, false, "Canon Test", nil),
		mock.doc(1, false, "Canon Test", nil))
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle1: %v", err)
	}
	if plat.printCount() != 2 || mock.failedCalls != 1 || mock.doneCalls != 0 {
		t.Fatalf("cycle1 printed=%d failed=%d done=%d, want 2/1/0",
			plat.printCount(), mock.failedCalls, mock.doneCalls)
	}
	if len(mock.progress) != 1 || mock.progress[0] != 0 {
		t.Fatalf("progress=%v, want [0]", mock.progress)
	}
	// Cooldown mein wahi job phir mile: release, print nahi.
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle cooldown: %v", err)
	}
	if plat.printCount() != 2 || mock.releaseCalls != 1 {
		t.Fatalf("cooldown printed=%d release=%d, want 2/1",
			plat.printCount(), mock.releaseCalls)
	}
	// Cooldown khatm, printer theek: sirf dusra document.
	agent.clearCooldown("order-1")
	plat.mu.Lock()
	plat.printErr = nil
	plat.mu.Unlock()
	plat.onPrint = nil
	mock.job = mock.makeJob([]int{0},
		mock.doc(0, true, "Canon Test", nil),
		mock.doc(1, false, "Canon Test", nil))
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle resume: %v", err)
	}
	if plat.printCount() != 3 {
		t.Fatalf("resume printed=%d, want 3 (pehla dobara nahi)", plat.printCount())
	}
	if mock.doneCalls != 1 {
		t.Fatalf("done=%d, want 1", mock.doneCalls)
	}
}

// Ghost fault yaad restart/install ke paar zinda rahe: pehle
// agent ne ghost ko error mein dekha, queue saaf ho gayi, agent
// restart hua (naya version install jaisa) — ghost phir bhi
// Faulted + default-preference hata hua rahe, aur do-doc order
// server se ghost par assign hokar bhi dono document asal
// printer par chhapein.
func TestFaultMemorySurvivesRestartTwoDocs(t *testing.T) {
	dir := t.TempDir()
	mock := &mockServer{}
	mock.srv = httptest.NewServer(mock.handler())
	t.Cleanup(mock.srv.Close)

	store1, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	plat1 := &fakePlatform{rawPrinters: []RawPrinter{ghostRaw(), realRaw()}}
	agent1 := NewAgent(store1, plat1, log.New(io.Discard, "", 0))
	agent1.printerRecheckWait = 10 * time.Millisecond
	agent1.API.Base = mock.srv.URL
	if err := agent1.Pair("abcd1234", "Counter PC"); err != nil {
		t.Fatalf("pair: %v", err)
	}
	scanNow(t, agent1) // ghost error dekha -> fault yaad + disk
	if _, err := os.Stat(filepath.Join(dir, "printer-faults.json")); err != nil {
		t.Fatalf("fault yaad disk par nahi gayi: %v", err)
	}

	// Restart: naya store + naya agent, ghost queue saaf,
	// Ready-clean + Windows default.
	store2, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	plat2 := &fakePlatform{token: "tok-1",
		rawPrinters: []RawPrinter{cleanGhostRaw(), realRaw()}}
	agent2 := NewAgent(store2, plat2, log.New(io.Discard, "", 0))
	agent2.printerRecheckWait = 10 * time.Millisecond
	agent2.API.Base = mock.srv.URL
	if !agent2.printerFaulted("Ghost Printer") {
		t.Fatal("restart ke baad ghost fault yaad mit gayi")
	}
	for _, p := range scanNow(t, agent2) {
		if p.Name == "Ghost Printer" && (!p.Faulted || p.IsDefault || p.Status != "ready") {
			t.Errorf("restart ke baad saaf ghost: %+v, want ready+Faulted+default hata", p)
		}
	}
	mock.job = mock.makeJob(nil,
		mock.doc(0, false, "Ghost Printer", nil),
		mock.doc(1, false, "Ghost Printer", nil))
	if _, err := agent2.cycle(); err != nil {
		t.Fatalf("cycle: %v", err)
	}
	if plat2.printCount() != 2 ||
		plat2.printed[0] != "Real Printer" || plat2.printed[1] != "Real Printer" {
		t.Fatalf("restart ke baad order ghost par gaya: printed=%v", plat2.printed)
	}
	if mock.doneCalls != 1 || mock.failedCalls != 0 {
		t.Fatalf("done=%d failed=%d, want 1/0", mock.doneCalls, mock.failedCalls)
	}
}

// Kharab fault-yaad file printing pause nahi karegi (sirf ghost
// hifazat kamzor hogi, order nahi rukega).
func TestCorruptFaultMemoryDoesNotPause(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "printer-faults.json"),
		[]byte("{kharab"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if store.ConfigLoadError != "" || store.Config().Paused {
		t.Fatalf("kharab fault file par pause: err=%q paused=%v",
			store.ConfigLoadError, store.Config().Paused)
	}
	if len(store.PrinterFaults()) != 0 {
		t.Fatalf("kharab fault file se yaad bani: %v", store.PrinterFaults())
	}
}

// Asal printer band (offline) karke phir on karna fault nahi
// hai: warna woh hamesha-ready ghost se peeche reh jayega.
// Ghost error wala faulted rahe, asal offline->ready ke baad
// saaf rahe aur wahi chuna jaye.
func TestOfflineRealPrinterNotFaulted(t *testing.T) {
	agent, plat := newTestPrintAgent(t, []RawPrinter{ghostRaw(), realRaw()})
	agent.printerRecheckWait = 10 * time.Millisecond
	scanNow(t, agent) // ghost error -> faulted

	offlineReal := realRaw()
	offlineReal.Attributes = attrWorkOffline
	setRaw(plat, []RawPrinter{cleanGhostRaw(), offlineReal})
	scanNow(t, agent) // asal offline, ghost saaf
	if agent.printerFaulted("Real Printer") {
		t.Fatal("offline asal printer faulted ban gaya")
	}
	setRaw(plat, []RawPrinter{cleanGhostRaw(), realRaw()})
	list := scanNow(t, agent) // asal wapas ready
	s := PrintSettings{Paper: "A4", Colour: true, Copies: 1}
	if p := ChoosePrinter(list, s); p == nil || p.Name != "Real Printer" {
		t.Fatalf("offline->ready asal ke bajaye chuna: %+v", p)
	}
	if name, err := agent.TestPrint(); err != nil || name != "Real Printer" {
		t.Fatalf("test print: name=%q err=%v", name, err)
	}
}

// Faulted ready-clean ghost, busy ya queue wale asal printer se
// bhi peeche rahe: pehla document chhap raha asal printer Busy
// dikhta hai, dusra document khali-queue ghost ko nahi milna
// chahiye.
func TestChoosePrinterFaultedGhostBehindBusyReal(t *testing.T) {
	s := PrintSettings{Paper: "A4", Colour: true, Copies: 1}
	ghost := Classify(cleanGhostRaw())
	ghost.Faulted = true

	busyReal := Classify(RawPrinter{Name: "Real Printer", Colour: true,
		PaperNames: []string{"A4"}, QueueCount: 1,
		JobStatuses: []uint32{jobPrinting}})
	if busyReal.Status != "busy" {
		t.Fatalf("busyReal classify: %+v", busyReal)
	}
	if p := ChoosePrinter([]Printer{ghost, busyReal}, s); p == nil || p.Name != "Real Printer" {
		t.Errorf("faulted ghost busy asal se aage: %+v", p)
	}
	queuedReal := Classify(RawPrinter{Name: "Real Printer", Colour: true,
		PaperNames: []string{"A4"}, QueueCount: 2})
	if p := ChoosePrinter([]Printer{ghost, queuedReal}, s); p == nil || p.Name != "Real Printer" {
		t.Errorf("faulted ghost queued asal se aage: %+v", p)
	}
	// Faulted akela ho to wahi chalega (akela mauqa).
	if p := ChoosePrinter([]Printer{ghost}, s); p == nil || p.Name != "Ghost Printer" {
		t.Errorf("faulted akela: %+v", p)
	}
}

// Pehla document chhapne ke baad asal printer ka status ek scan
// ke liye error flicker kare to dusra document ghost par
// reroute nahi hoga: recheck scan mein printer theek dikhte hi
// wahi chalega, aur flicker se laga fault nishan bhi mitega.
func TestTransientPrinterProblemSecondDocStaysOnReal(t *testing.T) {
	agent, _, plat, mock := newTestAgent(t)
	setRaw(plat, []RawPrinter{cleanGhostRaw(), realRaw()})
	scanNow(t, agent)

	errorReal := realRaw()
	errorReal.StatusBits = stError
	errorReal.QueueCount = 1
	errorReal.JobStatuses = []uint32{jobError}

	var once sync.Once
	plat.onPrint = func() {
		once.Do(func() {
			// Cache purana karo taaki dusre document ki
			// jaanch taaza scan kare, aur pehli taaza scan
			// mein asal printer error flicker dikhaye,
			// uske baad theek.
			agent.prnMu.Lock()
			agent.prnCacheAt = time.Now().Add(-time.Minute)
			agent.prnMu.Unlock()
			flickered := false
			plat.mu.Lock()
			plat.listHook = func(call int) {
				if !flickered {
					flickered = true
					setRaw(plat, []RawPrinter{cleanGhostRaw(), errorReal})
				} else {
					setRaw(plat, []RawPrinter{cleanGhostRaw(), realRaw()})
				}
			}
			plat.mu.Unlock()
		})
	}
	mock.job = mock.makeJob(nil,
		mock.doc(0, false, "Real Printer", nil),
		mock.doc(1, false, "Real Printer", nil))
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle: %v", err)
	}
	if plat.printCount() != 2 ||
		plat.printed[0] != "Real Printer" || plat.printed[1] != "Real Printer" {
		t.Fatalf("flicker par dusra document reroute hua: printed=%v", plat.printed)
	}
	if mock.doneCalls != 1 || mock.failedCalls != 0 {
		t.Fatalf("done=%d failed=%d, want 1/0", mock.doneCalls, mock.failedCalls)
	}
	if agent.printerFaulted("Real Printer") {
		t.Error("flicker se laga fault nishan recheck ke baad bhi raha")
	}
}

// Uncertain pehla document loop nahi rokega: dusra lazmi
// chhapega, jobDone nahi jayega, owner alert + hold lagega,
// aur hold ke baad sirf uncertain document retry hoga —
// chhapa dusra document dobara nahi. (Pehle: wahi document
// dobara = duplicate, dusra kabhi nahi = gayab.)
func TestUncertainFirstDocSecondStillPrintsThenResumeOnlyUncertain(t *testing.T) {
	agent, store, plat, mock := newTestAgent(t)
	plat.printErrs = []error{
		&PrintError{Msg: "the print job left the Windows print queue without proof that it printed",
			Uncertain: true, JobGone: true, PagesKnown: true},
		nil,
	}
	mock.job = mock.makeJob(nil,
		mock.doc(0, false, "Canon Test", nil),
		mock.doc(1, false, "Canon Test", nil))
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle1: %v", err)
	}
	if plat.printCount() != 2 {
		t.Fatalf("printed=%d, want 2 (uncertain ke baad dusra bhi)", plat.printCount())
	}
	if mock.doneCalls != 0 || mock.failedCalls != 1 {
		t.Fatalf("done=%d failed=%d, want 0/1 (alert+hold)", mock.doneCalls, mock.failedCalls)
	}
	if len(mock.progress) != 1 || mock.progress[0] != 1 {
		t.Fatalf("progress=%v, want [1]", mock.progress)
	}
	rec := store.Job("order-1")
	if rec == nil || rec.State != "uncertain" || rec.UncertainDoc != 0 ||
		len(rec.DocHashes) != 1 || rec.DocHashes[1] == "" {
		t.Fatalf("journal uncertain+hash: %+v", rec)
	}
	// Hold/cooldown mein claim: release, koi print nahi.
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle hold: %v", err)
	}
	if plat.printCount() != 2 || mock.releaseCalls != 1 {
		t.Fatalf("hold printed=%d release=%d, want 2/1", plat.printCount(), mock.releaseCalls)
	}
	// Hold khatm par khud retry nahi; owner Print again par
	// sirf uncertain document retry, dusra dobara nahi.
	agent.uncertainHold = 0
	agent.clearCooldown("order-1")
	mock.job = mock.makeJob([]int{1},
		mock.doc(0, false, "Canon Test", nil),
		mock.doc(1, true, "Canon Test", nil))
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle hold khatm: %v", err)
	}
	if plat.printCount() != 2 {
		t.Fatalf("hold ke baad khud print: printed=%d, want 2", plat.printCount())
	}
	agent.clearCooldown("order-1")
	job := mock.makeJob([]int{1},
		mock.doc(0, false, "Canon Test", nil),
		mock.doc(1, true, "Canon Test", nil))
	job["ownerRetryAt"] = time.Now().Add(time.Second).UTC().Format(time.RFC3339)
	mock.job = job
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle resume: %v", err)
	}
	if plat.printCount() != 3 {
		t.Fatalf("resume printed=%d, want 3 (sirf uncertain retry)", plat.printCount())
	}
	if mock.doneCalls != 1 {
		t.Fatalf("done=%d, want 1", mock.doneCalls)
	}
}

// Claim retry par documents ka order/index badal jaye tab bhi
// chhapa document dobara nahi chhapega aur dusra skip nahi
// hoga — pehchan file hash se hai, index se nahi.
func TestResumeReorderedDocsNoDuplicateNoSkip(t *testing.T) {
	agent, _, plat, mock := newTestAgent(t)
	docA := func(index int, printed bool) map[string]any {
		d := mock.doc(index, printed, "Canon Test", nil)
		d["downloadUrl"] = mock.srv.URL + "/fileA.pdf"
		d["fileSize"] = len(TestPagePDF("Document AAAAAAAAAAAAAAAAAAAA"))
		return d
	}
	docB := func(index int, printed bool) map[string]any {
		d := mock.doc(index, printed, "Canon Test", nil)
		d["downloadUrl"] = mock.srv.URL + "/fileB.pdf"
		d["fileSize"] = len(TestPagePDF("Document B"))
		return d
	}
	// Pehli koshish: A chhapa, B fail hua.
	plat.printErrs = []error{nil, errors.New("printer error")}
	mock.job = mock.makeJob(nil, docA(0, false), docB(1, false))
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle1: %v", err)
	}
	if plat.printCount() != 2 || mock.failedCalls != 1 {
		t.Fatalf("cycle1 printed=%d failed=%d, want 2/1", plat.printCount(), mock.failedCalls)
	}
	hashA := plat.printedHash[0]
	hashB := plat.printedHash[1]
	if hashA == "" || hashA == hashB {
		t.Fatalf("hash pehchan alag nahi: A=%q B=%q", hashA, hashB)
	}
	// Resume: order ulta hai, server docsDone [0] bolta hai
	// (index0 ab B hai). Index-bharosa B ko skip karke A
	// dobara chhapta; hash-pehchan B chhapti hai, A skip.
	agent.clearCooldown("order-1")
	mock.job = mock.makeJob([]int{0}, docB(0, true), docA(1, false))
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle resume: %v", err)
	}
	if plat.printCount() != 3 {
		t.Fatalf("resume printed=%d, want 3 (sirf B)", plat.printCount())
	}
	if plat.printedHash[2] != hashB {
		t.Fatalf("resume par galat document chhapa: hash=%q, want B %q (A duplicate hua?)",
			plat.printedHash[2], hashB)
	}
	if mock.doneCalls != 1 {
		t.Fatalf("done=%d, want 1", mock.doneCalls)
	}
}

// Gayab job ka saboot: saaf PRINTING ~1s+ aur bina fault
// gayab = chhap gaya (Canon pagesPrinted 0 wala case).
// Spooling akela, fault ke saath gayab, ya pakka partial
// count saboot nahi hai.
func TestVanishedJobPrintedEvidence(t *testing.T) {
	cases := []struct {
		name string
		got  bool
		want bool
	}{
		{"printed bit", VanishedJobPrinted(0, 1, 1, true, false, 0, ""), true},
		{"pages kul tak", VanishedJobPrinted(1, 1, 1, false, false, 0, ""), true},
		{"canon saaf printing gayab", VanishedJobPrinted(0, 1, 1, false, true, 3*time.Second, ""), true},
		{"printing bahut chhota", VanishedJobPrinted(0, 1, 1, false, true, 200*time.Millisecond, ""), false},
		{"spooling akela", VanishedJobPrinted(0, 1, 1, false, false, 5*time.Second, ""), false},
		{"fault ke saath gayab", VanishedJobPrinted(0, 1, 1, false, true, 3*time.Second, "printer is offline"), false},
		{"pakka partial", VanishedJobPrinted(1, 3, 3, false, true, 3*time.Second, ""), false},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("%s: got %v want %v", c.name, c.got, c.want)
		}
	}
}

// Queue mein pada purana same-name job hi stale hai; dusre
// order/document ka job kabhi nahi pakda jayega.
func TestStaleOwnJobsOnlySameName(t *testing.T) {
	jobs := []SpoolJob{
		{ID: 1, Document: "EaseMyPrints-order1-doc0.pdf"},
		{ID: 2, Document: "EaseMyPrints-order1-doc1.pdf"},
		{ID: 3, Document: `C:\Users\x\EaseMyPrints-order1-doc0.pdf`},
		{ID: 4, Document: "test-page.pdf"},
	}
	stale := StaleOwnJobs(jobs, "EaseMyPrints-order1-doc0.pdf")
	if len(stale) != 2 || stale[0].ID != 1 || stale[1].ID != 3 {
		t.Fatalf("stale=%+v, want job 1 aur 3", stale)
	}
	if got := StaleOwnJobs(jobs, ""); got != nil {
		t.Fatalf("khali naam par stale: %+v", got)
	}
}
