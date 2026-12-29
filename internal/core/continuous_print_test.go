package core

import (
	"testing"
	"time"
)

// Basit 2026-12-25: 5 sheets ke badle printer continuously
// print deta rehta tha, manually off karna padta tha. Ye tests
// woh raaste band rakhte hain jinse wahi document baar-baar
// submit ho sakta tha.

// Submission hadd: document pehle hi 3 baar spooler ko ja
// chuka hai aur confirm nahi hua — khud dobara kabhi submit
// nahi hoga, owner-check alert jayega.
func TestSubmissionCapStopsContinuousPrint(t *testing.T) {
	agent, store, plat, mock := newTestAgent(t)
	store.SetJob(JobRecord{JobID: "order-1", OrderID: "order-1", OrderToken: "EMP-1001",
		State: "waiting", CurrentDoc: -1, UncertainDoc: -1,
		Submissions: map[int]int{0: 3}})
	mock.job = mock.makeJob(nil, mock.doc(0, false, "Canon Test", nil))
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle: %v", err)
	}
	if plat.printCount() != 0 {
		t.Fatalf("hadd ke baad print hua: printed=%d, want 0", plat.printCount())
	}
	if mock.failedCalls != 1 || mock.doneCalls != 0 {
		t.Fatalf("failed=%d done=%d, want 1/0 (owner-check)", mock.failedCalls, mock.doneCalls)
	}
	if rec := store.Job("order-1"); rec == nil || rec.State != "uncertain" {
		t.Fatalf("journal uncertain nahi: %+v", rec)
	}
	// Dobara claim par bhi print nahi (continuous band).
	agent.clearCooldown("order-1")
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle2: %v", err)
	}
	if plat.printCount() != 0 {
		t.Fatalf("dusri claim par print hua: printed=%d, want 0", plat.printCount())
	}
}

// Har submission journal mein gina jata hai (reclaim/restart
// ke paar hadd yaad rahe).
func TestSubmissionsCountedInJournal(t *testing.T) {
	agent, store, plat, mock := newTestAgent(t)
	mock.job = mock.makeJob(nil,
		mock.doc(0, false, "Canon Test", nil),
		mock.doc(1, false, "Canon Test", nil))
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle: %v", err)
	}
	if plat.printCount() != 2 || mock.doneCalls != 1 {
		t.Fatalf("printed=%d done=%d, want 2/1", plat.printCount(), mock.doneCalls)
	}
	rec := store.Job("order-1")
	if rec == nil || rec.Submissions[0] != 1 || rec.Submissions[1] != 1 {
		t.Fatalf("submissions journal mein nahi: %+v", rec)
	}
}

// Wahi chunk payload mein do baar: dusri baar poora chunk
// dobara nahi chhapega.
func TestDuplicateChunkInPayloadPrintsOnce(t *testing.T) {
	agent, _, plat, mock := newTestAgent(t)
	d0 := mock.doc(0, false, "Canon Test", nil)
	d0["chunkId"] = "chunk-abc"
	d0["docIndexes"] = []int{0}
	d1 := mock.doc(1, false, "Canon Test", nil)
	d1["chunkId"] = "chunk-abc"
	d1["docIndexes"] = []int{0}
	mock.job = mock.makeJob(nil, d0, d1)
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle: %v", err)
	}
	if plat.printCount() != 1 {
		t.Fatalf("duplicate chunk printed=%d, want 1", plat.printCount())
	}
}

// Cancel safal + 0 page + PRINTING nahi, par job queue mein
// der raha: sheet nikal chuki ho sakti hai — uncertain,
// NotPrinted kabhi nahi (dobara submit = duplicate).
func TestCancelledJobOutcomeObservedDuration(t *testing.T) {
	if u, np := CancelledSpoolJobOutcomeFor(true, 0, false, 30*time.Second); !u || np {
		t.Fatalf("der raha job: uncertain=%v notPrinted=%v, want true/false", u, np)
	}
	if u, np := CancelledSpoolJobOutcomeFor(true, 0, false, time.Second); u || !np {
		t.Fatalf("kuch-pal job: uncertain=%v notPrinted=%v, want false/true", u, np)
	}
	if u, np := CancelledSpoolJobOutcomeFor(true, 0, true, time.Second); !u || np {
		t.Fatalf("printing dekha: uncertain=%v notPrinted=%v, want true/false", u, np)
	}
}
