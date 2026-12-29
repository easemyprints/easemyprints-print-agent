package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakePlatform struct {
	mu           sync.Mutex
	token        string
	printed      []string
	printedFiles []string // PrintPDF file naam (konsa document chhapa)
	printedHash  []string // PrintPDF file ka hash (asal document pehchan)
	submitted    []string // SubmitPDF (test print, spool-only)
	settings     []PrintSettings
	printErr     error
	printErrs    []error // per-print error queue (pehle ye, phir printErr)
	submitErr    error
	onPrint      func()
	updateRuns   []string
	onSubmit     func()
	rawPrinters  []RawPrinter // nil = default do printer
	listErr      error
	printWaitCtx bool           // PrintPDF ctx cancel ka intezaar kare
	listHook     func(call int) // har ListPrinters se pehle (status flicker test)
	listCalls    int
	cancelled    []string // CancelSpoolJob "printer|id|doc" (reaper test)
	cancelResult bool     // CancelSpoolJob ka jawab (default false = fail)
}

func (f *fakePlatform) OSName() string { return "TestOS" }
func (f *fakePlatform) ListPrinters() ([]RawPrinter, error) {
	f.mu.Lock()
	f.listCalls++
	call, hook := f.listCalls, f.listHook
	f.mu.Unlock()
	if hook != nil {
		hook(call) // hook setRaw se haalat badal sakta hai
	}
	f.mu.Lock()
	raw := f.rawPrinters
	lerr := f.listErr
	f.mu.Unlock()
	if lerr != nil {
		return nil, lerr
	}
	if raw != nil {
		return raw, nil
	}
	return []RawPrinter{
		{Name: "Canon Test", Colour: true, Duplex: true, PaperNames: []string{"A4", "4 x 6 in"}, IsDefault: true},
		{Name: "HP LaserJet Mono", Colour: false, Duplex: true, PaperNames: []string{"A4 210 x 297 mm"}},
	}, nil
}
func (f *fakePlatform) SubmitPDF(file, printer string, s PrintSettings) error {
	f.mu.Lock()
	f.submitted = append(f.submitted, printer)
	err := f.submitErr
	hook := f.onSubmit
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	return err
}
func (f *fakePlatform) submitCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.submitted)
}
func (f *fakePlatform) PrintPDF(ctx context.Context, file, printer string, s PrintSettings) error {
	// Test print ab monitored PrintPDF raaste se jata hai
	// (v1.2.0): test-page.pdf ko submitted gino, submitErr do.
	if strings.HasSuffix(file, "test-page.pdf") {
		f.mu.Lock()
		f.submitted = append(f.submitted, printer)
		err := f.submitErr
		hook := f.onSubmit
		f.mu.Unlock()
		if hook != nil {
			hook()
		}
		return err
	}
	h, _ := hashFile(file)
	f.mu.Lock()
	f.printed = append(f.printed, printer)
	f.printedFiles = append(f.printedFiles, file)
	f.printedHash = append(f.printedHash, h)
	f.settings = append(f.settings, s)
	err := f.printErr
	if len(f.printErrs) > 0 {
		err = f.printErrs[0]
		f.printErrs = f.printErrs[1:]
	}
	hook := f.onPrint
	waitCtx := f.printWaitCtx
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	if waitCtx {
		<-ctx.Done()
		return &PrintError{Msg: "printing was stopped", PagesKnown: true, Uncertain: true}
	}
	return err
}
func (f *fakePlatform) CancelSpoolJob(printer string, jobID uint32, docName string) (bool, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cancelled = append(f.cancelled, fmt.Sprintf("%s|%d|%s", printer, jobID, docName))
	return f.cancelResult, true
}
func (f *fakePlatform) SaveToken(t string) error { f.token = t; return nil }
func (f *fakePlatform) LoadToken() (string, error) {
	if f.token == "" {
		return "", io.EOF
	}
	return f.token, nil
}
func (f *fakePlatform) DeleteToken() error { f.token = ""; return nil }
func (f *fakePlatform) RunUpdate(path string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.updateRuns = append(f.updateRuns, path)
	return nil
}
func (f *fakePlatform) printCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.printed)
}

// mockServer Worker 1 ke /api/agent contract ka mock hai.
type mockServer struct {
	mu               sync.Mutex
	revoked          bool
	job              map[string]any // nextJob par ye job milega (nil = koi nahi)
	progressConflict bool
	actions          []string
	bodies           []map[string]any
	authSeen         []string
	pairPrinters     int
	heartbeats       []map[string]any
	progress         []int
	doneCalls        int
	failedCalls      int
	failedReasons    []string
	failedPages      []any
	disconnectCalls  int
	updateInfo       map[string]any
	releaseCalls     int
	nextJobCalls     int
	cancelledJobs    []map[string]any
	doneIncomplete   bool
	missingDocs      []int
	refreshCalls     int
	refreshConflict  bool
	srv              *httptest.Server
}

func (m *mockServer) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/file.pdf", func(w http.ResponseWriter, r *http.Request) {
		w.Write(TestPagePDF("Mock Shop"))
	})
	// Alag-alag document content (hash pehchan test ke liye).
	mux.HandleFunc("/fileA.pdf", func(w http.ResponseWriter, r *http.Request) {
		w.Write(TestPagePDF("Document AAAAAAAAAAAAAAAAAAAA"))
	})
	mux.HandleFunc("/fileB.pdf", func(w http.ResponseWriter, r *http.Request) {
		w.Write(TestPagePDF("Document B"))
	})
	mux.HandleFunc("/expired.pdf", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(403) // signed link expire ho gaya
	})
	mux.HandleFunc("/api/agent", func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		m.mu.Lock()
		defer m.mu.Unlock()
		enc := json.NewEncoder(w)
		action, _ := b["action"].(string)
		m.actions = append(m.actions, action)
		m.bodies = append(m.bodies, b)
		m.authSeen = append(m.authSeen, r.Header.Get("Authorization"))
		if action == ActionPair {
			if b["code"] != "ABCD-1234" {
				w.WriteHeader(400)
				enc.Encode(map[string]any{"ok": false, "error": "Invalid or expired pairing code"})
				return
			}
			if ps, ok := b["printers"].([]any); ok {
				m.pairPrinters = len(ps)
			}
			enc.Encode(map[string]any{"ok": true, "agentToken": "tok-1", "computerId": "comp-1",
				"shopName": "Mock Shop", "heartbeatSeconds": 2, "pollSeconds": 2, "apiVersion": 1})
			return
		}
		if m.revoked || r.Header.Get("Authorization") != "Bearer tok-1" {
			w.WriteHeader(401)
			enc.Encode(map[string]any{"ok": false, "error": "This computer is not connected", "code": "revoked"})
			return
		}
		switch action {
		case ActionHeartbeat:
			m.heartbeats = append(m.heartbeats, b)
			enc.Encode(map[string]any{"ok": true, "serverTime": "2026-12-23T00:00:00Z",
				"heartbeatSeconds": 2, "pollSeconds": 2, "jobsWaiting": 0, "leaseUntil": nil,
				"cancelledJobs": m.cancelledJobs})
		case ActionStatus:
			enc.Encode(map[string]any{"ok": true, "computerId": "comp-1", "computerName": "Counter PC",
				"shopName": "Mock Shop", "apiVersion": 1, "heartbeatSeconds": 2, "pollSeconds": 2})
		case ActionNextJob:
			m.nextJobCalls++
			enc.Encode(map[string]any{"ok": true, "job": m.job, "waiting": 0, "retryAfterSeconds": 2})
		case ActionJobProgress:
			if m.progressConflict {
				w.WriteHeader(409)
				enc.Encode(map[string]any{"ok": false, "error": "Order is no longer printing", "orderStatus": "ready"})
				return
			}
			idx := int(b["docIndex"].(float64))
			m.progress = append(m.progress, idx)
			enc.Encode(map[string]any{"ok": true, "docsDone": m.progress, "leaseUntil": "2026-12-23T00:02:00Z"})
		case ActionJobDone:
			m.doneCalls++
			if m.doneIncomplete {
				m.doneIncomplete = false
				w.WriteHeader(409)
				enc.Encode(map[string]any{"ok": false, "code": "docs_incomplete",
					"error": "Print is not complete", "missingDocs": m.missingDocs,
					"docsDone": []int{}})
				return
			}
			enc.Encode(map[string]any{"ok": true, "orderStatus": "ready"})
		case ActionRefreshDownloadURL:
			m.refreshCalls++
			if m.refreshConflict {
				w.WriteHeader(409)
				enc.Encode(map[string]any{"ok": false, "code": "not_claimed",
					"error": "This job is not claimed by this computer"})
				return
			}
			enc.Encode(map[string]any{"ok": true, "docIndex": b["docIndex"],
				"downloadUrl": m.srv.URL + "/file.pdf", "expiresInSeconds": 600,
				"leaseUntil": "2026-12-23T00:02:00Z"})
		case ActionJobFailed:
			m.failedCalls++
			m.failedReasons = append(m.failedReasons, b["reason"].(string))
			m.failedPages = append(m.failedPages, b["pagesPrinted"])
			enc.Encode(map[string]any{"ok": true, "released": true})
		case ActionDisconnect:
			m.disconnectCalls++
			enc.Encode(map[string]any{"ok": true})
		case ActionUpdateCheck:
			if m.updateInfo != nil {
				enc.Encode(m.updateInfo)
			} else {
				w.WriteHeader(400)
				enc.Encode(map[string]any{"ok": false, "error": "Unknown action"})
			}
		case ActionReleaseJob:
			m.releaseCalls++
			enc.Encode(map[string]any{"ok": true, "released": true})
		default:
			// agentUpdateCheck jaisi unknown action — asal server bhi yahi deta hai
			w.WriteHeader(400)
			enc.Encode(map[string]any{"ok": false, "error": "Unknown action"})
		}
	})
	return mux
}

func (m *mockServer) doc(index int, printed bool, printer string, settings map[string]any) map[string]any {
	if settings == nil {
		settings = map[string]any{"paperSize": "A4", "paperType": "standard", "colorMode": "color",
			"sides": "single", "copies": 1, "pages": 1, "orientation": "portrait",
			"passportCopies": 0, "kind": "document", "category": ""}
	}
	return map[string]any{
		"index": index, "fileName": "doc.pdf", "fileType": "application/pdf",
		"fileSize": len(TestPagePDF("Mock Shop")), "downloadUrl": m.srv.URL + "/file.pdf",
		"settings": settings, "printer": map[string]any{"name": printer, "kind": "colour"},
		"printed": printed,
	}
}

func (m *mockServer) makeJob(docsDone []int, docs ...map[string]any) map[string]any {
	if docsDone == nil {
		docsDone = []int{}
	}
	return map[string]any{
		"orderId": "order-1", "token": "EMP-1001", "claimId": "claim-1",
		"leaseUntil": "2026-12-23T00:02:00Z", "sheets": 2,
		"docsDone": docsDone, "documents": docs,
	}
}

func newTestAgent(t *testing.T) (*Agent, *Store, *fakePlatform, *mockServer) {
	t.Helper()
	mock := &mockServer{}
	mock.srv = httptest.NewServer(mock.handler())
	t.Cleanup(mock.srv.Close)
	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	plat := &fakePlatform{}
	agent := NewAgent(store, plat, log.New(io.Discard, "", 0))
	agent.printerRecheckWait = 10 * time.Millisecond // test tez rahe
	agent.API.Base = mock.srv.URL                    // test seam: config server_base pin hai
	if err := agent.Pair("abcd1234", "Counter PC"); err != nil {
		t.Fatalf("pair: %v", err)
	}
	return agent, store, plat, mock
}

func TestAgentFlowPairPrintProgressDoneNoDuplicateRevoke(t *testing.T) {
	agent, store, plat, mock := newTestAgent(t)
	if agent.Snapshot().ShopName != "Mock Shop" || mock.pairPrinters != 2 {
		t.Fatalf("pair shop/printers: %q %d", agent.Snapshot().ShopName, mock.pairPrinters)
	}
	// Heartbeat print ke beech currentJob ke saath lease renew kare
	plat.onPrint = func() { agent.heartbeat() }
	bwDouble := map[string]any{"paperSize": "A4", "paperType": "standard", "colorMode": "bw",
		"sides": "double", "copies": 2, "pages": 3, "orientation": "landscape",
		"passportCopies": 0, "kind": "document", "category": ""}
	mock.job = mock.makeJob([]int{0},
		mock.doc(0, true, "Canon Test", nil), // printed:true — dobara nahi
		mock.doc(1, false, "HP LaserJet Mono", bwDouble))
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle1: %v", err)
	}
	if plat.printCount() != 1 || plat.printed[0] != "HP LaserJet Mono" {
		t.Fatalf("server-assigned printer par ek hi print: %v", plat.printed)
	}
	s := plat.settings[0]
	if s.Paper != "A4" || s.Colour || s.Duplex != "double" || !s.AutoDuplex || s.Copies != 2 || s.Orientation != "landscape" {
		t.Fatalf("exact settings: %+v", s)
	}
	if len(mock.progress) != 1 || mock.progress[0] != 1 || mock.doneCalls != 1 {
		t.Fatalf("progress=%v done=%d", mock.progress, mock.doneCalls)
	}
	// Heartbeat mein currentJob gaya tha?
	foundCurrent := false
	for _, hb := range mock.heartbeats {
		if cj, ok := hb["currentJob"].(map[string]any); ok && cj["orderId"] == "order-1" && cj["claimId"] == "claim-1" {
			foundCurrent = true
		}
	}
	if !foundCurrent {
		t.Fatal("heartbeat currentJob missing")
	}
	// Bearer auth har authed call par
	for i, a := range mock.actions {
		if a != ActionPair && mock.authSeen[i] != "Bearer tok-1" {
			t.Fatalf("action %s auth %q", a, mock.authSeen[i])
		}
	}
	// Wahi job phir mile (sab printed) to dobara print nahi, sirf jobDone
	plat.onPrint = nil
	mock.job = mock.makeJob([]int{0, 1},
		mock.doc(0, true, "Canon Test", nil), mock.doc(1, true, "HP LaserJet Mono", bwDouble))
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle2: %v", err)
	}
	if plat.printCount() != 1 {
		t.Fatalf("duplicate print! count=%d", plat.printCount())
	}
	if rec := store.Job("order-1"); rec == nil || rec.State != "done" || len(rec.DocsDone) != 2 {
		t.Fatalf("journal: %+v", rec)
	}
	// Local files delete ho chuki hon
	entries, _ := os.ReadDir(filepath.Join(store.Dir, "jobs"))
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".pdf") {
			t.Fatalf("local file bachi: %s", e.Name())
		}
	}
	// Revoke: dashboard se remove
	mock.mu.Lock()
	mock.revoked = true
	mock.mu.Unlock()
	if _, err := agent.cycle(); !errors.Is(err, ErrRevoked) {
		t.Fatalf("revoke err: %v", err)
	}
	agent.revoked()
	if agent.Snapshot().Paired || plat.token != "" {
		t.Fatal("revoke par token mitna chahiye")
	}
}

func TestJobProgressConflictStopsJob(t *testing.T) {
	agent, store, plat, mock := newTestAgent(t)
	mock.progressConflict = true
	mock.job = mock.makeJob(nil, mock.doc(0, false, "Canon Test", nil), mock.doc(1, false, "Canon Test", nil))
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle: %v", err)
	}
	if plat.printCount() != 1 || mock.doneCalls != 0 {
		t.Fatalf("409 par job rukna chahiye: printed=%d done=%d", plat.printCount(), mock.doneCalls)
	}
	if rec := store.Job("order-1"); rec == nil || rec.State != "closed" {
		t.Fatalf("journal closed: %+v", rec)
	}
	entries, _ := os.ReadDir(filepath.Join(store.Dir, "jobs"))
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".pdf") {
			t.Fatalf("409 par local file delete honi chahiye: %s", e.Name())
		}
	}
}

func TestPrintFailJobFailedThenCooldownRelease(t *testing.T) {
	agent, _, plat, mock := newTestAgent(t)
	plat.printErr = errors.New("paper jam")
	mock.job = mock.makeJob(nil, mock.doc(0, false, "Canon Test", nil))
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle1: %v", err)
	}
	if mock.failedCalls != 1 || plat.printCount() != 1 {
		t.Fatalf("failed=%d printed=%d", mock.failedCalls, plat.printCount())
	}
	// Server turant wahi job phir de: cooldown mein release, dobara
	// print/alert nahi (loop + alert spam rok)
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle2: %v", err)
	}
	if mock.releaseCalls != 1 || mock.failedCalls != 1 || plat.printCount() != 1 {
		t.Fatalf("cooldown: release=%d failed=%d printed=%d", mock.releaseCalls, mock.failedCalls, plat.printCount())
	}
	// Cooldown khatm + printer theek: resume print + done
	agent.clearCooldown("order-1")
	plat.printErr = nil
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle3: %v", err)
	}
	if plat.printCount() != 2 || mock.doneCalls != 1 {
		t.Fatalf("resume: printed=%d done=%d", plat.printCount(), mock.doneCalls)
	}
}

func TestPauseReleasesBetweenDocsAndClaimsNothing(t *testing.T) {
	agent, _, plat, mock := newTestAgent(t)
	plat.onPrint = func() { agent.SetPaused(true) }
	mock.job = mock.makeJob(nil, mock.doc(0, false, "Canon Test", nil), mock.doc(1, false, "Canon Test", nil))
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle1: %v", err)
	}
	if plat.printCount() != 1 || len(mock.progress) != 1 || mock.releaseCalls != 1 || mock.doneCalls != 0 {
		t.Fatalf("pause release: printed=%d progress=%v release=%d done=%d",
			plat.printCount(), mock.progress, mock.releaseCalls, mock.doneCalls)
	}
	// Paused mein claim bilkul nahi
	before := mock.nextJobCalls
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("paused cycle: %v", err)
	}
	if mock.nextJobCalls != before {
		t.Fatal("paused agent ne nextJob claim kiya")
	}
	// Resume: doc0 printed hai, sirf doc1 chhape
	plat.onPrint = nil
	agent.SetPaused(false)
	mock.job = mock.makeJob([]int{0}, mock.doc(0, true, "Canon Test", nil), mock.doc(1, false, "Canon Test", nil))
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle resume: %v", err)
	}
	if plat.printCount() != 2 || mock.doneCalls != 1 {
		t.Fatalf("resume printed=%d done=%d", plat.printCount(), mock.doneCalls)
	}
}

func TestUncertainRestartAlertsHoldsThenOwnerRetryResumes(t *testing.T) {
	agent, store, plat, mock := newTestAgent(t)
	// Crash simulate: doc0 chhap raha tha, journal printing mein hai
	store.SetJob(JobRecord{JobID: "order-1", OrderID: "order-1", OrderToken: "EMP-1001",
		State: "printing", CurrentDoc: 0, UncertainDoc: -1})
	agent.recoverPending()
	if rec := store.Job("order-1"); rec.State != "uncertain" || rec.UncertainDoc != 0 {
		t.Fatalf("recover: %+v", rec)
	}
	mock.job = mock.makeJob(nil, mock.doc(0, false, "Canon Test", nil))
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle1: %v", err)
	}
	if plat.printCount() != 0 || mock.failedCalls != 1 ||
		!strings.Contains(mock.failedReasons[0], "could not be confirmed") {
		t.Fatalf("uncertain alert: printed=%d failed=%d reasons=%v", plat.printCount(), mock.failedCalls, mock.failedReasons)
	}
	// Hold ke andar reclaim: release, dobara alert/print nahi
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle2: %v", err)
	}
	if mock.releaseCalls != 1 || mock.failedCalls != 1 || plat.printCount() != 0 {
		t.Fatalf("hold: release=%d failed=%d printed=%d", mock.releaseCalls, mock.failedCalls, plat.printCount())
	}
	// Hold khatm hone par bhi khud resume NAHI (Basit
	// 2026-12-25 continuous print): print count wahi rahega.
	rec := store.Job("order-1")
	rec.UncertainAt = time.Now().Add(-10 * time.Minute).UTC().Format(time.RFC3339)
	store.SetJob(*rec)
	agent.clearCooldown("order-1")
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle3: %v", err)
	}
	if plat.printCount() != 0 || mock.doneCalls != 0 {
		t.Fatalf("hold ke baad khud print hua: printed=%d done=%d", plat.printCount(), mock.doneCalls)
	}
	// Owner Print again dabaye tabhi ek baar print.
	agent.clearCooldown("order-1")
	job := mock.makeJob(nil, mock.doc(0, false, "Canon Test", nil))
	job["ownerRetryAt"] = time.Now().Add(time.Second).UTC().Format(time.RFC3339)
	mock.job = job
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle owner retry: %v", err)
	}
	if plat.printCount() != 1 || mock.doneCalls != 1 {
		t.Fatalf("owner retry resume: printed=%d done=%d", plat.printCount(), mock.doneCalls)
	}
}

// Atka hua spooler (ListPrinters kabhi wapas na aaye) pairing ko
// nahi rokna chahiye — yahi v1.1.0 ke "Not Responding" ki jad thi.
type hangingPlatform struct {
	fakePlatform
	release chan struct{}
	calls   int
	mu2     sync.Mutex
}

func (h *hangingPlatform) ListPrinters() ([]RawPrinter, error) {
	h.mu2.Lock()
	h.calls++
	h.mu2.Unlock()
	<-h.release
	return nil, nil
}

func TestPairingSurvivesHungSpooler(t *testing.T) {
	mock := &mockServer{}
	mock.srv = httptest.NewServer(mock.handler())
	defer mock.srv.Close()
	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	plat := &hangingPlatform{release: make(chan struct{})}
	agent := NewAgent(store, plat, log.New(io.Discard, "", 0))
	agent.API.Base = mock.srv.URL              // test seam: config server_base pin hai
	agent.printerWait = 200 * time.Millisecond // test mein chhota intezaar
	start := time.Now()
	if err := agent.Pair("abcd1234", "Old Laptop"); err != nil {
		t.Fatalf("atke spooler par bhi pairing honi chahiye: %v", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("pairing spooler ke peeche atki: %v", time.Since(start))
	}
	if !agent.Snapshot().Paired {
		t.Fatal("paired hona chahiye")
	}
	// Baar-baar printers() maangne par bhi ek hi atki call chalegi
	for i := 0; i < 20; i++ {
		agent.printers()
		agent.heartbeat()
	}
	plat.mu2.Lock()
	calls := plat.calls
	plat.mu2.Unlock()
	if calls != 1 {
		t.Fatalf("single-flight toot gaya: ListPrinters calls=%d", calls)
	}
	close(plat.release)
}

func TestUpdateCheckFailSafeAndHeartbeatRevoke(t *testing.T) {
	agent, _, plat, mock := newTestAgent(t)
	// Server par update endpoint nahi: 400 unknown action — chup-chaap
	agent.maybeUpdate()
	agent.maybeUpdate() // roz ek baar hi try
	updates := 0
	for _, a := range mock.actions {
		if a == ActionUpdateCheck {
			updates++
		}
	}
	if updates != 1 {
		t.Fatalf("update tries=%d", updates)
	}
	if !agent.Snapshot().Paired {
		t.Fatal("update fail par pairing nahi tootni chahiye")
	}
	// Heartbeat par revoked: token mitao, pairing screen
	mock.mu.Lock()
	mock.revoked = true
	mock.mu.Unlock()
	agent.heartbeat()
	if agent.Snapshot().Paired || plat.token != "" {
		t.Fatal("heartbeat revoke par disconnect hona chahiye")
	}
}

// Paused agent: heartbeat mein ready printer Paused flag + wajah
// ke saath jaye (status Ready hi — locked rule), test print wajah
// ke saath ruke, aur journal file naam order se bandha ho.
// (2026-12-23: test print queue mein gaya, order nahi — paused
// haalat dashboard par chhupi hui thi.)
func TestPausedHeartbeatFlagTestPrintGuardAndDocFileName(t *testing.T) {
	agent, _, plat, mock := newTestAgent(t)
	agent.SetPaused(true)
	agent.heartbeat()
	mock.mu.Lock()
	hb := mock.heartbeats[len(mock.heartbeats)-1]
	mock.mu.Unlock()
	printers, _ := hb["printers"].([]any)
	if len(printers) == 0 {
		t.Fatal("heartbeat printers khali")
	}
	for _, raw := range printers {
		p, _ := raw.(map[string]any)
		if p["status"] != "ready" || p["paused"] != true ||
			p["alertMessage"] != "Printing paused on this computer" {
			t.Fatalf("paused heartbeat printer: %v", p)
		}
	}
	if _, err := agent.TestPrint(); err == nil ||
		!strings.Contains(err.Error(), "paused") || plat.submitCount() != 0 {
		t.Fatalf("paused test print: err=%v submitted=%d", err, plat.submitCount())
	}
	agent.SetPaused(false)
	if _, err := agent.TestPrint(); err != nil || plat.submitCount() != 1 {
		t.Fatalf("resume ke baad test print: err=%v submitted=%d", err, plat.submitCount())
	}
	if docFileName("order-1", 0) == docFileName("order-2", 0) {
		t.Fatal("doc file naam order se bandha nahi — purani file naye order mein chhap sakti hai")
	}
}

// Heartbeat cancelledJobs: owner ne beech print order band kiya
// toh chal raha print ruke (spool cancel), aage ka document na
// chhape, jobFailed/jobDone server ko na jaye, file saaf ho.
func TestHeartbeatCancelledJobsStopsPrint(t *testing.T) {
	agent, store, plat, mock := newTestAgent(t)
	mock.cancelledJobs = []map[string]any{
		{"orderId": "order-1", "token": "EMP-1001", "claimId": "claim-1",
			"reason": "Order rejected by the owner."},
	}
	plat.printWaitCtx = true // print ctx cancel ka intezaar karega
	plat.onPrint = func() { agent.heartbeat() }
	mock.job = mock.makeJob(nil,
		mock.doc(0, false, "Canon Test", nil),
		mock.doc(1, false, "Canon Test", nil))
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle: %v", err)
	}
	if plat.printCount() != 1 {
		t.Fatalf("cancel par dusra doc chhap gaya: printed=%d", plat.printCount())
	}
	if len(mock.progress) != 0 || mock.doneCalls != 0 || mock.failedCalls != 0 {
		t.Fatalf("cancel par server ko kuch nahi jana chahiye: progress=%v done=%d failed=%d",
			mock.progress, mock.doneCalls, mock.failedCalls)
	}
	if rec := store.Job("order-1"); rec == nil || rec.State != "closed" {
		t.Fatalf("journal closed: %+v", rec)
	}
	entries, _ := os.ReadDir(filepath.Join(store.Dir, "jobs"))
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".pdf") {
			t.Fatalf("cancel par local file delete honi chahiye: %s", e.Name())
		}
	}
	if !agent.Snapshot().Paired {
		t.Fatal("cancel par pairing nahi tootni chahiye")
	}
}

// jobDone par 409 docs_incomplete: job band nahi hai — progress
// sync karke done dobara, dobara print kabhi nahi.
func TestJobDoneDocsIncompleteSyncsProgressAndRetriesDone(t *testing.T) {
	agent, store, plat, mock := newTestAgent(t)
	mock.doneIncomplete = true
	mock.missingDocs = []int{0}
	mock.job = mock.makeJob(nil, mock.doc(0, false, "Canon Test", nil))
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle: %v", err)
	}
	if plat.printCount() != 1 {
		t.Fatalf("dobara print ho gaya: %d", plat.printCount())
	}
	// progress: print ke baad ek, docs_incomplete sync par dusra
	if len(mock.progress) != 2 || mock.progress[0] != 0 || mock.progress[1] != 0 {
		t.Fatalf("progress sync: %v", mock.progress)
	}
	if mock.doneCalls != 2 || mock.failedCalls != 0 {
		t.Fatalf("done dobara jana chahiye: done=%d failed=%d", mock.doneCalls, mock.failedCalls)
	}
	if rec := store.Job("order-1"); rec == nil || rec.State != "done" {
		t.Fatalf("journal done (closed nahi): %+v", rec)
	}
}

// Download fail (link expire) par refreshDownloadUrl se naya
// link lekar retry; refresh par 409 mile toh job band, print nahi.
func TestDownloadFailRefreshesURLAndRetries(t *testing.T) {
	agent, store, plat, mock := newTestAgent(t)
	doc := mock.doc(0, false, "Canon Test", nil)
	doc["downloadUrl"] = mock.srv.URL + "/expired.pdf"
	mock.job = mock.makeJob(nil, doc)
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle: %v", err)
	}
	if mock.refreshCalls != 1 || plat.printCount() != 1 || mock.doneCalls != 1 ||
		mock.failedCalls != 0 {
		t.Fatalf("refresh retry: refresh=%d printed=%d done=%d failed=%d",
			mock.refreshCalls, plat.printCount(), mock.doneCalls, mock.failedCalls)
	}
	if rec := store.Job("order-1"); rec == nil || rec.State != "done" {
		t.Fatalf("journal done: %+v", rec)
	}

	// Refresh 409: claim gaya/order band — print bilkul nahi,
	// jobFailed bhi nahi, journal closed.
	agent2, store2, plat2, mock2 := newTestAgent(t)
	mock2.refreshConflict = true
	doc2 := mock2.doc(0, false, "Canon Test", nil)
	doc2["downloadUrl"] = mock2.srv.URL + "/expired.pdf"
	mock2.job = mock2.makeJob(nil, doc2)
	if _, err := agent2.cycle(); err != nil {
		t.Fatalf("cycle2: %v", err)
	}
	if mock2.refreshCalls != 1 || plat2.printCount() != 0 || mock2.failedCalls != 0 {
		t.Fatalf("refresh 409: refresh=%d printed=%d failed=%d",
			mock2.refreshCalls, plat2.printCount(), mock2.failedCalls)
	}
	if rec := store2.Job("order-1"); rec == nil || rec.State != "closed" {
		t.Fatalf("journal closed: %+v", rec)
	}
}

// Basit 2026-12-24 duplicate bug: uncertain print server par
// owner-check mein rukta hai. Owner "Print again" dabaye toh
// server ownerRetryAt bhejta hai — agent uncertain journal +
// cooldown saaf karke turant EK baar print karega, 5-minute
// hold ka wait nahi. Purana ownerRetryAt (uncertain se pehle
// ka) naye uncertain ko saaf nahi karega.
func TestOwnerRetryClearsUncertainAndPrintsOnce(t *testing.T) {
	agent, store, plat, mock := newTestAgent(t)
	store.SetJob(JobRecord{JobID: "order-1", OrderID: "order-1", OrderToken: "EMP-1001",
		State: "uncertain", CurrentDoc: -1, UncertainDoc: 0,
		UncertainAt: time.Now().UTC().Format(time.RFC3339)})
	agent.setCooldown("order-1", 5*time.Minute)
	job := mock.makeJob(nil, mock.doc(0, false, "Canon Test", nil))
	job["ownerRetryAt"] = time.Now().Add(time.Second).UTC().Format(time.RFC3339)
	mock.job = job
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle: %v", err)
	}
	if plat.printCount() != 1 || mock.doneCalls != 1 {
		t.Fatalf("owner retry printed=%d done=%d, want 1/1", plat.printCount(), mock.doneCalls)
	}
	if rec := store.Job("order-1"); rec.State != "done" || rec.UncertainDoc != -1 {
		t.Fatalf("journal after owner retry: %+v", rec)
	}
}
