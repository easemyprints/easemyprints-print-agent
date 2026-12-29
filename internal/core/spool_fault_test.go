package core

import (
	"testing"
	"time"
)

// Canon print hote hue bhi Error/UserIntervention bit lagata
// hai: woh job progressing hai, agent use atka maan kar apna
// chhapta document cancel na kare (dusra document gayab,
// Basit test 2026-12-23). Sakht fault (paused/offline/paper
// out) asal rukaav hai.
func TestSpoolJobProgressingSoftFault(t *testing.T) {
	cases := []struct {
		name   string
		status uint32
		want   bool
	}{
		{"printing saaf", JobStatusPrinting, true},
		{"printing + error (Canon)", JobStatusPrinting | JobStatusError, true},
		{"printing + intervention", JobStatusPrinting | JobStatusUserIntervention, true},
		{"printing + blocked", JobStatusPrinting | JobStatusBlockedDevQ, true},
		{"spooling + error", JobStatusSpooling | JobStatusError, true},
		{"printing + paper out", JobStatusPrinting | JobStatusPaperOut, false},
		{"printing + offline", JobStatusPrinting | JobStatusOffline, false},
		{"printing + paused", JobStatusPrinting | JobStatusPaused, false},
		{"sirf error, printing nahi", JobStatusError, false},
		{"queue mein khada, koi bit nahi", 0, false},
	}
	for _, c := range cases {
		if got := SpoolJobProgressing(c.status); got != c.want {
			t.Errorf("%s: SpoolJobProgressing(%#x) = %v, want %v", c.name, c.status, got, c.want)
		}
	}
}

// Fault flicker (pehle document ke baad Canon status) par
// apna job turant cancel nahi hoga: poori grace sustained
// fault par hi cancel due hai.
func TestSpoolFaultCancelDueGrace(t *testing.T) {
	if SpoolFaultCancelDue(6 * time.Second) {
		t.Error("6s fault par cancel due — purana bug wapas")
	}
	if SpoolFaultCancelDue(SpoolFaultGrace - time.Second) {
		t.Error("grace se pehle cancel due")
	}
	if !SpoolFaultCancelDue(SpoolFaultGrace) {
		t.Error("poori grace sustained fault par cancel due nahi")
	}
	if !SpoolFaultCancelDue(2 * time.Minute) {
		t.Error("lamba sustained fault par cancel due nahi")
	}
}

// Submit ke baad printer offline gaya, fault grace/stuck par
// agent ne apna job khud cancel kiya: PRINTING kabhi nahi
// dekha aur 0 page chhapa to NotPrinted (Ready par khud
// dobara jayega), aam fail nahi — wahi dusra document gayab
// karta tha (2026-12-23 13:59). PRINTING dekha ho / page
// chhapa ho / cancel na hua ho to uncertain hold.
func TestCancelledSpoolJobOutcome(t *testing.T) {
	cases := []struct {
		name          string
		cancelled     bool
		pages         int
		sawPrinting   bool
		wantUncertain bool
		wantNotPrint  bool
	}{
		{"offline grace cancel, print shuru nahi", true, 0, false, false, true},
		{"stuck queue cancel, print shuru nahi", true, 0, false, false, true},
		{"printing dekha, pages 0 (Canon)", true, 0, true, true, false},
		{"page chhap chuka", true, 1, true, true, false},
		{"cancel nahi hua, flush ho sakta hai", false, 0, false, true, false},
	}
	for _, c := range cases {
		uncertain, notPrinted := CancelledSpoolJobOutcome(c.cancelled, c.pages, c.sawPrinting)
		if uncertain != c.wantUncertain || notPrinted != c.wantNotPrint {
			t.Errorf("%s: uncertain=%v notPrinted=%v, want %v/%v",
				c.name, uncertain, notPrinted, c.wantUncertain, c.wantNotPrint)
		}
	}
}
