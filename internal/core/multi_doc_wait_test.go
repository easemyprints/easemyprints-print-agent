package core

import (
	"strings"
	"sync"
	"testing"
	"time"
)

// Dusra document lazmi chhape (Basit test 2026-12-23 13:44 +
// 13:47): pehli sheet nikalte hi Canon offline ho jata hai,
// queue tail stuck dikhta hai, aur v1.2.3 mein agent dusra
// document submit kiye bina hi gate par order fail kar deta
// tha — dashboard par exact wording "has a stuck job in its
// queue — please open the Windows print queue ... cancel the
// stuck job" aati thi, queue khali milti thi. Ye tests woh
// raasta band karte hain: intezaar karo, transient par
// fail-alert mat do, Ready hote hi bacha document khud bhejo.

func offlineGhostRaw() RawPrinter {
	r := cleanGhostRaw()
	r.Attributes = attrWorkOffline
	return r
}

// Pehli sheet ke baad asal printer ka queue tail (apna hi
// PRINTING+Error job) kai scan tak stuck/error dikhaye, phir
// theek ho jaye: dusra document usi cycle mein wahi chhape,
// koi fail/release nahi. Purana code 2 scan ke baad fail
// kar deta tha.
func TestSecondDocWaitsThroughStuckTailThenPrints(t *testing.T) {
	agent, _, plat, mock := newTestAgent(t)
	agent.printerReadyWait = 5 * time.Second
	setRaw(plat, []RawPrinter{offlineGhostRaw(), realRaw()})
	scanNow(t, agent)

	errorReal := realRaw()
	errorReal.StatusBits = stError
	errorReal.QueueCount = 1
	errorReal.JobStatuses = []uint32{jobPrinting | jobError}

	var once sync.Once
	hookCalls := 0
	plat.onPrint = func() {
		once.Do(func() {
			agent.prnMu.Lock()
			agent.prnCacheAt = time.Now().Add(-time.Minute)
			agent.prnMu.Unlock()
			plat.mu.Lock()
			plat.listHook = func(call int) {
				hookCalls++
				if hookCalls <= 8 {
					setRaw(plat, []RawPrinter{offlineGhostRaw(), errorReal})
				} else {
					setRaw(plat, []RawPrinter{offlineGhostRaw(), realRaw()})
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
	if hookCalls < 9 {
		t.Fatalf("hookCalls=%d, want >=9 (2-scan recheck se aage intezaar hua hi nahi)", hookCalls)
	}
	if plat.printCount() != 2 ||
		plat.printed[0] != "Real Printer" || plat.printed[1] != "Real Printer" {
		t.Fatalf("dusra document nahi chhapa: printed=%v", plat.printed)
	}
	if mock.doneCalls != 1 || mock.failedCalls != 0 || mock.releaseCalls != 0 {
		t.Fatalf("done=%d failed=%d release=%d, want 1/0/0",
			mock.doneCalls, mock.failedCalls, mock.releaseCalls)
	}
	if len(mock.progress) != 2 || mock.progress[0] != 0 || mock.progress[1] != 1 {
		t.Fatalf("progress=%v, want [0 1]", mock.progress)
	}
}

// Printer hadd tak offline/stuck rahe to order ke beech mein
// fail-alert NAHI jayega aur owner ko queue cancel karne ko
// nahi kaha jayega: claim chhootega, aur printer Ready hote
// hi agla claim sirf bacha dusra document khud bhejega —
// pehla document dobara kabhi nahi.
func TestSecondDocTransientOfflineReleaseThenAutoResend(t *testing.T) {
	agent, _, plat, mock := newTestAgent(t)
	agent.printerReadyWait = 200 * time.Millisecond
	setRaw(plat, []RawPrinter{offlineGhostRaw(), realRaw()})
	scanNow(t, agent)

	errorReal := realRaw()
	errorReal.StatusBits = stError
	errorReal.QueueCount = 1
	errorReal.JobStatuses = []uint32{jobPrinting | jobError}

	var once sync.Once
	plat.onPrint = func() {
		once.Do(func() {
			setRaw(plat, []RawPrinter{offlineGhostRaw(), errorReal})
			agent.prnMu.Lock()
			agent.prnCacheAt = time.Now().Add(-time.Minute)
			agent.prnMu.Unlock()
		})
	}
	mock.job = mock.makeJob(nil,
		mock.doc(0, false, "Real Printer", nil),
		mock.doc(1, false, "Real Printer", nil))
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle1: %v", err)
	}
	if plat.printCount() != 1 {
		t.Fatalf("cycle1 printed=%d, want 1 (dusra abhi nahi)", plat.printCount())
	}
	if mock.failedCalls != 0 || mock.doneCalls != 0 || mock.releaseCalls != 1 {
		t.Fatalf("cycle1 failed=%d done=%d release=%d, want 0/0/1 (fail-alert nahi)",
			mock.failedCalls, mock.doneCalls, mock.releaseCalls)
	}
	if msg := agent.Snapshot().LastError; !strings.Contains(msg, "will print automatically") ||
		!strings.Contains(msg, "no need to cancel") {
		t.Fatalf("LastError mein khud-bhejne ki baat nahi: %q", msg)
	}

	// Printer wapas online/Ready: cooldown ke baad agla claim
	// sirf dusra document bhejega, pehla dobara nahi.
	setRaw(plat, []RawPrinter{offlineGhostRaw(), realRaw()})
	agent.prnMu.Lock()
	agent.prnCacheAt = time.Now().Add(-time.Minute)
	agent.prnMu.Unlock()
	agent.clearCooldown("order-1")
	plat.onPrint = nil
	mock.job = mock.makeJob([]int{0},
		mock.doc(0, true, "Real Printer", nil),
		mock.doc(1, false, "Real Printer", nil))
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle2: %v", err)
	}
	if plat.printCount() != 2 {
		t.Fatalf("cycle2 printed=%d, want 2 (sirf dusra, pehla duplicate nahi)", plat.printCount())
	}
	if !strings.HasSuffix(plat.printedFiles[1], "doc1.pdf") {
		t.Fatalf("resume par galat document chhapa: %v", plat.printedFiles)
	}
	if mock.doneCalls != 1 || mock.failedCalls != 0 {
		t.Fatalf("cycle2 done=%d failed=%d, want 1/0", mock.doneCalls, mock.failedCalls)
	}
}

// Paper khatm owner ke haath ka kaam hai: order ke beech mein
// bhi intezaar ke baad fail-alert lazmi jayega, chup-chaap
// release nahi hoga.
func TestSecondDocPaperOutStillAlerts(t *testing.T) {
	agent, _, plat, mock := newTestAgent(t)
	agent.printerReadyWait = 150 * time.Millisecond
	setRaw(plat, []RawPrinter{offlineGhostRaw(), realRaw()})
	scanNow(t, agent)

	paperOutReal := realRaw()
	paperOutReal.StatusBits = stPaperOut

	var once sync.Once
	plat.onPrint = func() {
		once.Do(func() {
			setRaw(plat, []RawPrinter{offlineGhostRaw(), paperOutReal})
			agent.prnMu.Lock()
			agent.prnCacheAt = time.Now().Add(-time.Minute)
			agent.prnMu.Unlock()
		})
	}
	mock.job = mock.makeJob(nil,
		mock.doc(0, false, "Real Printer", nil),
		mock.doc(1, false, "Real Printer", nil))
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle: %v", err)
	}
	if plat.printCount() != 1 || mock.failedCalls != 1 || mock.releaseCalls != 0 {
		t.Fatalf("printed=%d failed=%d release=%d, want 1/1/0",
			plat.printCount(), mock.failedCalls, mock.releaseCalls)
	}
	if len(mock.failedReasons) != 1 || !strings.Contains(mock.failedReasons[0], "Paper has finished") {
		t.Fatalf("failedReasons=%v, want paper wali wajah", mock.failedReasons)
	}
}

// Saabit-shuda asal printer stuck-tail mein ho aur dusra
// ummeedwar sirf faulted ghost (Ready-clean) ho to dusra
// document ghost par reroute nahi hoga: asal ke theek hone
// ka intezaar hoga aur wahi chhapega.
func TestSecondDocFaultedGhostNotChosenWhileRealWaits(t *testing.T) {
	agent, _, plat, mock := newTestAgent(t)
	agent.printerReadyWait = 5 * time.Second
	setRaw(plat, []RawPrinter{ghostRaw(), realRaw()})
	scanNow(t, agent) // ghost error -> fault yaad
	setRaw(plat, []RawPrinter{cleanGhostRaw(), realRaw()})
	scanNow(t, agent) // ghost queue saaf, Ready-clean + faulted
	if !agent.printerFaulted("Ghost Printer") {
		t.Fatal("ghost fault yaad nahi bani")
	}

	errorReal := realRaw()
	errorReal.StatusBits = stError
	errorReal.QueueCount = 1
	errorReal.JobStatuses = []uint32{jobPrinting | jobError}

	var once sync.Once
	hookCalls := 0
	plat.onPrint = func() {
		once.Do(func() {
			agent.prnMu.Lock()
			agent.prnCacheAt = time.Now().Add(-time.Minute)
			agent.prnMu.Unlock()
			plat.mu.Lock()
			plat.listHook = func(call int) {
				hookCalls++
				if hookCalls <= 6 {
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
		t.Fatalf("dusra document ghost par gaya ya nahi chhapa: printed=%v", plat.printed)
	}
	if mock.doneCalls != 1 || mock.failedCalls != 0 {
		t.Fatalf("done=%d failed=%d, want 1/0", mock.doneCalls, mock.failedCalls)
	}
}

// Dusra job queue se gayab ho jaye par print shuru hi nahi
// hua tha (NotPrinted): failed maan kar chhodna nahi, printer
// Ready par wahi document khud dobara jayega, pehla dobara
// nahi.
func TestVanishedSecondDocNotPrintedResent(t *testing.T) {
	agent, _, plat, mock := newTestAgent(t)
	plat.printErrs = []error{
		nil,
		&PrintError{Msg: "the print job left the Windows print queue without proof that it printed (printer is offline)",
			Uncertain: true, NotPrinted: true, PagesKnown: true},
		nil,
	}
	mock.job = mock.makeJob(nil,
		mock.doc(0, false, "Canon Test", nil),
		mock.doc(1, false, "Canon Test", nil))
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle: %v", err)
	}
	if plat.printCount() != 3 {
		t.Fatalf("attempts=%d, want 3 (doc0, doc1 gayab, doc1 dobara)", plat.printCount())
	}
	if plat.printedFiles[1] != plat.printedFiles[2] ||
		!strings.HasSuffix(plat.printedFiles[2], "doc1.pdf") {
		t.Fatalf("dobara galat document gaya: %v", plat.printedFiles)
	}
	if mock.doneCalls != 1 || mock.failedCalls != 0 {
		t.Fatalf("done=%d failed=%d, want 1/0", mock.doneCalls, mock.failedCalls)
	}
	if len(mock.progress) != 2 || mock.progress[0] != 0 || mock.progress[1] != 1 {
		t.Fatalf("progress=%v, want [0 1]", mock.progress)
	}
}

// Submit-stage fail (RetrySafe, kuch print nahi hua) hadd
// tak dobara jayega, phir fail hoga — bina hadd loop nahi.
func TestRetrySafeSubmitBounded(t *testing.T) {
	agent, _, plat, mock := newTestAgent(t)
	submitErr := &PrintError{Msg: "print failed: printer error", PagesKnown: true, RetrySafe: true}
	plat.printErrs = []error{submitErr, submitErr, submitErr, submitErr}
	mock.job = mock.makeJob(nil, mock.doc(0, false, "Canon Test", nil))
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle: %v", err)
	}
	if plat.printCount() != 3 || mock.failedCalls != 1 || mock.doneCalls != 0 {
		t.Fatalf("attempts=%d failed=%d done=%d, want 3/1/0",
			plat.printCount(), mock.failedCalls, mock.doneCalls)
	}
}

// Uncertain document (sheet nikal chuki ho sakti hai) turant
// dobara kabhi nahi jayega — duplicate ka khatra hai. Woh
// hold/alert raaste par hi rahega.
func TestUncertainSecondDocNotRetriedImmediately(t *testing.T) {
	agent, _, plat, mock := newTestAgent(t)
	plat.printErrs = []error{
		nil,
		&PrintError{Msg: "the print job left the Windows print queue without proof that it printed",
			Uncertain: true, JobGone: true, PagesKnown: true},
		nil,
	}
	mock.job = mock.makeJob(nil,
		mock.doc(0, false, "Canon Test", nil),
		mock.doc(1, false, "Canon Test", nil))
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle: %v", err)
	}
	if plat.printCount() != 2 || mock.failedCalls != 1 || mock.doneCalls != 0 {
		t.Fatalf("attempts=%d failed=%d done=%d, want 2/1/0 (uncertain dobara nahi)",
			plat.printCount(), mock.failedCalls, mock.doneCalls)
	}
}

// Wait ke beech owner pause kar de to intezaar turant rukega,
// claim chhootega, fail-alert nahi jayega.
func TestWaitInterruptedByPause(t *testing.T) {
	agent, _, plat, mock := newTestAgent(t)
	agent.printerReadyWait = 5 * time.Second
	setRaw(plat, []RawPrinter{offlineGhostRaw(), realRaw()})
	scanNow(t, agent)

	errorReal := realRaw()
	errorReal.StatusBits = stError
	errorReal.QueueCount = 1
	errorReal.JobStatuses = []uint32{jobPrinting | jobError}

	var once sync.Once
	hookCalls := 0
	plat.onPrint = func() {
		once.Do(func() {
			agent.prnMu.Lock()
			agent.prnCacheAt = time.Now().Add(-time.Minute)
			agent.prnMu.Unlock()
			plat.mu.Lock()
			plat.listHook = func(call int) {
				hookCalls++
				setRaw(plat, []RawPrinter{offlineGhostRaw(), errorReal})
				if hookCalls >= 4 {
					agent.SetPaused(true)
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
	if plat.printCount() != 1 || mock.failedCalls != 0 || mock.releaseCalls != 1 {
		t.Fatalf("printed=%d failed=%d release=%d, want 1/0/1",
			plat.printCount(), mock.failedCalls, mock.releaseCalls)
	}
}

// Queue-ahead aur soft-fault hadd ki seedhi jaanch.
func TestQueueAheadProgressingAndSoftFaultLimit(t *testing.T) {
	jobs := []SpoolJob{
		{ID: 1, Status: JobStatusPrinting | JobStatusError},
		{ID: 2, Status: 0},
	}
	if !QueueAheadProgressing(jobs, 2) {
		t.Error("aage wala printing+error job progressing nahi mana")
	}
	if QueueAheadProgressing(jobs, 1) {
		t.Error("apna hi job aage wala mana gaya")
	}
	stuck := []SpoolJob{{ID: 1, Status: JobStatusError}, {ID: 2, Status: 0}}
	if QueueAheadProgressing(stuck, 2) {
		t.Error("sirf error wala aage ka job progressing mana gaya")
	}
	if got := SpoolSoftFaultLimit(1); got != 3*time.Minute {
		t.Errorf("1 page hadd=%v, want 3m", got)
	}
	if got := SpoolSoftFaultLimit(5); got != 7*time.Minute {
		t.Errorf("5 page hadd=%v, want 7m", got)
	}
	if got := SpoolSoftFaultLimit(0); got != 3*time.Minute {
		t.Errorf("0 page hadd=%v, want 3m", got)
	}
	for _, kind := range []string{"offline", "stuck", "error", "missing"} {
		if !transientPrinterKind(kind) {
			t.Errorf("kind %q transient nahi mana", kind)
		}
	}
	for _, kind := range []string{"paper_out", "paper_jam", "paused", ""} {
		if transientPrinterKind(kind) {
			t.Errorf("kind %q transient mana gaya", kind)
		}
	}
}

// Dusra document submit hone ke BAAD printer offline gaya aur
// fault grace par agent ne apna job queue se cancel kiya
// (NotPrinted, Uncertain=false — platform failWithCancel):
// 90s wait submit se pehle gate par tha, is raaste par woh
// kabhi chalta hi nahi tha aur order fail hokar sheet gayab
// ho jati thi (2026-12-23 13:59). Ab printer Ready hote hi
// wahi dusra document khud dobara jayega, pehla dobara nahi,
// fail-alert nahi.
func TestSecondDocFaultCancelNotPrintedResent(t *testing.T) {
	agent, _, plat, mock := newTestAgent(t)
	plat.printErrs = []error{
		nil,
		&PrintError{Msg: "printer went offline — please switch it on and check its cable/Wi-Fi",
			PagesKnown: true, NotPrinted: true},
		nil,
	}
	mock.job = mock.makeJob(nil,
		mock.doc(0, false, "Canon Test", nil),
		mock.doc(1, false, "Canon Test", nil))
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle: %v", err)
	}
	if plat.printCount() != 3 {
		t.Fatalf("attempts=%d, want 3 (doc0, doc1 offline-cancel, doc1 dobara)", plat.printCount())
	}
	if plat.printedFiles[1] != plat.printedFiles[2] ||
		!strings.HasSuffix(plat.printedFiles[2], "doc1.pdf") {
		t.Fatalf("dobara galat document gaya: %v", plat.printedFiles)
	}
	if mock.doneCalls != 1 || mock.failedCalls != 0 || mock.releaseCalls != 0 {
		t.Fatalf("done=%d failed=%d release=%d, want 1/0/0",
			mock.doneCalls, mock.failedCalls, mock.releaseCalls)
	}
	if len(mock.progress) != 2 || mock.progress[0] != 0 || mock.progress[1] != 1 {
		t.Fatalf("progress=%v, want [0 1]", mock.progress)
	}
}

// Pehli sheet nikli par saboot na milne se pehla document
// uncertain raha (done khali): dusra document gate par
// printer offline/stuck dikhne par turant fail NAHI hoga —
// order ke beech wala wait chalega, printer theek hote hi
// dusra chhapega, phir uncertain ka alert/hold jayega.
func TestUncertainFirstDocSecondDocWaitsThenPrints(t *testing.T) {
	agent, _, plat, mock := newTestAgent(t)
	agent.printerReadyWait = 5 * time.Second
	setRaw(plat, []RawPrinter{offlineGhostRaw(), realRaw()})
	scanNow(t, agent)
	plat.printErrs = []error{
		&PrintError{Msg: "the print job left the Windows print queue without proof that it printed",
			Uncertain: true, JobGone: true, PagesKnown: true},
		nil,
	}

	errorReal := realRaw()
	errorReal.StatusBits = stError
	errorReal.QueueCount = 1
	errorReal.JobStatuses = []uint32{jobPrinting | jobError}

	var once sync.Once
	hookCalls := 0
	plat.onPrint = func() {
		once.Do(func() {
			agent.prnMu.Lock()
			agent.prnCacheAt = time.Now().Add(-time.Minute)
			agent.prnMu.Unlock()
			plat.mu.Lock()
			plat.listHook = func(call int) {
				hookCalls++
				if hookCalls <= 8 {
					setRaw(plat, []RawPrinter{offlineGhostRaw(), errorReal})
				} else {
					setRaw(plat, []RawPrinter{offlineGhostRaw(), realRaw()})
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
		t.Fatalf("dusra document nahi chhapa: printed=%v", plat.printed)
	}
	// Uncertain pehle document ka alert/hold lazmi, done nahi.
	if mock.failedCalls != 1 || mock.doneCalls != 0 {
		t.Fatalf("failed=%d done=%d, want 1/0 (uncertain alert, dusra chhap chuka)",
			mock.failedCalls, mock.doneCalls)
	}
	if len(mock.progress) != 1 || mock.progress[0] != 1 {
		t.Fatalf("progress=%v, want [1] (sirf dusra confirm)", mock.progress)
	}
}
