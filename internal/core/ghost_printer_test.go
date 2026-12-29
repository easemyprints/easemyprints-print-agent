package core

import (
	"strings"
	"testing"
	"time"
)

// Ghost printer case (Basit, 2026-12-23): asal connected printer
// sirf ek hai (Ready), purana ghost driver Windows default hai,
// queue mein 1 error job hai. Test print/order ghost par ja kar
// har baar Error hota tha. Rule: ghost/offline/error/queue-atka
// printer kabhi na chuna jaye; Ready asal printer chuna jaye;
// queue saaf hone par ghost Ready-clean + default bankar bhi
// dusre safe printer se peeche rahe (fault yaad).

func ghostRaw() RawPrinter {
	return RawPrinter{Name: "Ghost Printer", DriverName: "Ghost Driver",
		PortName: "USB001", Colour: true, PaperNames: []string{"A4"},
		IsDefault: true, StatusBits: stError, QueueCount: 1,
		JobStatuses: []uint32{jobError}}
}

func realRaw() RawPrinter {
	return RawPrinter{Name: "Real Printer", DriverName: "Real Driver",
		PortName: "USB002", Colour: true, PaperNames: []string{"A4"}}
}

func TestGhostClassifyNeverReady(t *testing.T) {
	// Printer-level error bit + error job.
	p := Classify(ghostRaw())
	if p.Status != "error" || !p.QueueError || p.Port != "USB001" {
		t.Errorf("ghost classify: %+v, want error+QueueError+port", p)
	}
	// StatusBits 0 (Ready jaisa) par queue mein error job: phir
	// bhi Error, Ready kabhi nahi — yahi asal chhed tha.
	r := ghostRaw()
	r.StatusBits = 0
	if p = Classify(r); p.Status != "error" || !p.QueueError {
		t.Errorf("status0+error job: %+v, want error+QueueError", p)
	}
	// WORK_OFFLINE attribute: Offline.
	r = ghostRaw()
	r.StatusBits = 0
	r.Attributes = attrWorkOffline
	if p = Classify(r); p.Status != "offline" {
		t.Errorf("workOffline ghost: %+v, want offline", p)
	}
	// Asal printing chal rahi ho aur peeche error job ho: Busy
	// sach hai, lekin QueueError naye kaam ko rokta hai.
	r = realRaw()
	r.QueueCount = 2
	r.JobStatuses = []uint32{jobPrinting, jobError}
	if p = Classify(r); p.Status != "busy" || !p.QueueError {
		t.Errorf("busy+error peeche: %+v, want busy+QueueError", p)
	}
	s := PrintSettings{Paper: "A4", Colour: true, Copies: 1}
	if ChoosePrinter([]Printer{p}, s) != nil {
		t.Error("busy+QueueError akela order ke liye chuna gaya")
	}
}

func TestGhostSelectionChoosesRealReady(t *testing.T) {
	s := PrintSettings{Paper: "A4", Colour: true, Copies: 1}
	ghost := Classify(ghostRaw()) // default, error, queue 1
	real := Classify(realRaw())   // ready, queue khali
	list := []Printer{ghost, real}
	if p := ChooseReadyPrinter(list, s); p == nil || p.Name != "Real Printer" {
		t.Errorf("test print selection: %+v, want Real Printer", p)
	}
	if p := ChoosePrinter(list, s); p == nil || p.Name != "Real Printer" {
		t.Errorf("order selection: %+v, want Real Printer", p)
	}
	// Ghost akela ho to koi selection nahi (job ghost par nahi jayega).
	if ChooseReadyPrinter([]Printer{ghost}, s) != nil ||
		ChoosePrinter([]Printer{ghost}, s) != nil {
		t.Error("ghost akela chuna gaya")
	}
	// Queue saaf hone ke baad ghost Ready-clean + default hai par
	// Faulted hai: dusra safe printer phir bhi jeetega, dono
	// selection mein, enumeration order kuch bhi ho.
	cleanGhost := Classify(RawPrinter{Name: "Ghost Printer", Colour: true,
		PaperNames: []string{"A4"}, IsDefault: true})
	cleanGhost.Faulted = true
	for _, l := range [][]Printer{{cleanGhost, real}, {real, cleanGhost}} {
		if p := ChooseReadyPrinter(l, s); p == nil || p.Name != "Real Printer" {
			t.Errorf("faulted ghost test selection: %+v", p)
		}
		if p := ChoosePrinter(l, s); p == nil || p.Name != "Real Printer" {
			t.Errorf("faulted ghost order selection: %+v", p)
		}
	}
	// Faulted akela ready-clean ho to wahi chalega (akela mauqa;
	// safal print fault yaad mita dega).
	if p := ChooseReadyPrinter([]Printer{cleanGhost}, s); p == nil || p.Name != "Ghost Printer" {
		t.Errorf("faulted akela: %+v, want Ghost Printer", p)
	}
	// Hifazat: Ready+QueueError (queueCount 0 jaisi ajeeb haalat)
	// bhi kabhi nahi chuna jayega.
	weird := real
	weird.QueueError = true
	if ChooseReadyPrinter([]Printer{weird}, s) != nil ||
		ChoosePrinter([]Printer{weird}, s) != nil {
		t.Error("ready+QueueError chuna gaya")
	}
}

func scanNow(t *testing.T, a *Agent) []Printer {
	t.Helper()
	a.prnMu.Lock()
	a.prnFetchGen++
	gen := a.prnFetchGen
	a.prnMu.Unlock()
	done := make(chan struct{})
	a.fetchPrinters(gen, done)
	<-done
	return a.cachedPrinters()
}

func setRaw(plat *fakePlatform, raw []RawPrinter) {
	plat.mu.Lock()
	plat.rawPrinters = raw
	plat.mu.Unlock()
}

// Test print ghost (default, Error, 1 in queue) ko chhod kar asal
// Ready printer par jaye; queue saaf hone ke baad bhi fault yaad
// ghost ko peeche rakhe.
func TestTestPrintGhostVsRealAndFaultMemory(t *testing.T) {
	agent, plat := newTestPrintAgent(t, []RawPrinter{ghostRaw(), realRaw()})
	name, err := agent.TestPrint()
	if err != nil || name != "Real Printer" {
		t.Fatalf("test print ghost par gaya: name=%q err=%v submitted=%v", name, err, plat.submitted)
	}
	// Owner ne ghost ki queue saaf kar di: ab woh Ready-clean +
	// default dikhta hai. Fault yaad se woh peeche rahega aur
	// default preference bhi hati hogi (dusra safe printer hai).
	cleanGhost := ghostRaw()
	cleanGhost.StatusBits = 0
	cleanGhost.QueueCount = 0
	cleanGhost.JobStatuses = nil
	setRaw(plat, []RawPrinter{cleanGhost, realRaw()})
	list := scanNow(t, agent)
	for _, p := range list {
		if p.Name == "Ghost Printer" && (!p.Faulted || p.IsDefault || p.Status != "ready") {
			t.Errorf("saaf ghost cached: %+v, want ready+Faulted+default hata", p)
		}
	}
	// TestPrint taaza scan maangta hai; cache abhi taaza hai.
	name, err = agent.TestPrint()
	if err != nil || name != "Real Printer" {
		t.Fatalf("queue saaf ke baad test print: name=%q err=%v submitted=%v", name, err, plat.submitted)
	}
	if !agent.printerFaulted("Ghost Printer") {
		t.Error("ghost fault yaad mit gayi bina safal print ke")
	}
	// Fault yaad purani pad jaye to ghost phir aam printer hai.
	agent.prnMu.Lock()
	agent.prnFault["ghost printer"] = time.Now().Add(-printerFaultKeep - time.Hour)
	agent.prnMu.Unlock()
	if agent.printerFaulted("Ghost Printer") {
		t.Error("purani fault yaad ab bhi lagi hai")
	}
}

// Order server-assigned ghost par aaye to agent safe asal printer
// par reroute kare; safe alternative na ho to order fail ho,
// ghost par print kabhi na jaye.
func TestOrderReroutesFromGhostToReal(t *testing.T) {
	agent, _, plat, mock := newTestAgent(t)
	setRaw(plat, []RawPrinter{ghostRaw(), realRaw()})
	scanNow(t, agent)
	mock.job = mock.makeJob(nil, mock.doc(0, false, "Ghost Printer", nil))
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle: %v", err)
	}
	if plat.printCount() != 1 || plat.printed[0] != "Real Printer" {
		t.Fatalf("order ghost par gaya ya gaya hi nahi: printed=%v", plat.printed)
	}
	if mock.doneCalls != 1 || mock.failedCalls != 0 {
		t.Fatalf("done=%d failed=%d, want 1/0", mock.doneCalls, mock.failedCalls)
	}
}

func TestOrderGhostNoAlternativeFails(t *testing.T) {
	agent, _, plat, mock := newTestAgent(t)
	setRaw(plat, []RawPrinter{ghostRaw()})
	scanNow(t, agent)
	mock.job = mock.makeJob(nil, mock.doc(0, false, "Ghost Printer", nil))
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle: %v", err)
	}
	if plat.printCount() != 0 {
		t.Fatalf("ghost par print gaya: %v", plat.printed)
	}
	if mock.failedCalls != 1 || len(mock.failedReasons) == 0 ||
		!strings.Contains(mock.failedReasons[0], "Ghost Printer") {
		t.Fatalf("failed=%d reasons=%v", mock.failedCalls, mock.failedReasons)
	}
}

// Assigned printer sirf Faulted ho (queue saaf, Ready-clean) aur
// dusra safe printer ho to order safe par jaye.
func TestOrderReroutesFromFaultedCleanGhost(t *testing.T) {
	agent, _, plat, mock := newTestAgent(t)
	setRaw(plat, []RawPrinter{ghostRaw(), realRaw()})
	scanNow(t, agent) // fault yaad lag gayi
	cleanGhost := ghostRaw()
	cleanGhost.StatusBits = 0
	cleanGhost.QueueCount = 0
	cleanGhost.JobStatuses = nil
	setRaw(plat, []RawPrinter{cleanGhost, realRaw()})
	scanNow(t, agent)
	mock.job = mock.makeJob(nil, mock.doc(0, false, "Ghost Printer", nil))
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle: %v", err)
	}
	if plat.printCount() != 1 || plat.printed[0] != "Real Printer" {
		t.Fatalf("faulted ghost par order gaya: printed=%v", plat.printed)
	}
}
