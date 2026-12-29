package core

import (
	"log"
	"strings"
	"testing"
	"time"
)

// Basit test 2026-12-23 14:35 (agent v1.2.6): har print
// nikalne ke baad Canon G2010 kuch second Offline dikhta tha,
// halanki v1.2.6 mein flap damping ka daava tha. Jad teen
// raaston se thi, teeno yahan band hain:
//  1. Lamba print: damping sirf aakhri Busy scan se ginni
//     jati thi; beech ke offline scan held-Busy bankar gaye
//     par ghadi taaza nahi hui, job khatm hote hi flap
//     Offline bankar leak ho gaya.
//  2. Chhota/test print: 5s scan ke beech page nikal gaya,
//     Busy kabhi scan mein aaya hi nahi, damping lagi hi nahi.
//  3. Print ke baad printer enumeration se hi kuch second
//     gayab: withGonePrinters damping se guzre bina seedha
//     Offline bhej deta tha.
// Saath mein sach wala rule bhi pakka: idle disconnect foran
// Offline, sustained offline hold ke baad pakka Offline,
// print khatm hone ke baad held haalat Ready (Busy sirf asal
// printing par).

func TestFlapLongPrintThenOfflineAfterJobEnds(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 14, 35, 0, 0, time.UTC)
	busy := Printer{Name: "Canon G2010 series", Status: "busy", Printing: true, QueueCount: 1}
	offline := Printer{Name: "Canon G2010 series", Status: "offline",
		QueueCount: 1, QueueError: true, AlertMessage: "Printer offline"}

	st := &PrinterFlapState{}
	if p := DampPrinterFlap(st, busy, t0, true); p.Status != "busy" {
		t.Fatalf("busy: %+v", p)
	}
	// Lamba print: beech mein Canon offline bit lagata hai,
	// held Busy jata hai; phir flicker saaf hokar Ready aata
	// hai par job abhi bhi is printer par hai (agla document
	// spool ho raha hai) — activity ghadi taaza rehti hai.
	if p := DampPrinterFlap(st, offline, t0.Add(20*time.Second), true); p.Status != "busy" || !p.Printing {
		t.Fatalf("print beech flap: %+v", p)
	}
	ready := Printer{Name: "Canon G2010 series", Status: "ready"}
	if p := DampPrinterFlap(st, ready, t0.Add(30*time.Second), true); p.Status != "ready" {
		t.Fatalf("job beech ready: %+v", p)
	}
	// Sheet nikli, job khatm (printingHere=false), flicker abhi
	// bhi hai: Ready rahega, Offline nahi — v1.2.6 mein yahi
	// pal leak hota tha (aakhri Busy scan 50s purana tha).
	offIdle := offline
	offIdle.QueueCount = 0
	offIdle.QueueError = false
	if p := DampPrinterFlap(st, offIdle, t0.Add(50*time.Second), false); p.Status != "ready" || p.Printing {
		t.Fatalf("sheet-baad flap leak: %+v", p)
	}
	// Flicker saaf: Ready wapas.
	if p := DampPrinterFlap(st, ready, t0.Add(60*time.Second), false); p.Status != "ready" {
		t.Fatalf("ready wapas nahi: %+v", p)
	}

	// Held-offline scan bhi activity ghadi taaza karta hai:
	// Busy sirf shuru mein dikha, flap job ke aakhir tak raha,
	// job khatm hone ke baad bhi wahi flicker damp rahega.
	st2 := &PrinterFlapState{}
	DampPrinterFlap(st2, busy, t0, true)
	if p := DampPrinterFlap(st2, offline, t0.Add(25*time.Second), true); p.Status != "busy" {
		t.Fatalf("held flap busy nahi: %+v", p)
	}
	if p := DampPrinterFlap(st2, offIdle, t0.Add(35*time.Second), false); p.Status != "ready" || p.Printing {
		t.Fatalf("job-baad held flap leak: %+v", p)
	}
}

func TestFlapShortPrintNeverSeenBusy(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 14, 35, 0, 0, time.UTC)
	ready := Printer{Name: "Canon G2010 series", Status: "ready"}
	offline := Printer{Name: "Canon G2010 series", Status: "offline",
		AlertMessage: "Printer offline"}

	// Test print: scan mein sirf Ready dikha, page scan ke
	// beech nikal gaya. Agent ki notePrintActivity hi saboot hai.
	st := &PrinterFlapState{}
	DampPrinterFlap(st, ready, t0, false)
	NotePrintActivity(st, t0.Add(2*time.Second))  // print shuru
	NotePrintActivity(st, t0.Add(12*time.Second)) // sheet nikli
	if p := DampPrinterFlap(st, offline, t0.Add(15*time.Second), false); p.Status != "ready" || p.Printing {
		t.Fatalf("test-print flap leak: %+v", p)
	}
	// Sustained offline hold paar: asal Offline pakka.
	if p := DampPrinterFlap(st, offline, t0.Add(15*time.Second+PrinterFlapHold), false); p.Status != "offline" {
		t.Fatalf("sustained offline damp ho gaya: %+v", p)
	}

	// Bina kisi print ke idle disconnect: foran Offline.
	st2 := &PrinterFlapState{}
	DampPrinterFlap(st2, ready, t0, false)
	if p := DampPrinterFlap(st2, offline, t0.Add(5*time.Second), false); p.Status != "offline" {
		t.Fatalf("idle disconnect damp ho gaya: %+v", p)
	}
	// Print bahut purana ho chuka ho to bhi disconnect sach hai.
	st3 := &PrinterFlapState{}
	DampPrinterFlap(st3, ready, t0, false)
	NotePrintActivity(st3, t0)
	if p := DampPrinterFlap(st3, offline, t0.Add(2*time.Minute), false); p.Status != "offline" {
		t.Fatalf("purane print par disconnect damp ho gaya: %+v", p)
	}
}

func TestFlapPrinterGoneFromEnumerationAfterPrint(t *testing.T) {
	now := time.Date(2026, 12, 23, 14, 35, 0, 0, time.UTC)
	plat := &fakePlatform{rawPrinters: []RawPrinter{
		{Name: "Canon G2010 series", Colour: true, PaperNames: []string{"A4"}, IsDefault: true},
		{Name: "HP Mono", Colour: false, PaperNames: []string{"A4"}},
	}}
	a := &Agent{
		Platform: plat, Log: log.New(&strings.Builder{}, "", 0),
		now: func() time.Time { return now }, prnGone: map[string]time.Time{},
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
	setRaw := func(raw []RawPrinter) {
		plat.mu.Lock()
		plat.rawPrinters = raw
		plat.mu.Unlock()
	}

	if p := byName(scan(), "Canon G2010 series"); p == nil || p.Status != "ready" {
		t.Fatalf("pehli scan ready nahi: %+v", p)
	}
	// Print gaya (agent ne darj kiya), phir Canon enumeration
	// se hi gayab: Offline nahi, Ready rahega.
	a.notePrintActivity("Canon G2010 series")
	now = now.Add(5 * time.Second)
	setRaw([]RawPrinter{{Name: "HP Mono", Colour: false, PaperNames: []string{"A4"}}})
	if p := byName(scan(), "Canon G2010 series"); p == nil || p.Status != "ready" {
		t.Fatalf("print-baad gayabgi Offline ban gayi: %+v", p)
	}
	// Gayabgi sustained ho (hold paar): asal Offline pakka,
	// disconnected wajah ke saath.
	now = now.Add(PrinterFlapHold + time.Second)
	p := byName(scan(), "Canon G2010 series")
	if p == nil || p.Status != "offline" || !strings.Contains(p.AlertMessage, "disconnected") {
		t.Fatalf("sustained gayabgi Offline nahi: %+v", p)
	}
	// Wapas jud gaya: foran Ready.
	now = now.Add(5 * time.Second)
	setRaw([]RawPrinter{
		{Name: "Canon G2010 series", Colour: true, PaperNames: []string{"A4"}, IsDefault: true},
		{Name: "HP Mono", Colour: false, PaperNames: []string{"A4"}},
	})
	if p := byName(scan(), "Canon G2010 series"); p == nil || p.Status != "ready" {
		t.Fatalf("wapas juda printer ready nahi: %+v", p)
	}
}

// Basit test 2026-12-23 14:50 (agent v1.2.7): damping ke baad
// bhi har print ke baad kuch second Offline. Bache hue raaste:
//  1. Hold ghadi print ke BEECH ke pehle offline scan se
//     chalti thi — Canon offline bit print hote hue lagata
//     hai, lambi sheet mein ghadi print khatm hone se pehle
//     khatm, sheet-baad tail bina damping Offline.
//  2. Naram Error-tail damp hi nahi hoti thi: Error dikhta
//     tha, OfflineSince saaf hota tha, aur error/offline
//     badalti tail recent-window khatm hote hi leak hoti thi.
//  3. Error scan ke baad enumeration se gayabgi damping
//     bypass karke seedha Offline bhejti thi.
//  4. Scan atke/fail ho to stale-cache Offline damping se
//     guzre bina jata tha.
// Saath mein sach wala rule: sustained tail hold ke baad
// pakka Offline/Error, idle disconnect foran Offline.

func TestFlapOfflineBitDuringLongPrintHoldStartsAfterPrint(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 14, 50, 0, 0, time.UTC)
	busy := Printer{Name: "Canon G2010 series", Status: "busy", Printing: true, JobPrinting: true, QueueCount: 1}
	// Print ke beech Canon offline bit + asal PRINTING job.
	offPrinting := Printer{Name: "Canon G2010 series", Status: "offline",
		JobPrinting: true, QueueCount: 1, AlertMessage: "Printer offline"}
	offTail := Printer{Name: "Canon G2010 series", Status: "offline",
		AlertMessage: "Printer offline"}

	st := &PrinterFlapState{}
	if p := DampPrinterFlap(st, busy, t0, true); p.Status != "busy" {
		t.Fatalf("busy: %+v", p)
	}
	// Lambi sheet: offline bit print ke beech 40s raha, job
	// asal mein chhap raha tha — Busy hi rahega, Offline
	// kabhi nahi (v1.2.7 mein hold pehle scan se khatm hokar
	// beech print mein hi Offline leak hota tha).
	for _, sec := range []int{5, 20, 40} {
		if p := DampPrinterFlap(st, offPrinting, t0.Add(time.Duration(sec)*time.Second), true); p.Status != "busy" || !p.Printing {
			t.Fatalf("print beech offline bit leak (%ds): %+v", sec, p)
		}
	}
	// Sheet nikli, job khatm, tail ab bhi offline: poora hold
	// yahan se milega — Ready, Offline nahi.
	if p := DampPrinterFlap(st, offTail, t0.Add(45*time.Second), false); p.Status != "ready" || p.Printing {
		t.Fatalf("sheet-baad tail leak: %+v", p)
	}
	if p := DampPrinterFlap(st, offTail, t0.Add(55*time.Second), false); p.Status != "ready" {
		t.Fatalf("tail hold ke beech leak: %+v", p)
	}
	// Tail sustained hold paar: asal Offline pakka.
	if p := DampPrinterFlap(st, offTail, t0.Add(45*time.Second+PrinterFlapHold), false); p.Status != "offline" {
		t.Fatalf("sustained tail damp ho gayi: %+v", p)
	}
	if p := DampPrinterFlap(st, offTail, t0.Add(70*time.Second), false); p.Status != "offline" {
		t.Fatalf("sustained offline wapas damp: %+v", p)
	}
}

func TestFlapSoftErrorTailAlternating(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 14, 50, 0, 0, time.UTC)
	ready := Printer{Name: "Canon G2010 series", Status: "ready"}
	softErr := Printer{Name: "Canon G2010 series", Status: "error",
		SoftError: true, AlertMessage: "Printer error"}
	offline := Printer{Name: "Canon G2010 series", Status: "offline",
		AlertMessage: "Printer offline"}

	st := &PrinterFlapState{}
	DampPrinterFlap(st, ready, t0, false)
	NotePrintActivity(st, t0) // sheet nikli
	// Tail der se shuru (sheet lag): pehle naram Error, phir
	// Offline, phir Error — recent-window (30s) beech mein
	// khatm ho jayega, par chal rahi tail hold poora karegi.
	if p := DampPrinterFlap(st, softErr, t0.Add(25*time.Second), false); p.Status != "ready" {
		t.Fatalf("naram error-tail leak: %+v", p)
	}
	if p := DampPrinterFlap(st, offline, t0.Add(30*time.Second), false); p.Status != "ready" {
		t.Fatalf("badalti tail offline leak: %+v", p)
	}
	if p := DampPrinterFlap(st, softErr, t0.Add(35*time.Second), false); p.Status != "ready" {
		t.Fatalf("recent-window khatm par tail leak: %+v", p)
	}
	// Hold paar (tail shuru +15s): sach bahar aayega.
	if p := DampPrinterFlap(st, offline, t0.Add(25*time.Second+PrinterFlapHold), false); p.Status != "offline" {
		t.Fatalf("sustained tail damp ho gayi: %+v", p)
	}

	// Sakht error (atki queue) print ke baad bhi foran dikhega.
	st2 := &PrinterFlapState{}
	DampPrinterFlap(st2, ready, t0, false)
	NotePrintActivity(st2, t0)
	hardErr := Printer{Name: "Canon G2010 series", Status: "error",
		QueueError: true, QueueCount: 1, AlertMessage: "Stuck job"}
	if p := DampPrinterFlap(st2, hardErr, t0.Add(5*time.Second), false); p.Status != "error" || !p.QueueError {
		t.Fatalf("sakht error damp ho gaya: %+v", p)
	}
	// Bina print ke naram error bhi foran sach hai.
	st3 := &PrinterFlapState{}
	DampPrinterFlap(st3, ready, t0, false)
	if p := DampPrinterFlap(st3, softErr, t0.Add(5*time.Second), false); p.Status != "error" {
		t.Fatalf("idle naram error damp ho gaya: %+v", p)
	}
}

func TestClassifySoftErrorAndJobPrintingEvidence(t *testing.T) {
	// Sirf printer-level Error bit, queue khali: naram tail.
	p := Classify(RawPrinter{Name: "Canon G2010 series", Colour: true,
		PaperNames: []string{"A4"}, StatusBits: stError})
	if p.Status != "error" || !p.SoftError || p.QueueError {
		t.Fatalf("naram error classify: %+v", p)
	}
	// Error bit + atka error job: sakht, naram nahi.
	p = Classify(RawPrinter{Name: "Canon G2010 series", Colour: true,
		PaperNames: []string{"A4"}, StatusBits: stError,
		QueueCount: 1, JobStatuses: []uint32{jobError}})
	if p.Status != "error" || p.SoftError || !p.QueueError {
		t.Fatalf("sakht error classify: %+v", p)
	}
	// Offline bit + asal PRINTING job: status offline, par
	// printing saboot zinda (damping isi se Busy rakhegi).
	p = Classify(RawPrinter{Name: "Canon G2010 series", Colour: true,
		PaperNames: []string{"A4"}, StatusBits: stOffline,
		QueueCount: 1, JobStatuses: []uint32{jobPrinting}})
	if p.Status != "offline" || !p.JobPrinting {
		t.Fatalf("offline+printing classify: %+v", p)
	}
	// Door open kabhi naram nahi.
	p = Classify(RawPrinter{Name: "Canon G2010 series", Colour: true,
		PaperNames: []string{"A4"}, StatusBits: stDoorOpen})
	if p.Status != "error" || p.SoftError {
		t.Fatalf("door error classify: %+v", p)
	}
}

func TestFlapGoneAfterErrorTailAndStaleScanAfterPrint(t *testing.T) {
	now := time.Date(2026, 12, 23, 14, 50, 0, 0, time.UTC)
	plat := &fakePlatform{rawPrinters: []RawPrinter{
		{Name: "Canon G2010 series", Colour: true, PaperNames: []string{"A4"}, IsDefault: true},
		{Name: "HP Mono", Colour: false, PaperNames: []string{"A4"}},
	}}
	a := &Agent{
		Platform: plat, Log: log.New(&strings.Builder{}, "", 0),
		now: func() time.Time { return now }, prnGone: map[string]time.Time{},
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
	setRaw := func(raw []RawPrinter) {
		plat.mu.Lock()
		plat.rawPrinters = raw
		plat.mu.Unlock()
	}
	canon := RawPrinter{Name: "Canon G2010 series", Colour: true, PaperNames: []string{"A4"}, IsDefault: true}
	hp := RawPrinter{Name: "HP Mono", Colour: false, PaperNames: []string{"A4"}}

	if p := byName(scan(), "Canon G2010 series"); p == nil || p.Status != "ready" {
		t.Fatalf("pehli scan ready nahi: %+v", p)
	}
	// Print gaya, phir error-tail scan, phir enumeration se
	// gayab: dono pal Ready rahega, Offline nahi (v1.2.7 mein
	// gayabgi pichli Error haalat par damping bypass karti thi).
	a.notePrintActivity("Canon G2010 series")
	now = now.Add(5 * time.Second)
	errCanon := canon
	errCanon.StatusBits = stError
	setRaw([]RawPrinter{errCanon, hp})
	if p := byName(scan(), "Canon G2010 series"); p == nil || p.Status != "ready" {
		t.Fatalf("error-tail scan leak: %+v", p)
	}
	now = now.Add(5 * time.Second)
	setRaw([]RawPrinter{hp})
	if p := byName(scan(), "Canon G2010 series"); p == nil || p.Status != "ready" {
		t.Fatalf("error-baad gayabgi Offline ban gayi: %+v", p)
	}
	// Gayabgi sustained hold paar: asal Offline pakka.
	now = now.Add(PrinterFlapHold + time.Second)
	if p := byName(scan(), "Canon G2010 series"); p == nil || p.Status != "offline" {
		t.Fatalf("sustained gayabgi Offline nahi: %+v", p)
	}

	// Stale scan print ke baad: scan atka ho to cached Ready
	// print activity ke window+hold tak Ready rahega, phir
	// Offline pakka. (Bina print ke stale Offline purana
	// test pakka karta hai.)
	now = now.Add(5 * time.Second)
	setRaw([]RawPrinter{canon, hp})
	if p := byName(scan(), "Canon G2010 series"); p == nil || p.Status != "ready" {
		t.Fatalf("wapas juda printer ready nahi: %+v", p)
	}
	a.notePrintActivity("Canon G2010 series")
	a.prnMu.Lock()
	a.prnSuccessAt = now.Add(-31 * time.Second) // scan atka hai
	a.prnMu.Unlock()
	if p := byName(a.cachedPrinters(), "Canon G2010 series"); p == nil || p.Status != "ready" {
		t.Fatalf("print-baad stale scan Offline ban gaya: %+v", p)
	}
	now = now.Add(printerFlapRecentPrint + PrinterFlapHold + time.Second)
	if p := byName(a.cachedPrinters(), "Canon G2010 series"); p == nil || p.Status != "offline" {
		t.Fatalf("lambe stale par Offline nahi: %+v", p)
	}
}

// Basit test 2026-12-23 15:09 (agent v1.2.8): har sheet print
// hone ke baad Canon G2010 kuch second dashboard par Offline,
// phir Ready. Bachi hui jad: apna print chal raha ho par queue
// se asal printing saboot na mile (job par OFFLINE bit /
// spooling / EnumJobs fail / job nikal chuka, sheet khatm ho
// rahi hai) to tail ghadi print ke BEECH se chal padti thi;
// sheet 15s se lambi ho to ghadi sheet nikalte hi khatm aur
// Offline leak. Saath mein paper-flicker scan print-yaad mita
// deta tha, phir offline tail bina damping ke jata tha.

func TestFlapOwnPrintWithoutJobPrintingEvidenceHoldAfterPrint(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 15, 9, 0, 0, time.UTC)
	ready := Printer{Name: "Canon G2010 series", Status: "ready"}
	// Print ke beech offline bit, queue mein apna job hai par
	// JobPrinting saboot nahi (job par OFFLINE bit / EnumJobs
	// fail wali shakl).
	offPrinting := Printer{Name: "Canon G2010 series", Status: "offline",
		QueueCount: 1, QueueError: true, AlertMessage: "Printer offline"}
	offTail := Printer{Name: "Canon G2010 series", Status: "offline",
		AlertMessage: "Printer offline"}

	st := &PrinterFlapState{}
	DampPrinterFlap(st, ready, t0, false)
	NotePrintActivity(st, t0) // apna print shuru
	// Lambi colour sheet: offline bit poore print mein raha,
	// hold se kahin zyada der — phir bhi Offline kabhi nahi,
	// Busy hi rahega (v1.2.8 mein 15s par leak hota tha).
	for _, sec := range []int{5, 15, 30, 45} {
		if p := DampPrinterFlap(st, offPrinting, t0.Add(time.Duration(sec)*time.Second), true); p.Status != "busy" || !p.Printing || p.QueueError {
			t.Fatalf("apne print ke beech offline leak (%ds): %+v", sec, p)
		}
	}
	// Sheet nikli, apna print khatm, tail ab bhi offline:
	// poora hold yahan se milega — Ready, Offline nahi.
	if p := DampPrinterFlap(st, offTail, t0.Add(50*time.Second), false); p.Status != "ready" || p.Printing {
		t.Fatalf("sheet-baad tail leak: %+v", p)
	}
	if p := DampPrinterFlap(st, offTail, t0.Add(60*time.Second), false); p.Status != "ready" {
		t.Fatalf("tail hold ke beech leak: %+v", p)
	}
	// Tail sustained hold paar: asal Offline pakka.
	if p := DampPrinterFlap(st, offTail, t0.Add(50*time.Second+PrinterFlapHold), false); p.Status != "offline" {
		t.Fatalf("sustained tail damp ho gayi: %+v", p)
	}

	// Queue khali dikhe (job nikal chuka, sheet khatm ho rahi
	// hai) aur pichli haalat Ready ho: held Ready, Busy nahi.
	st2 := &PrinterFlapState{}
	DampPrinterFlap(st2, ready, t0, false)
	NotePrintActivity(st2, t0)
	if p := DampPrinterFlap(st2, offTail, t0.Add(20*time.Second), true); p.Status != "ready" || p.Printing {
		t.Fatalf("spooling pal held haalat galat: %+v", p)
	}
	if p := DampPrinterFlap(st2, offTail, t0.Add(25*time.Second), false); p.Status != "ready" {
		t.Fatalf("print-baad tail leak: %+v", p)
	}
}

func TestFlapPaperFlickerThenOfflineTail(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 15, 9, 0, 0, time.UTC)
	ready := Printer{Name: "Canon G2010 series", Status: "ready"}
	paperOut := Printer{Name: "Canon G2010 series", Status: "paper_out",
		AlertMessage: "Paper finished"}
	offline := Printer{Name: "Canon G2010 series", Status: "offline",
		AlertMessage: "Printer offline"}

	st := &PrinterFlapState{}
	DampPrinterFlap(st, ready, t0, false)
	NotePrintActivity(st, t0) // sheet nikli
	// Paper fault khud kabhi damp nahi: foran sach.
	if p := DampPrinterFlap(st, paperOut, t0.Add(5*time.Second), false); p.Status != "paper_out" {
		t.Fatalf("paper fault damp ho gaya: %+v", p)
	}
	// Uske baad offline tail: print-yaad bachi hai, isliye
	// hold bhar damp — bina damping ke Offline nahi.
	if p := DampPrinterFlap(st, offline, t0.Add(10*time.Second), false); p.Status != "ready" {
		t.Fatalf("paper-flicker baad offline leak: %+v", p)
	}
	// Sustained offline hold paar: asal Offline pakka.
	if p := DampPrinterFlap(st, offline, t0.Add(10*time.Second+PrinterFlapHold), false); p.Status != "offline" {
		t.Fatalf("sustained offline damp ho gaya: %+v", p)
	}

	// Bina haal ke print ke paper fault ke baad offline:
	// foran Offline hi sach hai.
	st2 := &PrinterFlapState{}
	DampPrinterFlap(st2, ready, t0, false)
	DampPrinterFlap(st2, paperOut, t0.Add(5*time.Second), false)
	if p := DampPrinterFlap(st2, offline, t0.Add(10*time.Second), false); p.Status != "offline" {
		t.Fatalf("idle paper+offline damp ho gaya: %+v", p)
	}
}

func TestFlapGoneAfterPaperFlickerAndWaitShowsOffline(t *testing.T) {
	now := time.Date(2026, 12, 23, 15, 9, 0, 0, time.UTC)
	plat := &fakePlatform{rawPrinters: []RawPrinter{
		{Name: "Canon G2010 series", Colour: true, PaperNames: []string{"A4"}, IsDefault: true},
		{Name: "HP Mono", Colour: false, PaperNames: []string{"A4"}},
	}}
	a := &Agent{
		Platform: plat, Log: log.New(&strings.Builder{}, "", 0),
		now: func() time.Time { return now }, prnGone: map[string]time.Time{},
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
	setRaw := func(raw []RawPrinter) {
		plat.mu.Lock()
		plat.rawPrinters = raw
		plat.mu.Unlock()
	}
	canon := RawPrinter{Name: "Canon G2010 series", Colour: true, PaperNames: []string{"A4"}, IsDefault: true}
	hp := RawPrinter{Name: "HP Mono", Colour: false, PaperNames: []string{"A4"}}

	if p := byName(scan(), "Canon G2010 series"); p == nil || p.Status != "ready" {
		t.Fatalf("pehli scan ready nahi: %+v", p)
	}
	// Print gaya, paper-flicker scan, phir enumeration se
	// gayab: gayabgi damping se guzregi, seedha Offline nahi.
	a.notePrintActivity("Canon G2010 series")
	now = now.Add(5 * time.Second)
	paperCanon := canon
	paperCanon.StatusBits = stPaperOut
	setRaw([]RawPrinter{paperCanon, hp})
	if p := byName(scan(), "Canon G2010 series"); p == nil || p.Status != "paper_out" {
		t.Fatalf("paper fault scan sach nahi: %+v", p)
	}
	now = now.Add(5 * time.Second)
	setRaw([]RawPrinter{hp})
	if p := byName(scan(), "Canon G2010 series"); p == nil || p.Status != "ready" {
		t.Fatalf("paper-baad gayabgi Offline ban gayi: %+v", p)
	}
	// Gayabgi sustained hold paar: asal Offline pakka.
	now = now.Add(PrinterFlapHold + time.Second)
	if p := byName(scan(), "Canon G2010 series"); p == nil || p.Status != "offline" {
		t.Fatalf("sustained gayabgi Offline nahi: %+v", p)
	}

	// Order ke wait pal (currentPrn set, asal print nahi chal
	// raha) mein sustained offline hold ke baad Offline hi
	// dikhega — held Ready chipka nahi rahega.
	now = now.Add(5 * time.Second)
	setRaw([]RawPrinter{canon, hp})
	if p := byName(scan(), "Canon G2010 series"); p == nil || p.Status != "ready" {
		t.Fatalf("wapas juda printer ready nahi: %+v", p)
	}
	a.currentPrn = "Canon G2010 series" // wait/download pal
	a.notePrintActivity("Canon G2010 series")
	now = now.Add(5 * time.Second)
	offCanon := canon
	offCanon.Attributes = attrWorkOffline
	setRaw([]RawPrinter{offCanon, hp})
	if p := byName(scan(), "Canon G2010 series"); p == nil || p.Status != "ready" {
		t.Fatalf("wait pal tail hold nahi: %+v", p)
	}
	now = now.Add(PrinterFlapHold + time.Second)
	if p := byName(scan(), "Canon G2010 series"); p == nil || p.Status != "offline" {
		t.Fatalf("wait pal sustained offline held Ready reh gaya: %+v", p)
	}
	// Asal print chal raha ho (printingPrn) to wahi offline
	// bit held Busy rahega, hold paar hone par bhi.
	a.setPrintingPrinter("Canon G2010 series")
	offCanon.QueueCount = 1
	offCanon.JobStatuses = []uint32{jobPrinting | jobOffline}
	setRaw([]RawPrinter{offCanon, hp})
	now = now.Add(5 * time.Second)
	if p := byName(scan(), "Canon G2010 series"); p == nil || p.Status != "busy" || !p.Printing {
		t.Fatalf("asal print mein offline bit held Busy nahi: %+v", p)
	}
	a.setPrintingPrinter("")
}

// v1.2.9 stacking hisaab: undamped Offline ke saath tail-start
// ka stamp jata hai taaki server/dashboard hold upar na judein;
// idle disconnect ka stamp abhi ka scan hai (turant Offline).
func TestFlapOfflineSinceStampForStackingBudget(t *testing.T) {
	if PrinterFlapHold != 12*time.Second {
		t.Fatalf("PrinterFlapHold %v, chahiye 12s (kul 15-20s hadd)", PrinterFlapHold)
	}
	t0 := time.Date(2026, 12, 23, 15, 9, 0, 0, time.UTC)
	ready := Printer{Name: "Canon G2010 series", Status: "ready"}
	offline := Printer{Name: "Canon G2010 series", Status: "offline",
		AlertMessage: "Printer offline"}

	// Print ke baad sustained tail: hold ke andar stamp nahi
	// (Ready ja raha hai), hold paar Offline + stamp tail-start.
	st := &PrinterFlapState{}
	DampPrinterFlap(st, ready, t0, false)
	NotePrintActivity(st, t0)
	held := DampPrinterFlap(st, offline, t0.Add(5*time.Second), false)
	if held.Status != "ready" || held.OfflineSinceAt != "" {
		t.Fatalf("held haalat par stamp/status galat: %+v", held)
	}
	pakka := DampPrinterFlap(st, offline, t0.Add(5*time.Second+PrinterFlapHold), false)
	want := t0.Add(5 * time.Second).UTC().Format(time.RFC3339)
	if pakka.Status != "offline" || pakka.OfflineSinceAt != want {
		t.Fatalf("pakka offline stamp galat: %+v chahiye %s", pakka, want)
	}
	// Dobara report par bhi wahi purana stamp (ghadi reset nahi).
	again := DampPrinterFlap(st, offline, t0.Add(60*time.Second), false)
	if again.OfflineSinceAt != want {
		t.Fatalf("stamp reset ho gaya: %+v", again)
	}
	// Wapas Ready: stamp saaf.
	back := DampPrinterFlap(st, ready, t0.Add(65*time.Second), false)
	if back.Status != "ready" || back.OfflineSinceAt != "" {
		t.Fatalf("ready par stamp bacha: %+v", back)
	}

	// Idle disconnect (haal ka print nahi): foran Offline,
	// stamp pehle offline scan ka — server hold nahi lagega.
	st2 := &PrinterFlapState{}
	DampPrinterFlap(st2, ready, t0, false)
	idle := DampPrinterFlap(st2, offline, t0.Add(10*time.Minute), false)
	wantIdle := t0.Add(10 * time.Minute).UTC().Format(time.RFC3339)
	if idle.Status != "offline" || idle.OfflineSinceAt != wantIdle {
		t.Fatalf("idle disconnect damp/stamp galat: %+v chahiye %s", idle, wantIdle)
	}
}

// Basit 2026-12-24 22:59: colour print nikal raha tha, dashboard
// par Busy ke bajaye Offline/alert + "Printer problem — Stuck
// job" popup. Job par OFFLINE bit se Classify stuck error bolta
// tha aur woh sakht error samajh kar damp nahi hoti thi.
func TestFlapStuckErrorWhilePrintingIsBusy(t *testing.T) {
	t0 := time.Date(2026, 12, 24, 22, 59, 0, 0, time.UTC)
	stuck := Printer{Name: "Canon G2010 series", Status: "error",
		QueueCount: 1, QueueError: true,
		AlertMessage: "Stuck job in print queue — clear the queue in Windows printer settings"}
	st := &PrinterFlapState{}
	busy := Printer{Name: "Canon G2010 series", Status: "busy", Printing: true, QueueCount: 1}
	DampPrinterFlap(st, busy, t0, true)
	// Apna print chal raha hai: stuck error = Busy, flag saaf.
	if p := DampPrinterFlap(st, stuck, t0.Add(30*time.Second), true); p.Status != "busy" || !p.Printing || p.QueueError || p.AlertMessage != "" {
		t.Fatalf("print beech stuck error leak: %+v", p)
	}
	// JobPrinting saboot par bhi Busy.
	stuckJP := stuck
	stuckJP.JobPrinting = true
	if p := DampPrinterFlap(st, stuckJP, t0.Add(60*time.Second), false); p.Status != "busy" {
		t.Fatalf("jobPrinting stuck error leak: %+v", p)
	}
	// Idle ghost stuck queue: Error pakka, damp nahi.
	ghost := &PrinterFlapState{}
	if p := DampPrinterFlap(ghost, stuck, t0, false); p.Status != "error" || !p.QueueError {
		t.Fatalf("ghost stuck error chhupa: %+v", p)
	}
	// Queue ginati: printed/retained purane job nahi gine jayenge.
	raw := RawPrinter{Name: "Canon G2010 series", QueueCount: 3, Jobs: []SpoolJob{
		{Status: jobPrinting},
		{Status: jobPrinted | jobRetained},
		{Status: jobComplete},
	}}
	if p := Classify(raw); p.QueueCount != 1 {
		t.Fatalf("queue ginati galat: %+v", p)
	}
}
