package core

import (
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 1. Spool pehchan race: dusre ka naya job apna kabhi nahi.
func TestMatchOwnSpoolJobRace(t *testing.T) {
	now := time.Now()
	before := map[uint32]bool{10: true}
	jobs := []SpoolJob{
		{ID: 10, Document: "EaseMyPrints-order-1-doc0.pdf", Submitted: now},                 // purana same-name
		{ID: 11, Document: "someone-else.docx", Submitted: now},                             // dusre ka naya
		{ID: 12, Document: `C:\Users\x\EaseMyPrints-order-1-doc0.pdf`, Submitted: now},      // apna (path ke saath)
		{ID: 13, Document: "EaseMyPrints-order-1-doc0.pdf", Submitted: now.Add(-time.Hour)}, // submit se pehle ka
	}
	got := MatchOwnSpoolJob(before, "EaseMyPrints-order-1-doc0.pdf", now.Add(-time.Second), jobs)
	if got == nil || got.ID != 12 {
		t.Fatalf("apna job ID 12 hona chahiye, got %+v", got)
	}
	// Sirf dusre ka job ho to nil — cancel karne ko kuch nahi milega.
	if got := MatchOwnSpoolJob(before, "EaseMyPrints-order-1-doc0.pdf", now,
		[]SpoolJob{{ID: 11, Document: "someone-else.docx", Submitted: now}}); got != nil {
		t.Fatalf("dusre ka job apna mana gaya: %+v", got)
	}
	if got := MatchOwnSpoolJob(before, "", now, jobs); got != nil {
		t.Fatalf("khali naam par match: %+v", got)
	}
}

// 2. Queue se gayab = done sirf printed saboot par.
func TestSpoolPrintedEvidence(t *testing.T) {
	cases := []struct {
		pages, total, expected int
		bit                    bool
		want                   bool
	}{
		{0, 0, 0, false, false}, // gayab, koi saboot nahi
		{0, 5, 5, false, false}, // ek page bhi nahi
		{3, 5, 5, false, false}, // partial
		{5, 5, 0, false, true},  // kul pages poore
		{5, 0, 5, false, true},  // expected pages poore
		{2, 0, 5, false, false}, // partial, total pata nahi
		{0, 0, 0, true, true},   // PRINTED bit saboot hai
		{6, 5, 5, false, true},  // zyada bhi poora
	}
	for _, c := range cases {
		if got := SpoolPrintedEvidence(c.pages, c.total, c.expected, c.bit); got != c.want {
			t.Errorf("evidence(%d,%d,%d,%v)=%v want %v", c.pages, c.total, c.expected, c.bit, got, c.want)
		}
	}
}

// 4. Auto-update: SHA lazmi + host allowlist.
func TestValidateUpdateInfo(t *testing.T) {
	sha := strings.Repeat("a", 64)
	ok := &UpdateInfo{LatestVersion: "9.9.9", SHA256: sha,
		DownloadURL: "https://dashboard.easemyprints.in/agent/Setup.exe"}
	if err := ValidateUpdateInfo(ok); err != nil {
		t.Fatalf("sahi update refuse hua: %v", err)
	}
	bad := []*UpdateInfo{
		{DownloadURL: ok.DownloadURL},                                  // SHA khali
		{DownloadURL: ok.DownloadURL, SHA256: "abc"},                   // SHA chhota
		{DownloadURL: ok.DownloadURL, SHA256: strings.Repeat("z", 64)}, // SHA hex nahi
		{DownloadURL: "https://evil.example.com/Setup.exe", SHA256: sha},
		{DownloadURL: "https://dashboard.easemyprints.in.evil.com/Setup.exe", SHA256: sha},
		{DownloadURL: "http://dashboard.easemyprints.in/Setup.exe", SHA256: sha},
		{DownloadURL: "https://user@dashboard.easemyprints.in/Setup.exe", SHA256: sha},
		{DownloadURL: "https://dashboard.easemyprints.in:8443/Setup.exe", SHA256: sha},
		{DownloadURL: "", SHA256: sha},
	}
	for i, info := range bad {
		if err := ValidateUpdateInfo(info); err == nil {
			t.Errorf("bad[%d] accept ho gaya: %+v", i, info)
		}
	}
}

// 11. Caps fail cache nahi hoga (faisla core mein hai).
func TestCapsFailed(t *testing.T) {
	if CapsFailed(1, 1, 10) || CapsFailed(0, 0, 3) {
		t.Fatal("safal caps fail mane gaye")
	}
	if !CapsFailed(-1, 1, 10) || !CapsFailed(1, -1, 10) || !CapsFailed(1, 1, 0) || !CapsFailed(1, 1, -1) {
		t.Fatal("fail caps pakde nahi gaye")
	}
}

// 6+7+11. Heartbeat: name nahi, paused computer-level, scan fail
// par printers field gayab (khali list kabhi nahi).
func TestHeartbeatNoNamePausedAndScanFailOmitsPrinters(t *testing.T) {
	agent, _, _, mock := newTestAgent(t)
	agent.SetPaused(true)
	// Scan fail + cache khali haalat banao (TTL ke andar, refresh nahi chalega)
	agent.prnMu.Lock()
	agent.prnCache = nil
	agent.prnSuccessAt = time.Time{}
	agent.prnScanFailed = true
	agent.prnCacheAt = time.Now()
	agent.prnMu.Unlock()
	agent.heartbeat()
	mock.mu.Lock()
	hb := mock.heartbeats[len(mock.heartbeats)-1]
	mock.mu.Unlock()
	if _, has := hb["name"]; has {
		t.Fatalf("heartbeat mein name gaya (rename overwrite): %v", hb)
	}
	if hb["paused"] != true {
		t.Fatalf("heartbeat paused computer-level nahi: %v", hb)
	}
	if _, has := hb["printers"]; has {
		t.Fatalf("scan fail par printers bheja gaya: %v", hb["printers"])
	}
	// Safal scan ke baad asal khali list [] jayegi.
	agent.prnMu.Lock()
	agent.prnScanFailed = false
	agent.prnSuccessAt = time.Now()
	agent.prnCacheAt = time.Now()
	agent.prnMu.Unlock()
	agent.SetPaused(false)
	agent.heartbeat()
	mock.mu.Lock()
	hb = mock.heartbeats[len(mock.heartbeats)-1]
	mock.mu.Unlock()
	if ps, has := hb["printers"].([]any); !has || len(ps) != 0 {
		t.Fatalf("safal khali scan par [] jana chahiye: %v", hb)
	}
	if hb["paused"] != false {
		t.Fatalf("resume ke baad paused=false chahiye: %v", hb)
	}
}

// 10. Config kharab = Paused surakshit + LastError; server_base pin.
func TestCorruptConfigPausedAndServerBasePinned(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte("{kharab json"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := store.Config()
	if !cfg.Paused || cfg.ServerBase != ServerBase || store.ConfigLoadError == "" {
		t.Fatalf("kharab config: paused=%v base=%q err=%q", cfg.Paused, cfg.ServerBase, store.ConfigLoadError)
	}
	agent := NewAgent(store, &fakePlatform{token: "tok-1"}, log.New(io.Discard, "", 0))
	st := agent.Snapshot()
	if !st.Paused || !strings.Contains(st.LastError, "paused for safety") {
		t.Fatalf("agent status: paused=%v lastError=%q", st.Paused, st.LastError)
	}
	// Config mein dusra server likha ho to bhi pin asal dashboard.
	dir2 := t.TempDir()
	evil := `{"server_base":"https://evil.example.com","paused":false,"shop_name":"S"}`
	if err := os.WriteFile(filepath.Join(dir2, "config.json"), []byte(evil), 0o600); err != nil {
		t.Fatal(err)
	}
	store2, err := OpenStore(dir2)
	if err != nil {
		t.Fatal(err)
	}
	if store2.Config().ServerBase != ServerBase {
		t.Fatalf("server_base pin toota: %q", store2.Config().ServerBase)
	}
	cfg2 := store2.Config()
	cfg2.ServerBase = "https://evil.example.com"
	store2.SaveConfig(cfg2)
	data, _ := os.ReadFile(filepath.Join(dir2, "config.json"))
	if strings.Contains(string(data), "evil") || store2.Config().ServerBase != ServerBase {
		t.Fatalf("SaveConfig ne pin nahi rakha: %s", data)
	}
}

// 2+3+11. Uncertain print: pagesPrinted server ko, journal
// uncertain + hold (turant reprint nahi), safal print par LastError saaf.
func TestUncertainPrintPagesHoldAndLastErrorClear(t *testing.T) {
	agent, store, plat, mock := newTestAgent(t)
	plat.printErr = &PrintError{Msg: "the print job left the Windows print queue without proof that it printed",
		PagesPrinted: 2, PagesKnown: true, TotalPages: 5, Uncertain: true}
	mock.job = mock.makeJob(nil, mock.doc(0, false, "Canon Test", nil))
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle1: %v", err)
	}
	if mock.failedCalls != 1 || mock.doneCalls != 0 {
		t.Fatalf("failed=%d done=%d", mock.failedCalls, mock.doneCalls)
	}
	if len(mock.failedPages) != 1 || mock.failedPages[0] != float64(2) {
		t.Fatalf("pagesPrinted server ko nahi gaya: %v", mock.failedPages)
	}
	if !strings.Contains(mock.failedReasons[0], "check the printer") {
		t.Fatalf("owner-check wajah nahi: %q", mock.failedReasons[0])
	}
	if rec := store.Job("order-1"); rec == nil || rec.State != "uncertain" || rec.UncertainDoc != 0 {
		t.Fatalf("journal uncertain nahi: %+v", rec)
	}
	if agent.Snapshot().LastError == "" {
		t.Fatal("uncertain wajah LastError mein honi chahiye")
	}
	// Hold ke andar reclaim: release, dobara print/alert nahi.
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle2: %v", err)
	}
	if plat.printCount() != 1 || mock.failedCalls != 1 || mock.releaseCalls != 1 {
		t.Fatalf("hold: printed=%d failed=%d release=%d", plat.printCount(), mock.failedCalls, mock.releaseCalls)
	}
	// Hold khatm par bhi khud resume nahi (continuous print
	// band); owner Print again par hi resume, done, LastError saaf.
	rec := store.Job("order-1")
	rec.UncertainAt = time.Now().Add(-10 * time.Minute).UTC().Format(time.RFC3339)
	store.SetJob(*rec)
	agent.clearCooldown("order-1")
	plat.printErr = nil
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle3: %v", err)
	}
	if plat.printCount() != 1 || mock.doneCalls != 0 {
		t.Fatalf("hold ke baad khud print: printed=%d done=%d", plat.printCount(), mock.doneCalls)
	}
	agent.clearCooldown("order-1")
	job := mock.makeJob(nil, mock.doc(0, false, "Canon Test", nil))
	job["ownerRetryAt"] = time.Now().Add(time.Second).UTC().Format(time.RFC3339)
	mock.job = job
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle owner retry: %v", err)
	}
	if plat.printCount() != 2 || mock.doneCalls != 1 {
		t.Fatalf("resume: printed=%d done=%d", plat.printCount(), mock.doneCalls)
	}
	if agent.Snapshot().LastError != "" {
		t.Fatalf("safal print par LastError saaf nahi: %q", agent.Snapshot().LastError)
	}
}

// 3. Aam print fail mein bhi pagesPrinted jaye, journal waiting rahe.
func TestPrintFailSendsPagesPrinted(t *testing.T) {
	agent, store, plat, mock := newTestAgent(t)
	plat.printErr = &PrintError{Msg: "paper has finished", PagesPrinted: 0, PagesKnown: true}
	mock.job = mock.makeJob(nil, mock.doc(0, false, "Canon Test", nil))
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle: %v", err)
	}
	if len(mock.failedPages) != 1 || mock.failedPages[0] != float64(0) {
		t.Fatalf("pagesPrinted=0 bhi jana chahiye: %v", mock.failedPages)
	}
	if rec := store.Job("order-1"); rec == nil || rec.State != "waiting" {
		t.Fatalf("journal waiting: %+v", rec)
	}
}

// 5. Disconnect server ko bataye; revoked par disconnect action nahi.
func TestDisconnectNotifiesServerRevokedDoesNot(t *testing.T) {
	agent, _, plat, mock := newTestAgent(t)
	agent.Disconnect()
	mock.mu.Lock()
	dc := mock.disconnectCalls
	mock.mu.Unlock()
	if dc != 1 || agent.Snapshot().Paired || plat.token != "" {
		t.Fatalf("disconnect: calls=%d paired=%v token=%q", dc, agent.Snapshot().Paired, plat.token)
	}
	// Revoked: server ne khud remove kiya, disconnect action nahi jayega.
	agent2, _, _, mock2 := newTestAgent(t)
	mock2.mu.Lock()
	mock2.revoked = true
	mock2.mu.Unlock()
	agent2.heartbeat()
	mock2.mu.Lock()
	dc2 := mock2.disconnectCalls
	mock2.mu.Unlock()
	if dc2 != 0 || agent2.Snapshot().Paired {
		t.Fatalf("revoked: disconnectCalls=%d paired=%v", dc2, agent2.Snapshot().Paired)
	}
}

// 5. Revoked beech print mein: print loop ruke, journal uncertain,
// progress/done server ko na jaye.
func TestRevokedMidPrintStopsLoop(t *testing.T) {
	agent, store, plat, mock := newTestAgent(t)
	plat.printWaitCtx = true
	plat.onPrint = func() { agent.revoked() }
	mock.job = mock.makeJob(nil, mock.doc(0, false, "Canon Test", nil), mock.doc(1, false, "Canon Test", nil))
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle: %v", err)
	}
	if plat.printCount() != 1 {
		t.Fatalf("dusra document chhap gaya: %d", plat.printCount())
	}
	if len(mock.progress) != 0 || mock.doneCalls != 0 || mock.failedCalls != 0 {
		t.Fatalf("revoked ke baad server call: progress=%v done=%d failed=%d",
			mock.progress, mock.doneCalls, mock.failedCalls)
	}
	if rec := store.Job("order-1"); rec == nil || rec.State != "uncertain" || rec.UncertainDoc != 0 {
		t.Fatalf("journal uncertain: %+v", rec)
	}
	if agent.Snapshot().Paired || plat.token != "" {
		t.Fatal("revoked par pairing mitni chahiye")
	}
}

// 4. Update sirf idle par; download ke dauraan naya claim roka.
func TestUpdateOnlyIdleAndBlocksClaim(t *testing.T) {
	agent, _, plat, mock := newTestAgent(t)
	sha := strings.Repeat("b", 64)
	downloads := 0
	agent.updateDownload = func(url, dest, s string) error { downloads++; return nil }
	setInfo := func(url, sha string) {
		mock.mu.Lock()
		mock.updateInfo = map[string]any{"ok": true, "latestVersion": "9.9.9",
			"downloadUrl": url, "sha256": sha}
		mock.mu.Unlock()
		agent.nextUpdateTry = time.Time{}
	}
	// Galat host / khali SHA: download bilkul nahi.
	setInfo("https://evil.example.com/Setup.exe", sha)
	agent.maybeUpdate()
	setInfo("https://dashboard.easemyprints.in/agent/Setup.exe", "")
	agent.maybeUpdate()
	if downloads != 0 || len(plat.updateRuns) != 0 {
		t.Fatalf("asurakshit update chala: downloads=%d runs=%v", downloads, plat.updateRuns)
	}
	// Busy (current job): defer, download nahi.
	setInfo("https://dashboard.easemyprints.in/agent/Setup.exe", sha)
	agent.mu.Lock()
	agent.current = &CurrentJob{OrderID: "order-1", ClaimID: "claim-1"}
	agent.mu.Unlock()
	agent.maybeUpdate()
	if downloads != 0 {
		t.Fatal("busy haalat mein update download hua")
	}
	agent.mu.Lock()
	agent.current = nil
	agent.mu.Unlock()
	// Idle: download + run, aur gate band (naya claim roka).
	agent.nextUpdateTry = time.Time{}
	agent.maybeUpdate()
	if downloads != 1 || len(plat.updateRuns) != 1 {
		t.Fatalf("idle update: downloads=%d runs=%v", downloads, plat.updateRuns)
	}
	before := mock.nextJobCalls
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle during update: %v", err)
	}
	if mock.nextJobCalls != before {
		t.Fatal("update ke dauraan naya claim gaya")
	}
	agent.mu.Lock()
	agent.updating = false
	agent.mu.Unlock()
}

// Scan fail par cache khali ho to nextJob mein bhi printers nahi.
func TestNextJobOmitsPrintersOnScanFail(t *testing.T) {
	agent, _, _, mock := newTestAgent(t)
	agent.prnMu.Lock()
	agent.prnCache = nil
	agent.prnSuccessAt = time.Time{}
	agent.prnScanFailed = true
	agent.prnCacheAt = time.Now()
	agent.prnMu.Unlock()
	if _, err := agent.cycle(); err != nil {
		t.Fatalf("cycle: %v", err)
	}
	mock.mu.Lock()
	defer mock.mu.Unlock()
	for _, b := range mock.bodies {
		if b["action"] == ActionNextJob {
			if _, has := b["printers"]; has {
				t.Fatalf("scan fail par nextJob printers gaya: %v", b)
			}
			return
		}
	}
	t.Fatal("nextJob call hi nahi gayi")
}
