package core

import (
	"log"
	"strings"
	"testing"
	"time"
)

// Basit, 2026-12-25 00:31: Canon G4080 laptop se delete kar diya,
// phir bhi dashboard par Offline + "Stuck job in its Windows
// queue" + 1 job dikh raha tha, jabki asal Canon G2010 Ready
// tha. Jad do hisse thi:
//  1. Queue mein atka job ho toh Windows delete kiye printer ko
//     enumeration mein PRINTER_STATUS_PENDING_DELETION bit ke
//     saath rakhta hai; agent use Offline bankar bhejta raha.
//  2. Printer enumeration se poori tarah gayab ho jaye toh bhi
//     agent use 24 ghante Offline tombstone bankar bhejta tha.
//
// Fix: pending-deletion printer list mein kabhi nahi (tombstone
// bhi nahi), aur gayab printer ka tombstone sirf 2 minute.
func TestDeletedPrinterVanishesFromList(t *testing.T) {
	now := time.Date(2026, 12, 25, 0, 31, 0, 0, time.UTC)
	ghost := RawPrinter{
		Name: "Canon G4080 series", Colour: true,
		PaperNames: []string{"A4"},
		StatusBits: stOffline, QueueCount: 1,
		JobStatuses: []uint32{jobError | jobOffline},
	}
	real := RawPrinter{
		Name: "Canon G2010 series", Colour: true,
		PaperNames: []string{"A4"}, IsDefault: true,
	}
	plat := &fakePlatform{rawPrinters: []RawPrinter{ghost, real}}
	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a := &Agent{
		Store: store,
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

	// Pehle dono dikhte hain: G4080 offline ghost, G2010 Ready.
	list := scan()
	if p := byName(list, "Canon G4080 series"); p == nil || p.Status != "offline" {
		t.Fatalf("pehli scan par G4080 offline nahi: %+v", list)
	}
	if p := byName(list, "Canon G2010 series"); p == nil || p.Status != "ready" {
		t.Fatalf("pehli scan par G2010 ready nahi: %+v", list)
	}

	// Owner ne G4080 delete kiya; atke job ki wajah se Windows
	// use pending-deletion bit ke saath enumeration mein rakhta
	// hai. Agli scan se woh list mein hona hi nahi chahiye —
	// Offline tombstone bankar bhi nahi.
	now = now.Add(5 * time.Second)
	deletedGhost := ghost
	deletedGhost.StatusBits = stOffline | stPendingDeletion
	setRaw([]RawPrinter{deletedGhost, real})
	list = scan()
	if p := byName(list, "Canon G4080 series"); p != nil {
		t.Fatalf("delete kiya G4080 list mein phir bhi hai: %+v", *p)
	}
	if p := byName(list, "Canon G2010 series"); p == nil || p.Status != "ready" {
		t.Fatalf("G2010 ready nahi raha: %+v", list)
	}
	// Wire par bhi sirf G2010 jayega (dashboard wahi dikhayega).
	if wire := a.printersWire(); len(wire) != 1 || wire[0].Name != "Canon G2010 series" {
		t.Fatalf("wire list mein delete kiya printer hai: %+v", wire)
	}
	// Order selection bhi delete kiye printer ko kabhi nahi legi.
	if p := ChooseReadyPrinter(list, PrintSettings{Paper: "A4", Colour: true, Copies: 1}); p == nil || p.Name != "Canon G2010 series" {
		t.Fatalf("selection G2010 par nahi: %+v", p)
	}

	// Queue saaf hote hi Windows use enumeration se bhi hata
	// deta hai: woh phir bhi wapas nahi aayega (tombstone nahi).
	now = now.Add(5 * time.Second)
	setRaw([]RawPrinter{real})
	if p := byName(scan(), "Canon G4080 series"); p != nil {
		t.Fatalf("enumeration se hatne ke baad G4080 tombstone bankar wapas aaya: %+v", *p)
	}

	// Wahi naam ka printer owner phir install kare toh taaza
	// Ready bankar wapas aayega.
	now = now.Add(5 * time.Second)
	setRaw([]RawPrinter{
		{Name: "Canon G4080 series", Colour: true, PaperNames: []string{"A4"}},
		real,
	})
	if p := byName(scan(), "Canon G4080 series"); p == nil || p.Status != "ready" {
		t.Fatalf("dobara install kiya G4080 ready nahi: %+v", p)
	}
}

// Queue khali ho toh delete karte hi printer enumeration se
// gayab ho jata hai, pending-deletion bit scan mein aata hi
// nahi. Tab woh kuch der Offline tombstone bankar jayega
// (disconnect se farq pata nahi chal sakta — owner ko khabar
// milni chahiye), lekin printerGoneKeep (2 minute) ke baad
// dashboard se gayab ho jayega, 24 ghante bhoot nahi rahega.
func TestVanishedPrinterTombstoneExpiresQuickly(t *testing.T) {
	if printerGoneKeep > 5*time.Minute {
		t.Fatalf("tombstone hadd bahut lambi hai: %v", printerGoneKeep)
	}
	now := time.Date(2026, 12, 25, 0, 31, 0, 0, time.UTC)
	real := RawPrinter{
		Name: "Canon G2010 series", Colour: true,
		PaperNames: []string{"A4"}, IsDefault: true,
	}
	other := RawPrinter{Name: "HP Mono", PaperNames: []string{"A4"}}
	plat := &fakePlatform{rawPrinters: []RawPrinter{real, other}}
	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a := &Agent{
		Store: store,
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
	// Printer gayab (delete ya disconnect): foran Offline
	// khabar jayegi, chup-chaap list se nahi hatega.
	now = now.Add(5 * time.Second)
	setRaw([]RawPrinter{other})
	if p := byName(scan(), "Canon G2010 series"); p == nil || p.Status != "offline" {
		t.Fatalf("gayab printer Offline nahi dikha: %+v", p)
	}
	// Hadd ke andar Offline hi rahega.
	now = now.Add(printerGoneKeep - time.Second)
	if p := byName(scan(), "Canon G2010 series"); p == nil || p.Status != "offline" {
		t.Fatalf("hadd ke andar tombstone gayab ho gaya: %+v", p)
	}
	// Hadd paar: jo printer computer par hai hi nahi woh
	// dashboard par nahi dikhega. Dusra printer waisa hi.
	now = now.Add(2 * time.Second)
	list := scan()
	if p := byName(list, "Canon G2010 series"); p != nil {
		t.Fatalf("hadd paar bhi tombstone zinda hai: %+v", *p)
	}
	if p := byName(list, "HP Mono"); p == nil || p.Status != "ready" {
		t.Fatalf("dusra printer ready nahi raha: %+v", list)
	}
	// Wapas jud jaye toh foran Ready.
	now = now.Add(5 * time.Second)
	setRaw([]RawPrinter{real, other})
	if p := byName(scan(), "Canon G2010 series"); p == nil || p.Status != "ready" {
		t.Fatalf("wapas juda printer ready nahi: %+v", p)
	}
}
