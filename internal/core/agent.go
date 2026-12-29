package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Platform OS-specific kaam (Windows asli, Linux test stub).
type Platform interface {
	OSName() string
	// ListPrinters saare real printers (virtual hataye hue nahi —
	// core filter karta hai).
	ListPrinters() ([]RawPrinter, error)
	// PrintPDF file ko printer par exact settings se chhapta hai aur
	// print khatm hone tak rukta hai (spooler queue khali hone tak).
	// Order print ke liye hai — jobDone tabhi jata hai jab asal
	// print ho jaye.
	// ctx cancel (revoked/disconnect) par apna spool job cancel
	// karke turant wapas aaye — print loop latka na rahe.
	PrintPDF(ctx context.Context, file, printer string, s PrintSettings) error
	// SubmitPDF file ko spooler queue mein daal kar turant wapas
	// aata hai (print khatm hone ka intezaar nahi). Test print ke
	// liye hai: queue mein atka purana job ho to bhi owner ko
	// turant jawab mile, 20 minute ki khamoshi kabhi nahi.
	SubmitPDF(file, printer string, s PrintSettings) error
	// Token safe storage (Windows DPAPI).
	SaveToken(token string) error
	LoadToken() (string, error)
	DeleteToken() error
	// RunUpdate download ki hui Setup file silent chalata hai.
	RunUpdate(setupPath string) error
}

// SpoolJobCanceller woh platform hai jo queue ka ek job ID+naam
// verify karke cancel kar sakta hai (Windows). Post-completion
// reaper isi se purana atka apna job saaf karta hai; platform
// mein ye na ho to reaper chup-chaap band rehta hai, baaki
// agent jyon ka tyon chalta hai.
type SpoolJobCanceller interface {
	CancelSpoolJob(printer string, jobID uint32, docName string) (cancelled, found bool)
}

// Status UI ko dikhane ke liye snapshot.
type Status struct {
	Paired       bool
	ShopName     string
	Connected    bool
	Paused       bool
	Printers     []Printer
	CurrentOrder string
	LastError    string
	Version      string
	ComputerName string
}

type Agent struct {
	Store    *Store
	API      *API
	Platform Platform
	Log      *log.Logger

	mu           sync.Mutex
	token        string
	status       Status
	stop         chan struct{}
	stopped      chan struct{}
	current      *CurrentJob // chal raha job (heartbeat lease renew)
	currentToken string      // order token (printer currentOrderToken)
	currentPrn   string      // abhi chhap raha printer
	// printingPrn woh printer hai jis par agent ka apna print
	// abhi asal mein chal raha hai (Platform.PrintPDF ke
	// andar). currentPrn poore order (download/wait samet)
	// rehta hai; flap damping ki tail-ghadi sirf asal print
	// ke dauraan rukti hai, wait ke dauraan nahi — warna
	// waitPrinterReady ke 90s mein asal offline printer
	// dashboard par Ready chipka rehta (jhootha Ready).
	printingPrn   string
	heartbeatSecs int
	pollSecs      int
	hbWake        chan struct{}        // print start/progress/end par turant heartbeat
	cooldownUntil map[string]time.Time // orderId -> dobara claim kab lein
	// claiming: nextJob call chal rahi hai ya job process ho raha
	// hai. updating: auto-update download/install chal raha hai,
	// naya claim roka hua hai. Dono mu ke peeche hain taaki update
	// sirf idle par lage aur claim/update race na ho.
	claiming      bool
	updating      bool
	updateGen     int
	nextUpdateTry time.Time
	updateMu      sync.Mutex
	updateRunning bool
	// printCancel chal rahe PrintPDF ko rokta hai (revoked /
	// disconnect / owner-cancel par spool job cancel ho jata hai).
	printCancel      context.CancelFunc
	printStopRevoked bool
	// cancelledJobs heartbeat se mile cancel signal (orderId ->
	// claimId): owner ne order band kiya, woh job dobara kabhi
	// nahi chhapega. printStopCancelled chal rahe print ko
	// batata hai rukne ki wajah cancel hai (uncertain nahi —
	// server ko jobFailed bhi nahi jayega).
	cancelledJobs      map[string]string
	printStopCancelled bool

	// Printer cache: spooler (EnumPrinters/DeviceCapabilities) slow
	// ya atka ho sakta hai — khaaskar bina printer / offline network
	// printer wale laptop par driver call minuteon tak ruk sakti hai
	// aur us par koi timeout nahi lag sakta. Isliye enumeration
	// hamesha ek hi background goroutine mein (single-flight),
	// baaki sab cache padhte hain; UI/heartbeat/pairing kabhi
	// spooler ka intezaar nahi karte (pairing/test sirf kuch second).
	prnMu      sync.Mutex
	prnCache   []Printer
	prnCacheAt time.Time
	// prnSuccessAt aakhri SAFAL scan ka pal. Scan fail ho ya
	// spooler mein atak jaye toh cache purani haalat (Ready)
	// chipka kar rakhta tha aur heartbeat use taaza bol kar
	// bhejta raha — disconnect printer Ready dikhta raha.
	// Ab safal scan purana ho jaye toh cachedPrinters har
	// printer ko Offline bolta hai, Ready kabhi nahi.
	prnSuccessAt time.Time
	// prnGone: scan list se gayab hue printer (disconnect par
	// kuch printer enumeration se hi hat jate hain). Woh kuch
	// der Offline bankar jayenge taaki owner ko disconnect ki
	// khabar mil jaye, phir list se hat jayenge — jo printer
	// computer par hai hi nahi (delete/uninstall) woh dashboard
	// par bhoot bankar nahi rahega (Basit, 2026-12-25: Canon
	// G4080 laptop se delete karne ke baad bhi dashboard par
	// Offline dikh raha tha). Wapas dikhte hi tombstone hat
	// jata hai. Owner ke delete kiye hue (pending-deletion)
	// printer ka tombstone banta hi nahi — woh turant gayab.
	prnGone map[string]time.Time // lower-case naam -> gayab kab hua
	// prnFault: haal mein error/atki-queue dekha gaya printer
	// (lower-case naam -> aakhri fault kab). Queue saaf hote hi
	// ghost driver Ready-clean + Windows default bankar
	// test/order phir apne upar le leta tha aur har job Error
	// hota tha (2026-12-23). Faulted printer selection mein
	// sabse peeche rehta hai jab tak safal print na ho, printer
	// disconnect-reconnect na ho, ya yaad purani na pad jaye
	// (printerFaultKeep). Akela printer ho to wahi chalega.
	// Yaad disk par persist hoti hai (Store.SavePrinterFaults):
	// agent restart / naya version install hote hi mit jaye to
	// saaf-queue ghost pehla order phir apne upar le lega —
	// do-doc order mein dusra document wahi gaya tha.
	// Sirf offline hona fault NAHI hai: asal printer band karke
	// phir on karna roz ka kaam hai, use faulted bana dein to
	// woh hamesha-ready dikhne wale ghost se peeche reh jayega.
	prnFault map[string]time.Time
	// prnScanFailed: aakhri scan fail hua. Cache khali ho to
	// heartbeat/nextJob mein printers field hi nahi jata —
	// khali list bhej kar server ki purani list nahi mitayenge.
	prnScanFailed bool
	// prnFlap: har printer ki offline-flap damping yaad
	// (printers.go DampPrinterFlap). Canon har sheet ke baad
	// kuch second offline flicker karta hai; print ke aas-paas
	// woh dashboard tak nahi jayega, idle disconnect foran
	// Offline hi rahega.
	prnFlap map[string]*PrinterFlapState
	// reapAttempts: post-completion reaper ki koshish-yaad
	// (printer|jobID|doc -> koshish ginati + agli koshish kab).
	// Atka apna job heartbeat scan par cancel retry hota hai,
	// par hadd ke saath: har scan par spooler ko marna nahi,
	// aur hamesha ke liye koshish bhi nahi — hadd ke baad
	// Classify ka Error/QueueError owner ko queue saaf karne
	// ko bolega (v1.3.6).
	reapMu       sync.Mutex
	reapAttempts map[string]*reapAttempt
	prnFetching  bool
	prnFetchGen  int
	prnFetchFrom time.Time
	prnDone      chan struct{} // chal rahi fetch khatm hone par band
	printerTTL   time.Duration
	printerWait  time.Duration // pairing/test-print max intezaar
	testMu       sync.Mutex    // ek samay mein ek hi test print

	// Test hooks / tunables
	now            func() time.Time
	updateDownload func(url, dest, sha string) error
	failCooldown   time.Duration // jobFailed ke baad is order ko itni der chhodo
	uncertainHold  time.Duration // crash-uncertain doc owner-check ke liye itni der roko
	// printerRecheckWait: assigned printer par problem dikhe to
	// reroute/fail se pehle itna ruk kar ek taaza scan aur.
	// Pehla document chhapne ke turant baad Canon status
	// (offline/error bit) kuch pal flicker karta hai; ek hi
	// scan par bharosa karke dusra document ghost par reroute
	// ho jata tha aur wahan Error/cancel hokar queue khali
	// reh jati thi (2026-12-23 do-doc order).
	printerRecheckWait time.Duration
	// printerReadyWait: order ke beech mein (kuch document
	// chhap chuke) assigned printer problem dikhaye aur safe
	// alternative na ho / sirf faulted ghost ho, to order
	// turant fail karne ke bajaye itni der printer ke Ready
	// hone ka intezaar karo. Pehli sheet ke baad Canon ka
	// status monitor / queue tail (apna hi PRINTING+Error
	// job) 2s recheck se zyada der Error/stuck dikha sakta
	// hai; v1.2.3 mein dusra document submit hi nahi hota
	// tha, turant error alert aata tha aur queue khali milti
	// thi (Basit test 2026-12-23 13:44). Wait ke dauraan
	// heartbeat lease renew hota rehta hai, dashboard par
	// printer ki asal fault haalat dikhti rehti hai, aur
	// owner paper daal de / printer theek kar de to baaki
	// documents usi cycle mein chhap jate hain. Hadd ke baad
	// bhi fault rahe tabhi fail/reroute hoga.
	printerReadyWait time.Duration
	// printerRetryCooldown: order ke beech transient
	// offline/stuck/error hadd tak rahe to fail-alert ke
	// bajaye claim chhod kar itni der baad phir claim liya
	// jayega. Printer wapas online/Ready hote hi bacha
	// document khud dobara jayega — owner ko queue cancel
	// karne ki zaroorat nahi, aur chhapa document journal/
	// hash pehchan se dobara kabhi nahi chhapega.
	printerRetryCooldown time.Duration
}

func NewAgent(store *Store, plat Platform, logger *log.Logger) *Agent {
	cfg := store.Config()
	// Disk wali ghost-fault yaad uthao (restart/install ke paar).
	// Purani pad chuki yaad yahin chhod do.
	faults := map[string]time.Time{}
	for name, at := range store.PrinterFaults() {
		if time.Since(at) < printerFaultKeep {
			faults[name] = at
		}
	}
	a := &Agent{
		Store: store, API: NewAPI(cfg.ServerBase), Platform: plat, Log: logger,
		stop: make(chan struct{}), stopped: make(chan struct{}), hbWake: make(chan struct{}, 1),
		cooldownUntil: map[string]time.Time{},
		cancelledJobs: map[string]string{},
		// Low-end: heartbeat kam se kam 5s (lease 120s hai, dashboard
		// status phir bhi taaza); job poll 2s hi rehta hai taaki
		// customer ko print ke liye intezaar na karna pade — poll
		// sirf cache padhta hai, spooler ko nahi chhuta.
		heartbeatSecs: clamp(cfg.HeartbeatSeconds, 5, 10),
		pollSecs:      clamp(cfg.PollSeconds, 1, 10),
		now:           time.Now,
		failCooldown:  45 * time.Second,
		uncertainHold: 5 * time.Minute,
		// Scan har 5s (heartbeat ke barabar): EnumPrinters halki
		// spooler IPC hai, mehngi driver caps 15-min cache mein
		// hain — disconnect ~10s ke andar dashboard par Offline.
		printerTTL:           5 * time.Second,
		updateDownload:       DownloadFile,
		prnGone:              map[string]time.Time{},
		prnFault:             faults,
		printerWait:          6 * time.Second,
		printerRecheckWait:   2 * time.Second,
		printerReadyWait:     90 * time.Second,
		printerRetryCooldown: 20 * time.Second,
	}
	if a.heartbeatSecs <= 0 {
		a.heartbeatSecs = 5
	}
	if a.pollSecs <= 0 {
		a.pollSecs = 2
	}
	a.status = Status{ShopName: cfg.ShopName, Paused: cfg.Paused, Version: Version, ComputerName: cfg.ComputerName}
	if store.ConfigLoadError != "" {
		a.status.LastError = store.ConfigLoadError
		if logger != nil {
			logger.Printf("config load: %s", store.ConfigLoadError)
		}
	}
	// Token load fail chup-chaap pairing screen NAHI: wajah status
	// mein rakho (UI LastError dikhata hai) aur token file ko haath
	// mat lagao — DPAPI arzi fail ho to agli baar khul sakta hai.
	// Sirf token-file gayab + koi purani pairing nahi = fresh
	// install, wahan koi error nahi. Config mein purani shop/
	// computer ho aur token gayab ho to woh bhi wajah ke saath.
	tok, err := plat.LoadToken()
	switch {
	case err == nil && tok != "":
		a.token = tok
		a.status.Paired = true
	case errors.Is(err, fs.ErrNotExist) && cfg.ComputerID == "" && cfg.ShopName == "":
		// Fresh install — pairing screen hi sahi hai, error nahi.
	case errors.Is(err, fs.ErrNotExist):
		a.status.LastError = joinStatus(a.status.LastError, "Saved pairing was not found on this computer. Pair again to reconnect.")
		if logger != nil {
			logger.Printf("saved pairing token not found (config has shop/computer) — pair again")
		}
	case err != nil:
		a.status.LastError = joinStatus(a.status.LastError, "Saved pairing could not be read on this computer. Restart the agent; if this stays, pair again.")
		if logger != nil {
			logger.Printf("load saved pairing token: %v", err)
		}
	default: // err == nil par token khaali — kharab/empty saved pairing
		a.status.LastError = joinStatus(a.status.LastError, "Saved pairing on this computer was empty. Pair again to reconnect.")
		if logger != nil {
			logger.Printf("saved pairing token empty — pair again")
		}
	}
	return a
}

func joinStatus(a, b string) string {
	if a == "" {
		return b
	}
	if b == "" || strings.Contains(a, b) {
		return a
	}
	return a + " " + b
}

// unauthorizedStatusMsg arzi 401 (bina code:"revoked") ki haalat:
// pairing zinda hai, sirf server abhi jawab nahi de raha.
const unauthorizedStatusMsg = "Server did not accept this computer's pairing right now. This computer is still paired — retrying automatically…"

// clearRetryStatus safal call par arzi network/401 wala LastError
// saaf karta hai (asal print/job wali wajah ko haath nahi lagata).
func clearRetryStatus(s *Status) {
	if strings.Contains(s.LastError, "internet") || s.LastError == unauthorizedStatusMsg {
		s.LastError = ""
	}
}

func (a *Agent) Snapshot() Status {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.status
}

func (a *Agent) setStatus(fn func(*Status)) {
	a.mu.Lock()
	fn(&a.status)
	a.mu.Unlock()
}

func (a *Agent) getToken() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.token
}

func clamp(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// applyIntervals server ke heartbeat/poll seconds apnata hai
// (contract 2/2; lease 120s hai isliye upar ki hadd surakshit hai).
func (a *Agent) applyIntervals(heartbeat, poll int) {
	a.mu.Lock()
	if heartbeat > 0 {
		a.heartbeatSecs = clamp(heartbeat, 5, 10) // server 2 bole tab bhi low-end floor 5s
	}
	if poll > 0 {
		a.pollSecs = clamp(poll, 1, 10)
	}
	hb, pl := a.heartbeatSecs, a.pollSecs
	a.mu.Unlock()
	cfg := a.Store.Config()
	if cfg.HeartbeatSeconds != hb || cfg.PollSeconds != pl {
		cfg.HeartbeatSeconds = hb
		cfg.PollSeconds = pl
		a.Store.SaveConfig(cfg)
	}
}

func (a *Agent) intervals() (heartbeat, poll int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.heartbeatSecs, a.pollSecs
}

// Pair dashboard code se computer jodta hai (printers saath jate hain).
func (a *Agent) Pair(code, computerName string) error {
	code = NormalizePairingCode(code)
	if len(code) != 9 {
		return errors.New("Enter the full pairing code from the dashboard")
	}
	if computerName == "" {
		computerName, _ = os.Hostname()
	}
	// Spooler atka ho to bhi pairing aage badhe: kuch second intezaar,
	// phir bina printer list ke pair (heartbeat baad mein bhej dega).
	printers := a.printersWait(a.printerWait, a.printerTTL)
	res, err := a.API.Pair(code, computerName, a.Platform.OSName(), printers)
	if err != nil {
		return err
	}
	if err := a.Platform.SaveToken(res.AgentToken); err != nil {
		return fmt.Errorf("could not save securely: %w", err)
	}
	cfg := a.Store.Config()
	cfg.ShopName = res.ShopName
	cfg.ComputerName = computerName
	cfg.ComputerID = res.ComputerID
	a.Store.SaveConfig(cfg)
	a.applyIntervals(res.HeartbeatSeconds, res.PollSeconds)
	a.mu.Lock()
	a.token = res.AgentToken
	a.status.Paired = true
	a.status.ShopName = res.ShopName
	a.status.ComputerName = computerName
	a.status.Printers = printers
	a.status.LastError = ""
	a.mu.Unlock()
	a.Log.Printf("paired with %s", res.ShopName)
	return nil
}

// Disconnect owner ka apna disconnect hai: chal raha print roko
// (spool job cancel), local token mitao, aur server ko best-effort
// action:"disconnect" batao taaki dashboard par computer turant
// offline/disconnected dikhe. Server jawab local disconnect ko
// kabhi nahi rokta (chhota timeout, galti nazarandaz).
func (a *Agent) Disconnect() {
	token := a.disconnectLocal(false)
	if token != "" {
		if err := a.API.Disconnect(token); err != nil {
			a.Log.Printf("disconnect notify server: %v (local disconnect ho gaya)", err)
		}
	}
}

// disconnectLocal print loop rok kar local pairing mitata hai aur
// purana token wapas deta hai (server ko batane ke liye).
func (a *Agent) disconnectLocal(revoked bool) string {
	a.mu.Lock()
	token := a.token
	cancel := a.printCancel
	a.printStopRevoked = revoked
	a.token = ""
	a.current = nil
	a.currentToken = ""
	a.currentPrn = ""
	a.status.Paired = false
	a.status.Connected = false
	a.status.CurrentOrder = ""
	a.mu.Unlock()
	if cancel != nil {
		cancel() // PrintPDF apna spool job cancel karke wapas ayega
	}
	_ = a.Platform.DeleteToken()
	return token
}

func (a *Agent) revoked() {
	a.Log.Printf("computer removed from dashboard — token deleted, pair again")
	// Revoked milte hi print loop roko + spool cancel; server ko
	// disconnect batane ki zaroorat nahi, usi ne remove kiya hai.
	a.disconnectLocal(true)
	a.setStatus(func(s *Status) {
		s.LastError = "This computer was removed from the dashboard. Pair again to reconnect."
	})
}

// SetPaused pause/resume. Pause par naya claim nahi lete; chal raha
// job current document ke baad releaseJob se chhoot jata hai.
func (a *Agent) SetPaused(p bool) {
	cfg := a.Store.Config()
	cfg.Paused = p
	a.Store.SaveConfig(cfg)
	a.setStatus(func(s *Status) {
		s.Paused = p
		if !p && a.Store.ConfigLoadError != "" && s.LastError == a.Store.ConfigLoadError {
			s.LastError = "" // owner ne wajah dekh kar resume kiya
		}
	})
}

// printers cache se turant jawab deta hai (kabhi block nahi karta).
// Cache purana ho to background mein ek hi refresh chalta hai —
// heartbeat + poll dono har 2s spooler ko nahi marte, aur atki hui
// driver call ke peeche goroutineon ki line nahi lagti.
func (a *Agent) printers() []Printer {
	a.kickPrinterRefresh(false)
	return a.cachedPrinters()
}

// printersWait taaza list ke liye zyada se zyada maxWait rukta hai
// (pairing / test print / print se pehle ki jaanch). Spooler atka
// ho to purani cache (ya khali list) se aage badh jata hai —
// pairing screen kabhi "Not Responding" nahi hogi is wajah se.
func (a *Agent) printersWait(maxWait, maxAge time.Duration) []Printer {
	a.prnMu.Lock()
	fresh := !a.prnCacheAt.IsZero() && time.Since(a.prnCacheAt) < maxAge
	a.prnMu.Unlock()
	if fresh {
		return a.cachedPrinters()
	}
	done := a.kickPrinterRefresh(true)
	if done != nil && maxWait > 0 {
		select {
		case <-done:
		case <-time.After(maxWait):
			a.Log.Printf("printer list slow — continuing without waiting for spooler")
		}
	}
	return a.cachedPrinters()
}

// kickPrinterRefresh zaroorat ho to background refresh shuru karta
// hai aur uske khatm hone wala channel deta hai (nil = taaza hai).
// force=true (print se pehle ki jaanch) TTL ke andar bhi taaza
// status lata hai — par single-flight phir bhi rehta hai.
func (a *Agent) kickPrinterRefresh(force bool) chan struct{} {
	a.prnMu.Lock()
	defer a.prnMu.Unlock()
	if !force && !a.prnCacheAt.IsZero() && time.Since(a.prnCacheAt) < a.printerTTL {
		return nil
	}
	if a.prnFetching {
		// Ek fetch pehle se atki hai. 90s se zyada atki ho to ek
		// nayi koshish allowed hai (spooler theek ho gaya ho to
		// list wapas aaye); usse pehle pile-up bilkul nahi.
		if time.Since(a.prnFetchFrom) < 90*time.Second {
			return a.prnDone
		}
	}
	a.prnFetching = true
	a.prnFetchFrom = time.Now()
	a.prnFetchGen++
	gen := a.prnFetchGen
	done := make(chan struct{})
	a.prnDone = done
	go a.fetchPrinters(gen, done)
	return done
}

// printerStaleAfter: itni der safal scan na ho toh cached haalat
// par bharosa khatm — Ready/Busy ki jagah Offline jayega. Scan
// har 5s hota hai, 30s matlab lagatar ~6 scan fail/atke.
const printerStaleAfter = 30 * time.Second

// printerGoneKeep: list se gayab printer itni der Offline bankar
// jata hai, phir list se hat jata hai. Pehle ye 24 ghante tha —
// owner printer delete kar de (queue khali ho toh Windows use
// enumeration se foran hata deta hai, pending-deletion bit scan
// mein aata hi nahi) toh woh poora din dashboard par Offline
// bhoot bankar rehta tha (Basit, 2026-12-25). Ab 2 minute:
// disconnect par Offline khabar/alert owner tak pahunchne ke
// liye kaafi hai, print-baad ke enumeration flicker (hold 12s)
// se kahin zyada hai, aur delete kiya printer 2 minute ke
// andar dashboard se gayab ho jata hai. Printer wapas jude toh
// agli scan mein Ready bankar wapas aa jata hai.
const printerGoneKeep = 2 * time.Minute

// printerFaultKeep: fault yaad itni der rehti hai. Is beech
// Faulted printer dusre safe printer ke peeche rahega; safal
// print ya disconnect-reconnect par yaad foran mit jati hai.
const printerFaultKeep = 7 * 24 * time.Hour

func (a *Agent) fetchPrinters(gen int, done chan struct{}) {
	raw, err := a.Platform.ListPrinters() // ye call driver mein atak sakti hai — sirf is goroutine mein
	out := []Printer{}
	// deleted: owner ne Windows se delete kiye hue printer.
	// Queue mein atka job ho toh Windows printer ko enumeration
	// mein PRINTER_STATUS_PENDING_DELETION bit ke saath rakhta
	// hai jab tak queue saaf na ho — pehle ye bit Offline
	// bankar dashboard tak jata tha, isliye delete kiya hua
	// Canon G4080 dashboard par Offline + stuck-job dikhta
	// raha (Basit, 2026-12-25). Delete kiya printer computer
	// par hai hi nahi: list mein kabhi nahi aayega, order bhi
	// kabhi nahi lega, aur uska Offline tombstone bhi nahi
	// banega (withGonePrinters ko ye naam diye jate hain).
	deleted := map[string]bool{}
	// reapCandidates: is scan mein dikhe apne pattern wale job
	// (reaper ke liye, neeche). Scan ki job-jaankari yahin hai;
	// alag EnumJobs har heartbeat par nahi chalega.
	var reapCandidates []reapCandidate
	if err != nil {
		a.Log.Printf("printer list: %v", err)
	} else {
		for _, r := range raw {
			if IsVirtualPrinter(r.Name) {
				continue
			}
			// Reaper candidate delete kiye printer par bhi:
			// atka apna job hi us printer ko pending-deletion
			// mein rakhta hai, woh saaf ho to deletion poora
			// hoga. List mein woh phir bhi kabhi nahi aayega.
			for _, j := range r.Jobs {
				if IsOwnSpoolDocument(j.Document) {
					reapCandidates = append(reapCandidates,
						reapCandidate{printer: r.Name, job: j})
				}
			}
			if PendingDeletion(r) {
				deleted[strings.ToLower(r.Name)] = true
				continue
			}
			out = append(out, Classify(r))
		}
	}
	faultsChanged := false
	var transitions []string
	// Apna print abhi asal mein kis printer par chal raha hai
	// (flap damping ke liye) — prnMu lene se pehle padho, lock
	// order ulta na ho. currentPrn nahi: woh download/wait
	// palon mein bhi set rehta hai aur wahan asal offline
	// sach dikhna chahiye, held Ready nahi.
	a.mu.Lock()
	curPrn := a.printingPrn
	a.mu.Unlock()
	a.prnMu.Lock()
	if gen == a.prnFetchGen { // purani atki fetch nayi list na bigade
		if err == nil {
			// Offline flap damping: print ke aas-paas Canon
			// ka kuch-second offline flicker dashboard/gate
			// tak nahi jayega; idle disconnect foran Offline
			// hi rahega (DampPrinterFlap). Fault nishan bhi
			// damped haalat par lagega, flicker par nahi.
			if a.prnFlap == nil {
				a.prnFlap = map[string]*PrinterFlapState{}
			}
			prevStatus := make(map[string]string, len(a.prnCache))
			for _, p := range a.prnCache {
				prevStatus[strings.ToLower(p.Name)] = p.Status
			}
			for i := range out {
				key := strings.ToLower(out[i].Name)
				st := a.prnFlap[key]
				if st == nil {
					st = &PrinterFlapState{}
					a.prnFlap[key] = st
				}
				raw := out[i]
				printingHere := curPrn != "" &&
					strings.EqualFold(out[i].Name, curPrn)
				out[i] = DampPrinterFlap(st, out[i], a.now(), printingHere)
				// Sirf badlav par ek log line (low-end halka):
				// agli baar flap dikhe to raw scan haalat,
				// queue aur printing saboot log mein milega,
				// andaza nahi lagana padega ke Canon scan
				// mein asal mein kya aaya tha.
				if prevStatus[key] != out[i].Status || raw.Status != out[i].Status {
					transitions = append(transitions, fmt.Sprintf(
						"printer %q status %s -> %s (raw scan %s, queue %d, queueError %v, jobPrinting %v, ownPrint %v)",
						out[i].Name, prevStatus[key], out[i].Status, raw.Status,
						raw.QueueCount, raw.QueueError, raw.JobPrinting, printingHere))
				}
			}
			beforeFaults := make(map[string]time.Time, len(a.prnFault))
			for k, v := range a.prnFault {
				beforeFaults[k] = v
			}
			a.prnCache = a.withGonePrinters(out, curPrn, deleted)
			// Fault yaad: error/atki queue wala printer nishan
			// lagakar rakho — queue saaf hote hi ghost
			// Ready-clean bankar phir na chuna jaye. Sirf
			// offline fault nahi hai (asal printer band/on roz
			// hota hai; use faulted banaya to woh ghost se
			// peeche reh jayega). Offline + atki queue par
			// QueueError phir bhi nishan lagata hai.
			if a.prnFault == nil {
				a.prnFault = map[string]time.Time{}
			}
			for _, p := range out {
				if p.QueueError || p.Status == "error" {
					key := strings.ToLower(p.Name)
					// Har 5s scan par timestamp + disk write
					// nahi: nishan naya ho ya ghante bhar
					// purana ho tabhi taaza karo.
					if at, ok := a.prnFault[key]; !ok ||
						a.now().Sub(at) > time.Hour {
						a.prnFault[key] = a.now()
					}
				}
			}
			faultsChanged = !sameFaults(beforeFaults, a.prnFault)
			a.prnSuccessAt = a.now()
			a.prnScanFailed = false
		} else {
			// Scan fail: purani cache jyon ki tyon (stale par
			// Offline bankar jayegi). Cache khali ho to wire par
			// printers field hi nahi jayega — khali list bhej
			// kar server ki list kabhi nahi mitayenge.
			a.prnScanFailed = true
		}
		a.prnCacheAt = time.Now() // error par bhi: har 2s retry-storm nahi
		a.prnFetching = false
	}
	a.prnMu.Unlock()
	for _, line := range transitions {
		a.Log.Print(line)
	}
	if faultsChanged {
		a.persistFaults() // restart/install ke paar yaad zinda rahe
	}
	close(done)
	// Post-completion reaper (v1.3.6): scan ke baad, cache
	// update ko roke bina. Purana atka apna job (order done ho
	// chuka, agent update/restart ho gaya, ya monitor ka cancel
	// fail hua) yahan saaf hoga — warna woh Busy/QueueError
	// chipka kar agle order rokta rahega.
	if err == nil && len(reapCandidates) > 0 {
		a.reapStuckOwnJobs(reapCandidates, curPrn)
	}
}

// reapCandidate scan mein dikha apne pattern wala ek job hai.
type reapCandidate struct {
	printer string
	job     SpoolJob
}

// reapAttempt ek atke job par reaper ki koshish-yaad hai.
type reapAttempt struct {
	attempts int
	nextTry  time.Time
}

// Reaper ki hadd: ek job par zyada se zyada itni koshish, do
// koshish ke beech kam se kam itna faasla. Hadd ke baad
// Classify ka Error/QueueError owner ko queue saaf karne ko
// bolega; spooler ko har scan marna low-end par bojh hai aur
// cancel na hone wala job koshish se nahi hatega.
const (
	reapMaxAttempts   = 10
	reapRetryInterval = 30 * time.Second
)

// reapStuckOwnJobs heartbeat scan par atke apne job cancel
// retry karta hai. Faisla ReapableStuckJob ka hai (naam-pattern
// + printed saboot + umar hadd); dusre ka job kabhi haath nahi
// lagta, aur cancel platform ID+naam dobara verify karke hi
// karta hai. Jis printer par agent ka apna print abhi chal
// raha hai use chhod dete hain — us job ka malik monitor hai
// (in-queue proof-clear wahi karta hai); print khatm hote hi
// agli scan reaper ko mauka degi.
func (a *Agent) reapStuckOwnJobs(candidates []reapCandidate, printingPrn string) {
	canceller, ok := a.Platform.(SpoolJobCanceller)
	if !ok {
		return
	}
	now := a.now()
	present := make(map[string]bool, len(candidates))
	type due struct {
		c   reapCandidate
		key string
	}
	var dues []due
	a.reapMu.Lock()
	if a.reapAttempts == nil {
		a.reapAttempts = map[string]*reapAttempt{}
	}
	for _, c := range candidates {
		key := strings.ToLower(c.printer) + "|" +
			fmt.Sprint(c.job.ID) + "|" + NormalizeSpoolDocument(c.job.Document)
		present[key] = true
		if printingPrn != "" && strings.EqualFold(c.printer, printingPrn) {
			continue
		}
		if !ReapableStuckJob(c.job, now) {
			continue
		}
		at := a.reapAttempts[key]
		if at == nil {
			at = &reapAttempt{}
			a.reapAttempts[key] = at
		}
		if at.attempts >= reapMaxAttempts || now.Before(at.nextTry) {
			continue
		}
		at.attempts++
		at.nextTry = now.Add(reapRetryInterval)
		dues = append(dues, due{c: c, key: key})
	}
	// Queue se gaya job yaad se bhi gaya (map bina hadd na badhe).
	for key := range a.reapAttempts {
		if !present[key] {
			delete(a.reapAttempts, key)
		}
	}
	a.reapMu.Unlock()
	for _, d := range dues {
		cancelled, found := canceller.CancelSpoolJob(d.c.printer, d.c.job.ID, d.c.job.Document)
		a.Log.Printf("reaper: stuck own job %d (%s) on %q pages %d/%d age %s — cancel %v, found %v",
			d.c.job.ID, NormalizeSpoolDocument(d.c.job.Document), d.c.printer,
			d.c.job.PagesPrinted, d.c.job.TotalPages,
			now.Sub(d.c.job.Submitted).Round(time.Second), cancelled, found)
		if cancelled || !found {
			a.reapMu.Lock()
			delete(a.reapAttempts, d.key)
			a.reapMu.Unlock()
		}
	}
}

// sameFaults do fault-yaad map barabar hain kya (disk write sirf
// badlav par ho, har scan par nahi).
func sameFaults(a, b map[string]time.Time) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || !bv.Equal(v) {
			return false
		}
	}
	return true
}

// persistFaults fault yaad disk par likhta hai (purani pad chuki
// yaad saath mein saaf). prnMu pakde bina bulana hai.
func (a *Agent) persistFaults() {
	a.prnMu.Lock()
	out := make(map[string]time.Time, len(a.prnFault))
	for k, v := range a.prnFault {
		if a.now().Sub(v) < printerFaultKeep {
			out[k] = v
		}
	}
	a.prnMu.Unlock()
	a.Store.SavePrinterFaults(out)
}

// notePrintActivity agent ke khud bheje print (test print /
// order document) ko flap-damping yaad mein darj karta hai.
// Bina iske chhota print 5s scan ke beech nikal jata tha,
// Busy kabhi scan mein aata hi nahi tha, aur sheet ke baad
// ka offline flicker bina damping ke Offline dikhta tha
// (Basit test 2026-12-23 14:35, v1.2.6).
func (a *Agent) notePrintActivity(name string) {
	if name == "" {
		return
	}
	a.prnMu.Lock()
	if a.prnFlap == nil {
		a.prnFlap = map[string]*PrinterFlapState{}
	}
	key := strings.ToLower(name)
	st := a.prnFlap[key]
	if st == nil {
		st = &PrinterFlapState{}
		a.prnFlap[key] = st
	}
	NotePrintActivity(st, a.now())
	a.prnMu.Unlock()
}

// withGonePrinters taaza list mein woh printer kuch der Offline
// bankar jodta hai jo pichli list mein the par is scan mein
// gayab hain (disconnect par kuch printer enumeration se hat
// jate hain — owner ko disconnect ki khabar milni chahiye).
// printerGoneKeep ke baad woh list se hat jata hai: jo printer
// computer par hai hi nahi woh dashboard par nahi dikhega.
// deleted (owner ne Windows se delete kiye, pending-deletion
// bit wale) printer ka tombstone banta hi nahi — woh isi scan
// se gayab, aur uski fault/flap yaad bhi saaf. prnMu pakda
// hua hai.
//
// Ek chhoot lazmi hai: print ke turant baad Canon kabhi-kabhi
// enumeration se hi kuch second gayab ho jata hai (USB/WSD
// status monitor dobara judta hai). Woh gayabgi pehle damping
// se guzre bina seedha Offline bankar jati thi — flap ka dusra
// raasta. Ab gayab printer bhi wahi DampPrinterFlap se guzarta
// hai: haal ka print ho aur gayabgi hold se kam ho to pichli
// Ready/Busy hi rahegi; idle gayabgi (asal disconnect) foran
// Offline, aur sustained gayabgi hold ke baad pakka Offline.
func (a *Agent) withGonePrinters(fresh []Printer, curPrn string, deleted map[string]bool) []Printer {
	if a.prnGone == nil {
		a.prnGone = map[string]time.Time{}
	}
	// Delete kiya printer: tombstone/fault/flap yaad sab saaf,
	// taaki woh kisi raaste se list mein wapas na aaye. Wahi
	// naam ka printer owner phir install kare toh taaza scan
	// use naya printer bankar layega.
	for key := range deleted {
		delete(a.prnGone, key)
		delete(a.prnFault, key)
		delete(a.prnFlap, key)
	}
	now := a.now()
	present := make(map[string]bool, len(fresh))
	for _, p := range fresh {
		present[strings.ToLower(p.Name)] = true
		if _, wasGone := a.prnGone[strings.ToLower(p.Name)]; wasGone {
			// Disconnect ke baad wapas dikha = asal maujoodgi ka
			// saboot; purani fault yaad mita do (taaza fault ho
			// to fetchPrinters is scan se phir nishan lagayega).
			delete(a.prnFault, strings.ToLower(p.Name))
		}
		delete(a.prnGone, strings.ToLower(p.Name)) // wapas aa gaya
	}
	out := fresh
	for _, prev := range a.prnCache {
		key := strings.ToLower(prev.Name)
		if present[key] || deleted[key] {
			continue
		}
		since, ok := a.prnGone[key]
		if !ok {
			since = now
			a.prnGone[key] = now
		}
		if now.Sub(since) >= printerGoneKeep {
			delete(a.prnGone, key)
			continue
		}
		gone := prev
		gone.Status = "offline"
		gone.Printing = false
		gone.JobPrinting = false
		gone.SoftError = false
		gone.Paused = false
		gone.QueueError = false
		gone.QueueCount = 0
		gone.IsDefault = false
		gone.CurrentOrderToken = ""
		gone.PaperStatus = "unknown"
		gone.AlertMessage = "Printer disconnected — switch it on and check its cable/Wi-Fi"
		if prev.Status == "ready" || prev.Status == "busy" || prev.Status == "error" ||
			prev.Status == "paper_jam" || prev.Status == "paper_out" {
			// Print ke baad ki arzi gayabgi flap ho sakti hai.
			// Pichli haalat Error/paper-flicker ho tab bhi
			// damping se guzro: Canon tail aksar pehle
			// Error/paper scan deti hai, phir enumeration se
			// gayab hoti hai — pehle wahi kram damping ko
			// bypass karke seedha Offline bhejta tha (v1.2.7).
			// Sach nahi chhupega: haal ka print na ho ya
			// gayabgi hold paar kare to DampPrinterFlap
			// Offline hi dega; paper fault khud pehle scan
			// mein foran dikh chuka hota hai.
			if a.prnFlap == nil {
				a.prnFlap = map[string]*PrinterFlapState{}
			}
			st := a.prnFlap[key]
			if st == nil {
				st = &PrinterFlapState{}
				a.prnFlap[key] = st
			}
			gone = DampPrinterFlap(st, gone, now,
				curPrn != "" && strings.EqualFold(prev.Name, curPrn))
			if gone.Status != "offline" {
				gone.IsDefault = prev.IsDefault
			}
		}
		out = append(out, gone)
	}
	return out
}

func (a *Agent) cachedPrinters() []Printer {
	a.prnMu.Lock()
	base := a.prnCache
	successAt := a.prnSuccessAt
	faults := make(map[string]time.Time, len(a.prnFault))
	for k, v := range a.prnFault {
		faults[k] = v
	}
	// Flap yaad ki copy: stale-scan wala Offline bhi damping
	// ke andar rahega (neeche), warna wohi raasta print ke
	// baad Offline leak karta tha.
	lastPrint := make(map[string]time.Time, len(a.prnFlap))
	for k, st := range a.prnFlap {
		if st != nil {
			lastPrint[k] = st.LastPrintAt
		}
	}
	a.prnMu.Unlock()
	a.mu.Lock()
	curToken, curPrn := a.currentToken, a.currentPrn
	a.mu.Unlock()
	out := make([]Printer, len(base))
	copy(out, base)
	// Safal scan purana = haalat ka pata nahi. Purani Ready/Busy
	// chipka kar kabhi mat bhejo (disconnect ke baad bhi Ready
	// wahi bug tha) — sab Offline, wajah ke saath. Taaza scan
	// aate hi asal haalat wapas.
	stale := len(out) > 0 &&
		(successAt.IsZero() || a.now().Sub(successAt) > printerStaleAfter)
	for i := range out {
		if stale && out[i].Status != "offline" {
			// Ek bandhi hui chhoot: haal mein print hua ho
			// aur scan usi ke baad atka/fail ho raha ho
			// (Canon driver sheet ke baad kuch der jawab
			// nahi deta) to ye stale-Offline wahi print-
			// baad wala flap hai — damping ko bypass karke
			// dashboard par Offline bhejta tha (v1.2.7).
			// Print activity ke recent-window + hold tak
			// Ready rakho (Busy nahi: taaza printing saboot
			// nahi hai); uske baad bhi scan na aaye to
			// Offline pakka. Bina haal ke print ke stale
			// Offline foran hi hai, jaisa pehle tha.
			lp := lastPrint[strings.ToLower(out[i].Name)]
			jobHere := curPrn != "" && strings.EqualFold(out[i].Name, curPrn)
			if (out[i].Status == "ready" || out[i].Status == "busy") &&
				(jobHere || (!lp.IsZero() &&
					a.now().Sub(lp) <= printerFlapRecentPrint+PrinterFlapHold)) {
				out[i].Status = "ready"
				out[i].Printing = false
				out[i].JobPrinting = false
				out[i].OfflineSinceAt = ""
				out[i].AlertMessage = ""
			} else {
				out[i].Status = "offline"
				out[i].Printing = false
				// Scan 30s se purana hai: offline pal wahi
				// purana scan hai, server/dashboard hold
				// iske upar nahi judega (v1.2.9 hisaab).
				if !successAt.IsZero() {
					out[i].OfflineSinceAt = successAt.UTC().Format(time.RFC3339)
				}
				out[i].AlertMessage = "Printer status is not updating — check the printer is switched on and connected"
			}
		}
		if at, ok := faults[strings.ToLower(out[i].Name)]; ok &&
			a.now().Sub(at) < printerFaultKeep {
			out[i].Faulted = true
		}
	}
	// Faulted printer Windows default ho aur dusra safe printer
	// maujood ho to default preference hata do — server routing
	// aur test selection dono asal Ready printer ko pehle rakhein,
	// ghost ko nahi. Akela printer ho to default jyon ka tyon.
	otherSafe := false
	for i := range out {
		if !out[i].Faulted && printerRoutable(out[i]) {
			otherSafe = true
			break
		}
	}
	if otherSafe {
		for i := range out {
			if out[i].Faulted {
				out[i].IsDefault = false
			}
		}
	}
	for i := range out {
		if curToken != "" && curPrn != "" && strings.EqualFold(out[i].Name, curPrn) {
			// Token sirf detail ke liye — Busy sirf asal
			// job-level printing par (Classify deta hai).
			// Order queue mein atka ho to Ready hi rahega.
			out[i].CurrentOrderToken = curToken
		}
	}
	return out
}

// printersWire wire par bhejne wali list hai. Scan kabhi safal na
// hua ho / aakhri scan fail ho aur cache khali ho to nil — caller
// printers field hi nahi bhejega (server purani list rakhega).
// Safal scan ke baad khali list asal khali hai, wahi jayegi.
func (a *Agent) printersWire() []Printer {
	list := a.printers()
	if len(list) > 0 {
		return list
	}
	a.prnMu.Lock()
	failed := a.prnScanFailed || a.prnSuccessAt.IsZero()
	a.prnMu.Unlock()
	if failed {
		return nil
	}
	return list
}

// TestPrint chhota test page READY printer par bhejta hai aur
// printer ka naam wapas deta hai. Har haalat mein saaf jawab:
//   - ready printer mile to order wala hi monitored raasta
//     (PrintPDF): apna job naam se pehchan kar dekhta hai,
//     Error/offline/paper-out sustained ho to apna job cancel
//     karke wajah ke saath fail (v1.2.0). Pehle SubmitPDF sirf
//     spool karke "sent" bol deta tha; job Error hokar queue
//     mein latka rehta, aage ke har job ko rokta aur printer
//     offline chala jata tha (Basit Canon G4080, 2026-12-23).
//     Job queue se bina fault nikle to success — owner page
//     aankh se dekhta hai, printed-proof ki sakhti order ke
//     liye hai, test page ke liye nahi.
//   - koi ready na ho to har printer ki wajah ke saath error,
//     busy printer par dobara job kabhi nahi bhejte.
func (a *Agent) TestPrint() (string, error) {
	// Paused agent par test print chal jata tha par order kabhi
	// nahi aata tha — owner ko lagta tha sab theek hai, order
	// chup-chaap atka rehta tha. Pehle resume, phir test.
	if a.Snapshot().Paused {
		return "", errors.New("Printing is paused in the Print Agent — orders will not print.\n\nPress \"Resume printing\" in the Print Agent, then press Test print again.")
	}
	if !a.testMu.TryLock() {
		return "", errors.New("A test print is already being sent — please wait a moment.")
	}
	defer a.testMu.Unlock()
	// Taaza status: cache kuch second purana ho sakta hai, owner ne abhi
	// printer on kiya ho to wahi dikhna chahiye. Spooler atka ho
	// to 4s baad cache se jawab (UI par "Sending…" dikh raha hai).
	printers := a.printersWait(4*time.Second, 2*time.Second)
	// Pages=1: test page ek hi sheet hai — monitor ka printed
	// saboot (in-queue proof-clear samet) isi expected count
	// par chalta hai, atka test job bhi Busy chipka nahi rahega.
	s := PrintSettings{Paper: "A4", Colour: true, Duplex: "single", Copies: 1, Pages: 1, Kind: "document"}
	p := ChooseReadyPrinter(printers, s)
	if p == nil {
		s.Colour = false
		p = ChooseReadyPrinter(printers, s)
	}
	if p == nil {
		return "", errors.New(noReadyPrinterMessage(printers))
	}
	file := filepath.Join(a.Store.Dir, "jobs", "test-page.pdf")
	if err := os.WriteFile(file, TestPagePDF(a.Snapshot().ShopName), 0o600); err != nil {
		return "", fmt.Errorf("Could not prepare the test page: %w", err)
	}
	defer os.Remove(file)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	// Test print bhi asal print hai: flap yaad mein darj karo,
	// warna sheet nikalte hi Canon ka offline flicker bina
	// damping ke dashboard/agent par Offline dikhta tha
	// (test print currentPrn set nahi karta, aur chhota page
	// 5s scan mein Busy dikhe bina nikal sakta hai).
	a.notePrintActivity(p.Name)
	a.setPrintingPrinter(p.Name)
	printErr := a.Platform.PrintPDF(ctx, file, p.Name, s)
	a.setPrintingPrinter("")
	if err := printErr; err != nil {
		// Job queue se bina fault nikla, sirf printed-proof
		// nahi mila: test page ke liye ye success hai (owner
		// page dekh lega), atka job peeche nahi chhoda gaya.
		var pe *PrintError
		if errors.As(err, &pe) && pe.Uncertain && strings.Contains(pe.Msg, "without proof") {
			a.notePrintActivity(p.Name) // page gaya: baad ka flicker flap hai
			a.clearPrinterFault(p.Name)
			a.Log.Printf("test print sent to %s (queue se nikla, proof nahi mila)", p.Name)
			a.setStatus(func(s *Status) { s.LastError = "" })
			return p.Name, nil
		}
		return "", fmt.Errorf("Test print failed on %s: %s\n\nThe stuck test job was cancelled so it cannot block your orders. Check the printer display, paper (A4 plain in the rear tray) and ink, clear any old jobs in the Windows print queue, then press Test print again.", p.Name, err.Error())
	}
	a.notePrintActivity(p.Name) // sheet ke baad ka flicker flap hai, Offline nahi
	a.clearPrinterFault(p.Name) // asal print = maujoodgi saabit
	a.Log.Printf("test print sent to %s", p.Name)
	a.setStatus(func(s *Status) { s.LastError = "" }) // safal print: purani wajah saaf
	return p.Name, nil
}

// noReadyPrinterMessage: koi ready printer na ho to owner ko
// har printer ki haalat + kya karna hai, ek saaf message mein.
func noReadyPrinterMessage(printers []Printer) string {
	if len(printers) == 0 {
		return "No printer found on this computer.\n\nConnect a printer, switch it on, then press Test print again."
	}
	var b strings.Builder
	// Header mein "No ready printer" nahi: Ready printer queue
	// atki hone par bhi test print roka jata hai, aur line mein
	// uski asal wajah (Ready + queue / paused / offline) aati hai.
	b.WriteString("Test print was not sent.\n")
	for _, p := range printers {
		fmt.Fprintf(&b, "\n• %s — %s", p.Name, PrinterStatusReason(p))
	}
	b.WriteString("\n\nFix the printer above, then press Test print again.")
	return b.String()
}

// Run main loop: heartbeat alag goroutine mein (lambe print ke
// beech bhi har 2s lease renew), poll/print is loop mein.
// Stop() se band.
func (a *Agent) Run() {
	defer close(a.stopped)
	a.recoverPending()
	hbDone := make(chan struct{})
	go func() {
		defer close(hbDone)
		a.heartbeatLoop()
	}()
	defer func() { <-hbDone }()
	// Network call heartbeat/poll ko na roke — background mein.
	go a.refreshStatus()

	backoff := time.Second
	for {
		select {
		case <-a.stop:
			return
		default:
		}
		if !a.Snapshot().Paired || a.Snapshot().Paused {
			// Paused/unpaired: claim bilkul nahi. Heartbeat goroutine
			// dashboard ko printer status deta rehta hai.
			a.sleep(500 * time.Millisecond)
			continue
		}
		delay, err := a.cycle()
		if errors.Is(err, ErrRevoked) {
			a.revoked()
			continue
		}
		if err != nil {
			a.Log.Printf("cycle: %v", err)
			msg := "No internet / server unreachable. Retrying…"
			if IsUnauthorized(err) {
				// Arzi 401: paired hi raho, token rakho, backoff
				// retry — pairing screen kabhi nahi.
				msg = unauthorizedStatusMsg
			}
			a.setStatus(func(s *Status) {
				s.Connected = false
				s.LastError = msg
			})
			a.sleep(backoff)
			// Cap 10s: server wapas aate hi order zyada der na
			// ruke (heartbeat alag chalta hai, dashboard online
			// dikhta rehta hai — lamba backoff chhupa intezaar
			// ban jata tha). Low-end par 10s mein 1 request halki hai.
			if backoff < 10*time.Second {
				backoff *= 2
			}
			continue
		}
		backoff = time.Second
		go a.maybeUpdate() // update check/download poll ko kabhi na roke
		if delay > 0 {
			a.sleep(delay)
		}
	}
}

func (a *Agent) Stop() {
	select {
	case <-a.stop:
	default:
		close(a.stop)
	}
	// Print/network atka ho to Exit par process latka na rahe
	// (mutex pakda rehta, dobara khulne par "already running" aata).
	select {
	case <-a.stopped:
	case <-time.After(3 * time.Second):
	}
}

func (a *Agent) sleep(d time.Duration) {
	select {
	case <-a.stop:
	case <-time.After(d):
	}
}

// refreshStatus start par ek baar: shop/computer naam + intervals
// taaza, revoked token turant pakda jaye. Network fail = chup;
// arzi 401 = paired raho, wajah status mein, heartbeat/poll retry
// karte rahenge.
func (a *Agent) refreshStatus() {
	token := a.getToken()
	if token == "" {
		return
	}
	res, err := a.API.Status(token)
	if errors.Is(err, ErrRevoked) {
		a.revoked()
		return
	}
	if IsUnauthorized(err) {
		a.Log.Printf("status check unauthorized (not revoked) — staying paired, retrying")
		a.setStatus(func(s *Status) {
			s.Connected = false
			s.LastError = unauthorizedStatusMsg
		})
		return
	}
	if err != nil {
		return
	}
	a.applyIntervals(res.HeartbeatSeconds, res.PollSeconds)
	cfg := a.Store.Config()
	if res.ShopName != "" {
		cfg.ShopName = res.ShopName
	}
	if res.ComputerName != "" {
		cfg.ComputerName = res.ComputerName
	}
	if res.ComputerID != "" {
		cfg.ComputerID = res.ComputerID
	}
	a.Store.SaveConfig(cfg)
	a.setStatus(func(s *Status) {
		s.ShopName = cfg.ShopName
		s.ComputerName = cfg.ComputerName
		s.Connected = true
		clearRetryStatus(s)
	})
}

// heartbeatLoop har heartbeatSeconds (2s) heartbeat bhejta hai —
// print chal raha ho tab bhi, currentJob ke saath lease renew.
// heartbeatLoop fixed period ticker par chalta hai: period
// heartbeat call ki lambai se nahi badhta (pehle call + sleep tha,
// slow network par period dugna ho jata tha). Interval badle to
// ticker reset ho jata hai.
func (a *Agent) heartbeatLoop() {
	a.heartbeat()
	for {
		// Print chal raha ho toh 2s heartbeat: Busy/queue har
		// sheet par live. Idle par purana 5s+ low-end hisaab.
		hb, _ := a.intervals()
		a.mu.Lock()
		if a.current != nil && hb > 2 {
			hb = 2
		}
		a.mu.Unlock()
		timer := time.NewTimer(time.Duration(hb) * time.Second)
		select {
		case <-a.stop:
			timer.Stop()
			return
		case <-a.hbWake:
			timer.Stop()
		case <-timer.C:
		}
		a.heartbeat()
	}
}

// noteCancelledJobs heartbeat ke cancel signal sambhalta hai:
// job yaad rakho (aage ka document/download ke baad bhi nahi
// chhapega) aur wahi job abhi chhap raha ho toh print ctx
// cancel karo — platform apna spool job cancel karke wapas
// ayega. ClaimId mile toh wahi claim ruke; claimId khali ho
// toh orderId hi kaafi hai (owner ne order band kiya hai).
func (a *Agent) noteCancelledJobs(list []CancelledJob) {
	if len(list) == 0 {
		return
	}
	a.mu.Lock()
	if a.cancelledJobs == nil {
		a.cancelledJobs = map[string]string{}
	}
	if len(a.cancelledJobs) > 200 {
		a.cancelledJobs = map[string]string{} // purane signal saaf, naye rahenge
	}
	var cancel context.CancelFunc
	cancelledToken := ""
	for _, cj := range list {
		if cj.OrderID == "" {
			continue
		}
		a.cancelledJobs[cj.OrderID] = cj.ClaimID
		if a.current != nil && a.current.OrderID == cj.OrderID &&
			(cj.ClaimID == "" || cj.ClaimID == a.current.ClaimID) {
			a.printStopCancelled = true
			cancel = a.printCancel
			cancelledToken = cj.Token
		}
	}
	a.mu.Unlock()
	if cancelledToken != "" {
		a.Log.Printf("job %s cancelled by owner — print rok rahe hain", cancelledToken)
	}
	if cancel != nil {
		cancel()
	}
}

// jobCancelled batata hai ye order owner-cancel ho chuka hai
// (heartbeat signal se). ClaimId alag ho toh naya claim hai —
// purana cancel use nahi rokega.
func (a *Agent) jobCancelled(orderID, claimID string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	cj, ok := a.cancelledJobs[orderID]
	return ok && (cj == "" || cj == claimID)
}

func (a *Agent) heartbeat() {
	token := a.getToken()
	if token == "" {
		return
	}
	// Print ke dauraan taaza scan ka chhota intezaar: warna
	// heartbeat purani cache bhejta tha aur Busy/queue ek
	// poora cycle (5-10s) peeche rehta tha.
	a.mu.Lock()
	printing := a.current != nil
	a.mu.Unlock()
	var printers []Printer
	if printing {
		printers = a.printersWait(1500*time.Millisecond, 500*time.Millisecond)
	} else {
		printers = a.printers()
	}
	a.setStatus(func(s *Status) { s.Printers = printers })
	send := a.printersWire()
	paused := a.Snapshot().Paused
	if paused && send != nil {
		// Paused computer ko server suitable na samjhe (warna owner
		// alert bhi nahi jayega aur order yahin atka lagega):
		// ready printers Paused flag + wajah ke saath jate hain,
		// status Ready hi rehta hai (locked rule: Busy sirf asal
		// printing par — purana busy+alert wala ishara server
		// Ready mein badal deta tha aur paused haalat dashboard
		// par chhup jati thi, order chup-chaap atka rehta tha).
		// Fault wali haalat (jam/paper-out) jyon ki tyon rehti hai.
		send = make([]Printer, len(printers))
		copy(send, printers)
		for i := range send {
			if send[i].Status == "ready" {
				send[i].Paused = true
				send[i].AlertMessage = "Printing paused on this computer"
			}
		}
	}
	a.mu.Lock()
	var cur *CurrentJob
	if a.current != nil {
		cp := *a.current
		cur = &cp
	}
	a.mu.Unlock()
	// name kabhi nahi jata (dashboard rename overwrite na ho);
	// paused computer-level jata hai.
	res, err := a.API.Heartbeat(token, send, a.Platform.OSName(), paused, cur)
	if errors.Is(err, ErrRevoked) {
		a.revoked()
		return
	}
	if err == nil && res != nil {
		a.applyIntervals(res.HeartbeatSeconds, res.PollSeconds)
		// Owner-cancel signal: chal raha print turant ruke.
		a.noteCancelledJobs(res.CancelledJobs)
	}
	a.setStatus(func(s *Status) {
		s.Connected = err == nil
		if err == nil {
			clearRetryStatus(s)
		} else if IsUnauthorized(err) {
			// Arzi 401: token/pairing zinda, sirf reconnecting.
			s.LastError = unauthorizedStatusMsg
		}
	})
}

// cycle ek poll round: nextJob lao, job mile to poora print karo.
// Return delay = agle poll se pehle kitna rukein.
func (a *Agent) cycle() (time.Duration, error) {
	token := a.getToken()
	if token == "" || a.Snapshot().Paused {
		return 500 * time.Millisecond, nil
	}
	// Claim gate: auto-update chal raha ho to naya claim bilkul
	// nahi (installer agent band karega, beech print na atke).
	// claiming flag nextJob call se pehle lagta hai taaki update
	// gate aur claim ke beech race na ho.
	a.mu.Lock()
	if a.updating {
		a.mu.Unlock()
		return 2 * time.Second, nil
	}
	a.claiming = true
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		a.claiming = false
		a.mu.Unlock()
	}()
	_, poll := a.intervals()
	printers := a.printers()
	a.setStatus(func(s *Status) { s.Printers = printers })
	res, err := a.API.NextJob(token, a.printersWire())
	if err != nil {
		return 0, err
	}
	a.setStatus(func(s *Status) {
		s.Connected = true
		clearRetryStatus(s)
	})
	if res.Job == nil {
		wait := res.RetryAfterSeconds
		if wait <= 0 {
			wait = poll
		}
		return time.Duration(clamp(wait, 1, 10)) * time.Second, nil
	}
	return a.processJob(token, res.Job)
}

func (a *Agent) setCurrent(job *Job, printer string) {
	a.mu.Lock()
	if job == nil {
		a.current = nil
		a.currentToken = ""
		a.currentPrn = ""
		a.status.CurrentOrder = ""
	} else {
		a.current = &CurrentJob{OrderID: job.OrderID, ClaimID: job.ClaimID}
		a.currentToken = job.Token
		a.currentPrn = printer
		a.status.CurrentOrder = job.Token
	}
	a.mu.Unlock()
}

// setPrintingPrinter asal print (PrintPDF) ke dauraan wala
// printer darj karta hai — flap damping ki tail-ghadi sirf
// isi pal rukti hai. Print khatm hote hi "" karke chhodo,
// taaki uske baad ki sustained offline tail hold ke baad
// pakka Offline dikhe.
func (a *Agent) setPrintingPrinter(printer string) {
	a.mu.Lock()
	a.printingPrn = printer
	a.mu.Unlock()
	// Print shuru/khatm: Busy/queue dashboard par turant jaye,
	// agle 5s heartbeat ka intezaar nahi (Basit 2026-12-25:
	// queue har sheet ke baad live update nahi hota tha).
	a.wakeHeartbeat()
}

// wakeHeartbeat heartbeat loop ko abhi ek heartbeat bhejne ko
// kehta hai (non-blocking; ek wake pehle se pending ho toh wahi
// kaafi hai).
func (a *Agent) wakeHeartbeat() {
	if a.hbWake == nil {
		return
	}
	select {
	case a.hbWake <- struct{}{}:
	default:
	}
}

func (a *Agent) setCurrentPrinter(printer string) {
	a.mu.Lock()
	a.currentPrn = printer
	a.mu.Unlock()
	// Order is printer par gaya: flap ghadi yahin se taaza.
	// Bahut chhota job scan ke beech nikal jaye tab bhi sheet
	// ke baad ka offline flicker damp hoga.
	a.notePrintActivity(printer)
}

// hashFile document file ki asal pehchan (SHA-256) deta hai.
// Journal mein chhape document ka hash rehta hai taaki claim
// retry par index/order badal jaye tab bhi wahi document
// dobara na chhape aur dusra skip na ho.
func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func docFileName(orderID string, index int) string {
	// File naam order se bandha hai: crash ke baad bachi purani
	// file (size mil jaye to) naye order mein kabhi na chhape —
	// ek customer ka document dusre ke order mein jaana sabse
	// badi galti hogi.
	return fmt.Sprintf("EaseMyPrints-%s-doc%d.pdf", sanitize(orderID), index)
}

// processJob ek claimed order ke documents index order mein chhapta
// hai: server-assigned printer, exact settings, har doc ke baad
// jobProgress, sab ke baad jobDone. Fail par jobFailed (+cooldown
// taaki wahi job turant reclaim karke alert-spam/loop na ho —
// dusra computer is beech le sakta hai), pause/stop par releaseJob,
// 409 par turant roko + local file delete.
func (a *Agent) processJob(token string, job *Job) (time.Duration, error) {
	_, poll := a.intervals()
	pollDelay := time.Duration(poll) * time.Second
	if job.OrderID == "" || job.ClaimID == "" {
		a.Log.Printf("nextJob: job without orderId/claimId — ignoring")
		return pollDelay, nil
	}
	a.setCurrent(job, "")
	defer a.setCurrent(nil, "")

	rec := a.Store.Job(job.OrderID)
	if rec == nil {
		rec = &JobRecord{JobID: job.OrderID, OrderID: job.OrderID, CurrentDoc: -1, UncertainDoc: -1}
	}
	rec.OrderID = job.OrderID
	rec.JobID = job.OrderID
	rec.OrderToken = job.Token
	rec.ClaimID = job.ClaimID

	// Server ko pata docsDone + printed flags + local journal (print
	// ho gaya tha, progress shayad nahi gaya) — teeno ka union hi
	// "dobara kabhi nahi chhapega" set hai.
	serverDone := map[int]bool{}
	for _, i := range job.DocsDone {
		serverDone[i] = true
	}
	done := map[int]bool{}
	for i := range serverDone {
		done[i] = true
	}
	for _, d := range job.Documents {
		if d.Printed {
			done[d.Index] = true
			serverDone[d.Index] = true
		}
	}
	for _, i := range rec.DocsDone {
		done[i] = true
	}

	docs := make([]JobDocument, len(job.Documents))
	copy(docs, job.Documents)
	sort.Slice(docs, func(i, j int) bool { return docs[i].Index < docs[j].Index })

	save := func(state string) error {
		rec.State = state
		rec.DocsDone = sortedKeys(done)
		if err := a.Store.SetJob(*rec); err != nil {
			// Journal disk par nahi gaya: restart par duplicate
			// ka khatra hai, wajah log mein pakki rakho. Print
			// se pehle wala save fail ho toh caller print
			// shuru hi nahi karega.
			a.Log.Printf("journal save %s: %v", job.Token, err)
			return err
		}
		return nil
	}
	// waitingState pause/stop/disconnect par journal state:
	// uncertain document pending ho to state uncertain hi
	// rahegi, warna resume par woh bina owner-check hold ke
	// dobara chhap jayega.
	waitingState := func() string {
		if rec.UncertainDoc >= 0 && !done[rec.UncertainDoc] {
			return "uncertain"
		}
		return "waiting"
	}
	cleanupFiles := func() {
		for _, f := range rec.Files {
			a.cleanupFile(f)
		}
		rec.Files = nil
		if rec.File != "" {
			a.cleanupFile(rec.File)
			rec.File = ""
		}
		for _, d := range docs {
			a.cleanupFile(filepath.Join(a.Store.Dir, "jobs", docFileName(job.OrderID, d.Index)))
		}
	}
	// handleWaitInterrupted printer-ready wait ke beech aaye
	// owner-cancel / pause / revoke / stop ko wahi bandobast
	// deta hai jo document shuru karne se pehle wale checks
	// dete hain. handled=false matlab interrupted khali tha.
	handleWaitInterrupted := func(interrupted string, docIndex int) (time.Duration, error, bool) {
		switch interrupted {
		case "cancelled":
			cleanupFiles()
			save("closed")
			a.Log.Printf("job %s cancelled by owner — stopped while waiting for printer before doc %d, files deleted", job.Token, docIndex)
			return 0, nil, true
		case "revoked":
			save(waitingState())
			a.Log.Printf("job %s stopped while waiting for printer: computer disconnected/removed", job.Token)
			return pollDelay, nil, true
		case "paused":
			_ = a.API.ReleaseJob(token, job.OrderID, job.ClaimID)
			save(waitingState())
			a.Log.Printf("paused — released %s while waiting for printer before doc %d", job.Token, docIndex)
			return pollDelay, nil, true
		case "stopped":
			_ = a.API.ReleaseJob(token, job.OrderID, job.ClaimID)
			save(waitingState())
			return 0, nil, true
		}
		return 0, nil, false
	}

	// Owner-cancel signal pehle se aa chuka hai: kuch mat chhapo,
	// server ko kuch mat bhejo, local file saaf karke band karo.
	if a.jobCancelled(job.OrderID, job.ClaimID) {
		cleanupFiles()
		save("closed")
		a.Log.Printf("job %s cancelled by owner — stopped, files deleted", job.Token)
		return 0, nil
	}

	// Owner ne "Print again" dabaya hai (copy nahi nikli, owner
	// ne printer dekh liya hai): uncertain journal + cooldown
	// saaf, turant print — 5-minute hold ka wait nahi. Sirf
	// uncertain ke BAAD wala ownerRetryAt chalega, purana stamp
	// naye uncertain ko saaf nahi karega (duplicate band).
	if job.OwnerRetryAt != "" && rec.State == "uncertain" {
		retryAt, rerr := time.Parse(time.RFC3339, job.OwnerRetryAt)
		uncertainAt, uerr := time.Parse(time.RFC3339, rec.UncertainAt)
		if rerr == nil && (uerr != nil || retryAt.After(uncertainAt)) {
			if rec.UncertainDoc >= 0 {
				delete(rec.Submissions, rec.UncertainDoc)
			} else {
				rec.Submissions = nil
			}
			rec.UncertainDoc = -1
			rec.UncertainAt = ""
			rec.UncertainHash = ""
			a.clearCooldown(job.OrderID)
			save("claimed")
			a.Log.Printf("job %s owner Print again — uncertain saaf, turant print hoga", job.Token)
		}
	}

	// Cooldown/uncertain-hold ke dauraan claim mile to bina
	// download/print release karo (hash jaanch ke liye har poll
	// par file download karna bekaar hai). Done state isse
	// bahar hai: jobDone retry cooldown se nahi rukegi.
	if rec.State != "done" && a.cooldownActive(job.OrderID) {
		if err := a.API.ReleaseJob(token, job.OrderID, job.ClaimID); errors.Is(err, ErrRevoked) {
			return 0, err
		}
		return pollDelay, nil
	}

	// Hash journal maujood ho (is order ka koi document is
	// computer par chhap chuka hai) to done set index se nahi,
	// document ki asal pehchan (file hash) se banta hai. Claim
	// retry par index/order badal jaye to index-bharosa chhape
	// document ko dobara chhapta aur dusre ko skip kar deta
	// tha (duplicate + gayab, 2026-12-23). Hash mile wala
	// document kabhi dobara nahi; hash na mile wala lazmi
	// chhapega, server index use done bole tab bhi (server ke
	// extra done sirf utne mane jate hain jitne is computer ke
	// print se zyada hon — dusre computer ke print).
	docHashes := map[int]string{}
	uncertainPresent := false
	if len(rec.DocHashes) > 0 {
		res, failIdx, herr := a.resolveDoneByHash(token, job, rec, docs, serverDone)
		if herr != nil {
			if errors.Is(herr, ErrRevoked) {
				return 0, herr
			}
			if IsConflict(herr) || a.jobCancelled(job.OrderID, job.ClaimID) {
				cleanupFiles()
				save("closed")
				a.Log.Printf("job %s closed by owner (hash jaanch download) — stopped, files deleted", job.Token)
				return 0, nil
			}
			return a.failJob(token, job, rec, save, cleanupFiles, failIdx, nil, false,
				"Could not download the print file: "+herr.Error())
		}
		done = res.done
		docHashes = res.hashes
		uncertainPresent = res.uncertainPresent
		// Hash se mile document ka index journal mein taaza
		// rakho (order badla ho to pehchan naye index par).
		if rec.DocHashes == nil {
			rec.DocHashes = map[int]string{}
		}
		for idx := range done {
			if h, ok := docHashes[idx]; ok {
				rec.DocHashes[idx] = h
			}
		}
	}

	// Pehle poora print ho chuka (jobDone server tak nahi gaya tha):
	// dobara kuch mat chhapo, sirf jobDone phir bhejo (idempotent).
	// Hash jaanch mein koi document adhoora nikle to ye raasta
	// nahi — loop mein woh document lazmi chhapega.
	allDone := len(docs) > 0
	for _, d := range docs {
		if !done[d.Index] {
			allDone = false
		}
	}
	if rec.State == "done" && allDone {
		err := a.finishJob(token, job, rec, done)
		cleanupFiles()
		save("done")
		if errors.Is(err, ErrRevoked) {
			return 0, err
		}
		if IsDocsIncomplete(err) {
			// Progress sync ke baad bhi adhoora: job band nahi
			// hai, journal done rakho — agla poll phir sync
			// karega, dobara print kabhi nahi.
			a.Log.Printf("jobDone %s: docs_incomplete — progress sync phir koshish hogi", job.Token)
			return pollDelay, nil
		}
		if IsConflict(err) {
			save("closed")
			return 0, nil
		}
		if err != nil {
			return pollDelay, err
		}
		return 0, nil
	}

	// Uncertain document: aadha/poora print ho sakta hai.
	// jobFailed se owner ko alert, phir claim chhodte raho —
	// woh document khud dobara kabhi nahi chhapega.
	if rec.State == "uncertain" && rec.UncertainDoc >= 0 &&
		(!done[rec.UncertainDoc] || uncertainPresent) {
		// Uncertain document khud kabhi dobara nahi chhapega —
		// hold khatm hone par bhi nahi (Basit 2026-12-25: 5
		// sheets ke badle continuous print; purana gate hold
		// ke baad uncertain saaf karke wahi document phir
		// chhap deta tha, aur confirmation har baar miss ho
		// toh ye chalta hi rehta tha). Sirf owner ka Print
		// again (upar OwnerRetryAt) ya cancel ise kholega.
		// Server ko uncertain jobFailed phir bhejo taaki
		// owner-check pakka lage, phir claim chhod do.
		reason := fmt.Sprintf("Printing of order %s could not be confirmed. Please check the printer for partial or complete copies — printing will not resume by itself, so the same copy never prints twice. If the copy is out, tap Print done; if not, tap Print again.", job.Token)
		if a.cooldownActive(job.OrderID) {
			_ = a.API.ReleaseJob(token, job.OrderID, job.ClaimID)
		} else {
			a.setCooldown(job.OrderID, a.uncertainHold)
			if err := a.API.JobFailed(token, job.OrderID, job.ClaimID, reason, nil, rec.UncertainDoc, true); err != nil {
				if errors.Is(err, ErrRevoked) {
					return 0, err
				}
				a.Log.Printf("jobFailed (uncertain) %s: %v", job.Token, err)
			}
			a.setStatus(func(s *Status) { s.LastError = reason })
		}
		save("uncertain")
		return pollDelay, nil
	}

	// Fail cooldown: wahi order turant reclaim hua hai — bina alert
	// chhod do (dusra computer le sakta hai), loop/alert-spam nahi.
	if a.cooldownActive(job.OrderID) {
		if err := a.API.ReleaseJob(token, job.OrderID, job.ClaimID); errors.Is(err, ErrRevoked) {
			return 0, err
		}
		return pollDelay, nil
	}

	save("claimed")
	printersUsed := []string{}
	seenPrinter := map[string]bool{}
	// firstUncertain: is cycle mein print confirm na hua pehla
	// document. Loop wahi nahi rukega — baaki documents lazmi
	// chhapenge, uncertain sirf owner-check hold ke baad retry
	// hoga. Pehle loop yahin ruk jata tha: wahi document hold
	// ke baad dobara (duplicate) aur baaki kabhi nahi (gayab).
	type uncertainDoc struct {
		index  int
		reason string
		pages  *int
		count  int
	}
	var firstUncertain *uncertainDoc
	seenChunk := map[string]bool{}

	for _, doc := range docs {
		// Wahi chunk payload mein do baar aa jaye toh dusri
		// baar bilkul nahi chhapega (poora chunk dobara =
		// saari sheets dobara).
		if doc.ChunkID != "" {
			if seenChunk[doc.ChunkID] {
				a.Log.Printf("job %s doc %d: duplicate chunk %s payload mein — skip, dobara print nahi", job.Token, doc.Index, doc.ChunkID)
				continue
			}
			seenChunk[doc.ChunkID] = true
		}
		if done[doc.Index] {
			// Local print ho chuka par server ko progress nahi gaya
			// tha — ab bhej do taaki server docsDone poora ho.
			if !serverDone[doc.Index] {
				if _, err := a.API.JobProgressDoc(token, job.OrderID, job.ClaimID, doc); err != nil {
					if errors.Is(err, ErrRevoked) {
						return 0, err
					}
					if IsConflict(err) {
						cleanupFiles()
						save("closed")
						a.Log.Printf("job %s closed by owner (409) — stopped", job.Token)
						return 0, nil
					}
					a.Log.Printf("jobProgress sync %s doc %d: %v (will retry)", job.Token, doc.Index, err)
				} else {
					serverDone[doc.Index] = true
				}
			}
			a.cleanupFile(filepath.Join(a.Store.Dir, "jobs", docFileName(job.OrderID, doc.Index)))
			continue
		}

		// Owner-cancel beech job mein (heartbeat signal): aage
		// ka document bilkul nahi chhapega, server ko kuch nahi
		// jayega, local file saaf.
		if a.jobCancelled(job.OrderID, job.ClaimID) {
			cleanupFiles()
			save("closed")
			a.Log.Printf("job %s cancelled by owner — stopped before doc %d, files deleted", job.Token, doc.Index)
			return 0, nil
		}
		// Revoked/disconnect beech job mein: aage ka document
		// bilkul nahi chhapega. Token gaya hai, server ko kuch
		// bhejna mumkin nahi — journal jyon ka tyon rahega.
		if !a.Snapshot().Paired {
			save(waitingState())
			a.Log.Printf("job %s stopped: computer disconnected/removed", job.Token)
			return pollDelay, nil
		}
		// Pause/stop: current document shuru karne se pehle claim
		// chhod do — docsDone server + journal dono mein surakshit.
		select {
		case <-a.stop:
			_ = a.API.ReleaseJob(token, job.OrderID, job.ClaimID)
			save(waitingState())
			return 0, nil
		default:
		}
		if a.Snapshot().Paused {
			_ = a.API.ReleaseJob(token, job.OrderID, job.ClaimID)
			save(waitingState())
			a.Log.Printf("paused — released %s before doc %d", job.Token, doc.Index)
			return pollDelay, nil
		}

		printerName := strings.TrimSpace(doc.Printer.Name)
		if printerName == "" {
			return a.failJob(token, job, rec, save, cleanupFiles, doc.Index, nil, false,
				"Server did not assign a printer for this document.")
		}
		// Server-assigned printer abhi bhi maujood + theek hai?
		// Unsafe ho (offline/error/atki queue/paused/gayab) ya
		// haal mein faulted raha ho (ghost driver queue saaf
		// hote hi Ready-clean dikhta hai) aur dusra safe printer
		// is document ko chhap sakta ho to order wahi jayega —
		// test print wala hi safe rule (ChoosePrinter). Assigned
		// sirf faulted ho aur alternative na ho to wahi chalega
		// (akela mauqa), safal print fault yaad mita dega.
		//
		// Order ke BEECH mein (kuch document chhap chuke) asal
		// problem par turant fail/reroute NAHI hoga: pehli sheet
		// ke baad Canon status/queue tail (apna hi PRINTING+Error
		// job) 2s recheck se zyada der Error/stuck dikhata hai,
		// aur v1.2.3 mein dusra document submit hi nahi hota
		// tha — turant error alert, queue khali, sheet gayab
		// (Basit 2026-12-23 13:44). Saaf safe alternative ho to
		// wahi jayega; sirf faulted ghost ho ya koi alternative
		// na ho to printer ke Ready hone ka intezaar hoga
		// (waitPrinterReady), hadd ke baad hi reroute/fail.
		// Pehle document par purana turant-fail/reroute hi
		// rahega: order shuru hote waqt asal fault par owner
		// ko alert turant milna chahiye, ghost se bhi bachein.
		if reason := a.printerProblem(printerName); reason != "" || a.printerFaulted(printerName) {
			altP := a.safeAlternativePrinter(printerName, doc.Settings.ToPrintSettings(), reason != "")
			// midOrder sirf done se nahi: pehla document sheet
			// nikalne ke baad bhi uncertain classify ho sakta
			// hai (saboot nahi mila), tab done khali rehta hai
			// aur dusra document gate par turant fail ho jata
			// tha — wait/release kabhi chalta hi nahi tha.
			midOrder := len(done) > 0 || firstUncertain != nil
			switch {
			case altP != nil && (reason == "" || !altP.Faulted || !midOrder):
				a.Log.Printf("job %s doc %d: assigned printer %s safe nahi (%s), order safe printer %s par jayega",
					job.Token, doc.Index, printerName, reason, altP.Name)
				printerName = altP.Name
			case reason != "" && midOrder:
				a.Log.Printf("job %s doc %d: printer %s abhi ready nahi (%s) — order fail nahi hoga, printer ke ready hone ka intezaar hoga",
					job.Token, doc.Index, printerName, reason)
				res := a.waitPrinterReady(job, printerName, doc.Settings.ToPrintSettings())
				if delay, err, handled := handleWaitInterrupted(res.interrupted, doc.Index); handled {
					return delay, err
				}
				switch {
				case res.alt != "" && !res.altFaulted:
					a.Log.Printf("job %s doc %d: intezaar ke baad order safe printer %s par jayega",
						job.Token, doc.Index, res.alt)
					printerName = res.alt
				case res.reason != "" && firstUncertain == nil && transientPrinterKind(res.kind):
					// Printer hadd tak offline/stuck/error raha:
					// fail-alert nahi, queue-cancel ki salah
					// nahi. Claim chhodo; printer wapas
					// online/Ready hote hi bacha document khud
					// dobara jayega, chhapa document journal/
					// hash se dobara kabhi nahi chhapega.
					return a.releaseForPrinterRetry(token, job, rec, save, cleanupFiles, waitingState, printerName, res.reason)
				case res.alt != "":
					a.Log.Printf("job %s doc %d: intezaar ke baad order safe printer %s par jayega",
						job.Token, doc.Index, res.alt)
					printerName = res.alt
				case res.reason != "":
					return a.failJob(token, job, rec, save, cleanupFiles, doc.Index, nil, false, res.reason)
				}
			case reason != "":
				return a.failJob(token, job, rec, save, cleanupFiles, doc.Index, nil, false, reason)
			}
		}
		if !seenPrinter[printerName] {
			seenPrinter[printerName] = true
			printersUsed = append(printersUsed, printerName)
		}
		a.setCurrentPrinter(printerName)
		rec.Printer = printerName

		file := filepath.Join(a.Store.Dir, "jobs", docFileName(job.OrderID, doc.Index))
		rec.File = file
		if !contains(rec.Files, file) {
			rec.Files = append(rec.Files, file)
		}
		if !a.fileReady(file, doc.FileSize) {
			if err := a.downloadDoc(token, job, doc, file); err != nil {
				if errors.Is(err, ErrRevoked) {
					return 0, err
				}
				if IsConflict(err) || a.jobCancelled(job.OrderID, job.ClaimID) {
					cleanupFiles()
					save("closed")
					a.Log.Printf("job %s closed by owner (download) — stopped, files deleted", job.Token)
					return 0, nil
				}
				return a.failJob(token, job, rec, save, cleanupFiles, doc.Index, nil, false,
					"Could not download the print file: "+err.Error())
			}
		}
		// Download ke beech owner-cancel aaya ho toh print shuru
		// hi mat karo.
		if a.jobCancelled(job.OrderID, job.ClaimID) {
			cleanupFiles()
			save("closed")
			a.Log.Printf("job %s cancelled by owner — stopped before printing doc %d, files deleted", job.Token, doc.Index)
			return 0, nil
		}

		// Document ki asal pehchan (hash) print se pehle pakdo:
		// safal print par journal mein jayegi (dobara kabhi
		// nahi), uncertain par hold ki pehchan banegi.
		fileHash := docHashes[doc.Index]
		if fileHash == "" {
			if h, herr := hashFile(file); herr == nil {
				fileHash = h
				docHashes[doc.Index] = h
			} else {
				a.Log.Printf("hash %s doc %d: %v", job.Token, doc.Index, herr)
			}
		}

		// Print se PEHLE journal: crash ho to restart par ye doc
		// uncertain hoga, chup-chaap dobara nahi chhapega.
		// Submission hadd: ye document pehle hi 3 baar spooler
		// ko ja chuka hai aur confirm nahi hua — khud dobara
		// kabhi nahi. Owner-check: copy nikli ho toh Print
		// done, na nikli ho toh Print again (woh hadd saaf
		// kar deta hai). Continuous print ka aakhri band.
		if rec.Submissions[doc.Index] >= 3 {
			return a.failJob(token, job, rec, save, cleanupFiles, doc.Index, nil, true,
				fmt.Sprintf("Printing of order %s could not be confirmed after repeated attempts. Please check the printer for copies — printing has stopped so the same copy never prints again. If the copy is out, tap Print done; if not, tap Print again.", job.Token))
		}
		rec.CurrentDoc = doc.Index
		if err := save("printing"); err != nil {
			// Journal disk par nahi gaya: print shuru karna
			// duplicate ka khatra hai — bina print fail.
			return a.failJob(token, job, rec, save, cleanupFiles, doc.Index, nil, false,
				"Print Agent could not save its print journal on this computer, so printing did not start. Please check disk space/permissions, then the order will print.")
		}
		settings := doc.Settings.ToPrintSettings()
		if strings.EqualFold(settings.Duplex, "double") {
			// Server 2+ page par hamesha double bhejta hai.
			// duplexlong sirf proven auto-duplex printer par:
			// manual-duplex Canon (G2010/G4080) driver status
			// window khol kar job latka deta hai, phir Error aur
			// printer offline (Basit test 2026-12-23). Proven
			// na ho to order fail/latka nahi — single-side
			// chhapta hai, kaam poora hota hai.
			for _, p := range a.printers() {
				if strings.EqualFold(p.Name, printerName) {
					settings.AutoDuplex = p.AutoDuplex
					break
				}
			}
			if !settings.AutoDuplex {
				settings.Duplex = "single"
				a.Log.Printf("job %s doc %d: %s proven auto-duplex nahi, double order single-side chhapega (manual-duplex par job latakta hai)", job.Token, doc.Index, printerName)
			}
		}
		// Print attempt loop: aam haalat mein ek hi attempt.
		// Sirf woh fail dobara submit hoga jisme pakka kuch
		// print nahi hua aur apna job queue mein bhi nahi hai
		// (RetrySafe submit-fail, ya NotPrinted gayab job —
		// printer pehli sheet ke baad offline ho gaya aur
		// dusra job queue se gayab ho gaya, print shuru hi
		// nahi hua tha). Dobara submit se pehle printer ke
		// Ready hone ka intezaar hoga; owner ko queue cancel
		// karne ki zaroorat nahi, bacha document khud jayega.
		// Uncertain/partial print kabhi turant dobara nahi —
		// duplicate ka khatra hai, woh hold/alert raaste par
		// hi rahega. Hadd 3 attempt, phir purana fail raasta.
		var err error
		var stopRevoked, stopCancelled bool
		for attempt := 1; ; attempt++ {
			// Print ctx: revoked/disconnect/owner-cancel milte hi
			// heartbeat/UI goroutine isse cancel karegi, platform
			// apna spool job cancel karke turant wapas ayega — loop
			// latka nahi. Ctx lagane ke pal cancel signal pehle se
			// aa chuka ho toh print shuru hi mat karo (race band).
			ctx, cancel := context.WithCancel(context.Background())
			a.mu.Lock()
			cancelledBeforePrint := false
			if cj, ok := a.cancelledJobs[job.OrderID]; ok &&
				(cj == "" || cj == job.ClaimID) {
				cancelledBeforePrint = true
			}
			a.printCancel = cancel
			a.printStopRevoked = false
			a.printStopCancelled = false
			a.mu.Unlock()
			if cancelledBeforePrint {
				cancel()
				rec.CurrentDoc = -1
				cleanupFiles()
				save("closed")
				a.Log.Printf("job %s cancelled by owner — stopped before printing doc %d, files deleted", job.Token, doc.Index)
				return 0, nil
			}
			// Har submission journal mein gin kar disk par:
			// reclaim/restart ke paar bhi hadd yaad rahegi.
			if rec.Submissions == nil {
				rec.Submissions = map[int]int{}
			}
			rec.Submissions[doc.Index]++
			rec.CurrentDoc = doc.Index
			if serr := save("printing"); serr != nil {
				cancel()
				return a.failJob(token, job, rec, save, cleanupFiles, doc.Index, nil, false,
					"Print Agent could not save its print journal on this computer, so printing did not start. Please check disk space/permissions, then the order will print.")
			}
			a.setPrintingPrinter(printerName)
			err = a.Platform.PrintPDF(ctx, file, printerName, settings)
			a.setPrintingPrinter("")
			a.mu.Lock()
			a.printCancel = nil
			stopRevoked = a.printStopRevoked
			stopCancelled = a.printStopCancelled
			a.mu.Unlock()
			cancel()
			rec.CurrentDoc = -1
			if err == nil || attempt >= 3 || stopCancelled ||
				a.jobCancelled(job.OrderID, job.ClaimID) || !a.Snapshot().Paired {
				break
			}
			pe := AsPrintError(err)
			if pe == nil || pe.PagesPrinted > 0 || (pe.Uncertain && !pe.NotPrinted) || !(pe.RetrySafe || pe.NotPrinted) {
				break
			}
			a.Log.Printf("job %s doc %d attempt %d: %s — kuch print nahi hua, printer ready hote hi dobara bheja jayega",
				job.Token, doc.Index, attempt, err.Error())
			res := a.waitPrinterReady(job, printerName, settings)
			if delay, rerr, handled := handleWaitInterrupted(res.interrupted, doc.Index); handled {
				return delay, rerr
			}
			if res.alt != "" && !res.altFaulted {
				a.Log.Printf("job %s doc %d: dobara submit safe printer %s par jayega",
					job.Token, doc.Index, res.alt)
				printerName = res.alt
				a.setCurrentPrinter(printerName)
				rec.Printer = printerName
				if !seenPrinter[printerName] {
					seenPrinter[printerName] = true
					printersUsed = append(printersUsed, printerName)
				}
			} else if res.reason != "" {
				// Printer hadd tak ready nahi hua. Order ke
				// beech mein transient offline/stuck/error ho
				// to fail-alert nahi: claim chhod kar cooldown,
				// printer Ready hote hi agla claim bacha
				// document khud bhejega (journal/hash se pehla
				// document dobara kabhi nahi chhapega).
				if len(done) > 0 && firstUncertain == nil && transientPrinterKind(res.kind) {
					return a.releaseForPrinterRetry(token, job, rec, save, cleanupFiles, waitingState, printerName, res.reason)
				}
				break
			}
			// Spooler/printer ko chhota saans, phir dobara submit.
			a.sleep(a.printerRecheckWait)
			rec.CurrentDoc = doc.Index
			save("printing")
		}
		if err != nil {
			pe := AsPrintError(err)
			var pages *int
			uncertain := false
			if pe != nil {
				uncertain = pe.Uncertain
				if pe.PagesKnown {
					pages = &pe.PagesPrinted
				}
			}
			if uncertain || (pages != nil && *pages > 0) {
				// Sheet nikal chuki ho sakti hai: print
				// activity darj karo taaki uske baad ka
				// offline flicker flap damp ho, dashboard
				// par Offline na dikhe. Kuch print hi nahi
				// hua (NotPrinted/RetrySafe) to darj nahi —
				// asal offline sach hold ke baad dikhega.
				a.notePrintActivity(printerName)
			}
			if stopCancelled || a.jobCancelled(job.OrderID, job.ClaimID) {
				// Owner-cancel par print roka gaya: order band
				// hai, uncertain/jobFailed kuch nahi — file saaf,
				// journal closed, server ko kuch nahi jayega.
				cleanupFiles()
				save("closed")
				a.Log.Printf("job %s doc %d stopped by owner cancel — files deleted", job.Token, doc.Index)
				return 0, nil
			}
			if !a.Snapshot().Paired {
				// Revoked/disconnect par print roka gaya: document
				// uncertain rakho (aadha print ho sakta hai), server
				// ko kuch nahi jayega — token hi nahi hai.
				rec.UncertainDoc = doc.Index
				rec.UncertainAt = a.now().UTC().Format(time.RFC3339)
				rec.UncertainHash = fileHash
				cleanupFiles()
				save("uncertain")
				a.Log.Printf("job %s doc %d stopped by %s — uncertain rakha", job.Token, doc.Index,
					map[bool]string{true: "revoke", false: "disconnect"}[stopRevoked])
				return pollDelay, nil
			}
			if uncertain {
				// Print ka pakka saboot nahi / partial copies ho
				// sakti hain: owner pehle printer check kare,
				// ye document hold ke baad hi dobara chhapega.
				// Lekin loop yahin NAHI rukega — baaki documents
				// lazmi chhapenge. Pehle loop rukne se wahi
				// document hold ke baad dobara chhapta tha
				// (duplicate) aur baaki kabhi nahi (gayab).
				reason := fmt.Sprintf("Printing could not be confirmed on %s for order %s: %s Please check the printer for partial or complete copies — printing will not resume by itself, so the same copy never prints twice.",
					printerName, job.Token, err.Error())
				if firstUncertain == nil {
					firstUncertain = &uncertainDoc{index: doc.Index, reason: reason, pages: pages}
					rec.UncertainDoc = doc.Index
					rec.UncertainAt = a.now().UTC().Format(time.RFC3339)
					rec.UncertainHash = fileHash
				}
				firstUncertain.count++
				save("uncertain")
				a.cleanupFile(file)
				a.setStatus(func(s *Status) { s.LastError = reason })
				a.Log.Printf("job %s doc %d uncertain — baaki documents jaari, ye hold ke baad retry hoga", job.Token, doc.Index)
				continue
			}
			return a.failJob(token, job, rec, save, cleanupFiles, doc.Index, pages, false,
				fmt.Sprintf("Printing failed on %s: %s", printerName, err.Error()))
		}
		// Safal print: purani LastError wajah saaf.
		a.setStatus(func(s *Status) { s.LastError = "" })
		// Print ho gaya — progress bhejne se PEHLE local journal mein
		// done + file hash likho. Progress fail ho jaye ya index
		// badal jaye, ye document dobara kabhi nahi chhapega.
		done[doc.Index] = true
		if fileHash != "" {
			if rec.DocHashes == nil {
				rec.DocHashes = map[int]string{}
			}
			rec.DocHashes[doc.Index] = fileHash
		}
		if rec.UncertainDoc == doc.Index {
			rec.UncertainDoc = -1
			rec.UncertainAt = ""
			rec.UncertainHash = ""
		}
		if stopCancelled || a.jobCancelled(job.OrderID, job.ClaimID) {
			// Print khatm hote-hote owner-cancel aaya: aage ka
			// document nahi, progress/done server ko nahi —
			// order owner ne band kar diya hai.
			cleanupFiles()
			save("closed")
			a.Log.Printf("job %s cancelled by owner after doc %d — stopped, files deleted", job.Token, doc.Index)
			return 0, nil
		}
		// Uncertain document pending ho to journal state
		// uncertain hi rahe (crash/restart par hold lage).
		if firstUncertain != nil {
			save("uncertain")
		} else {
			save("claimed")
		}
		a.cleanupFile(file)
		if _, err := a.API.JobProgressDoc(token, job.OrderID, job.ClaimID, doc); err != nil {
			if errors.Is(err, ErrRevoked) {
				return 0, err
			}
			if IsConflict(err) {
				cleanupFiles()
				save("closed")
				a.Log.Printf("job %s closed by owner (409) — stopped, files deleted", job.Token)
				return 0, nil
			}
			// Network galti: journal mein done hai, agle doc/jobDone
			// par sync ho jayega. Print aage badhao.
			a.Log.Printf("jobProgress %s doc %d: %v (journal has it, will sync)", job.Token, doc.Index, err)
		} else {
			serverDone[doc.Index] = true
		}
		a.wakeHeartbeat()                // har sheet/doc ke baad queue/Busy live
		a.notePrintActivity(printerName) // sheet ke baad ka flicker flap hai, Offline nahi
		a.clearPrinterFault(printerName) // asal print = maujoodgi saabit
		a.Log.Printf("printed %s doc %d on %s", job.Token, doc.Index, printerName)
	}

	// Uncertain document pending hai: baaki sab chhap chuke,
	// jobDone bilkul nahi. Owner alert + hold, phir sirf
	// uncertain document retry hoga (hash journal baaki ko
	// dobara chhapne se rokega).
	if firstUncertain != nil {
		reason := firstUncertain.reason
		if firstUncertain.count > 1 {
			reason += fmt.Sprintf(" %d documents in this order could not be confirmed.", firstUncertain.count)
		}
		reason += " The other documents in this order have printed; only the unconfirmed document will retry after the check."
		return a.failJob(token, job, rec, save, cleanupFiles,
			firstUncertain.index, firstUncertain.pages, true, reason)
	}

	// Sab documents ho gaye. jobDone se pehle journal done — crash
	// ho to restart par sirf jobDone jayega, print dobara nahi.
	save("done")
	rec.Printer = strings.Join(printersUsed, ", ")
	err := a.finishJob(token, job, rec, done)
	cleanupFiles()
	save("done")
	if errors.Is(err, ErrRevoked) {
		return 0, err
	}
	if IsDocsIncomplete(err) {
		// Progress sync ke baad bhi adhoora: job band nahi hai,
		// journal done rakho — agla poll phir sync karega,
		// dobara print kabhi nahi.
		a.Log.Printf("jobDone %s: docs_incomplete — progress sync phir koshish hogi", job.Token)
		return pollDelay, nil
	}
	if IsConflict(err) {
		// Owner ne beech mein band kar diya / claim gaya — print ho
		// chuka hai, server ki haalat hi sach hai. Chup-chaap band.
		save("closed")
		a.Log.Printf("jobDone %s: 409 — order already closed on server", job.Token)
		return 0, nil
	}
	if err != nil {
		a.Log.Printf("jobDone %s failed (will retry, no reprint): %v", job.Token, err)
		return pollDelay, err
	}
	a.clearCooldown(job.OrderID)
	a.setStatus(func(s *Status) { s.LastError = "" })
	a.Log.Printf("order %s ready (printed on %s)", job.Token, rec.Printer)
	return 0, nil
}

type hashResolve struct {
	done             map[int]bool
	hashes           map[int]string
	uncertainPresent bool
}

// resolveDoneByHash resume par done set document ki asal
// pehchan (file SHA-256) se banata hai, index se nahi:
//   - journal mein chhapa hash jis document se mile, woh done
//     hai — index/order badla ho tab bhi dobara nahi chhapega
//   - hash na mile wala document done NAHI hai, server index
//     use done bole tab bhi woh lazmi chhapega (index shift par
//     dusra document skip hone se bachega)
//   - server ke done is computer ke print se zyada hon to
//     utne extra document (dusre computer ke print) mane jate
//     hain, hash-matched ke baad bache hue server-done mein se
//
// Ek jaise document (same file do baar) count se sambhalte
// hain: journal mein ek hash ho to ek hi skip hoga, dusra
// chhapega. Download fail par (docIndex, err) wapas.
func (a *Agent) resolveDoneByHash(token string, job *Job, rec *JobRecord,
	docs []JobDocument, serverDone map[int]bool) (*hashResolve, int, error) {
	hashes := map[int]string{}
	for _, doc := range docs {
		file := filepath.Join(a.Store.Dir, "jobs", docFileName(job.OrderID, doc.Index))
		if !contains(rec.Files, file) {
			rec.Files = append(rec.Files, file)
		}
		if !a.fileReady(file, doc.FileSize) {
			if err := a.downloadDoc(token, job, doc, file); err != nil {
				return nil, doc.Index, err
			}
		}
		h, err := hashFile(file)
		if err != nil {
			return nil, doc.Index, err
		}
		hashes[doc.Index] = h
	}
	// Journal hash multiset: pehle same-index match (ek jaise
	// document sahi jagah skip hon), phir kisi bhi index par.
	remaining := map[string]int{}
	for _, h := range rec.DocHashes {
		remaining[h]++
	}
	done := map[int]bool{}
	for _, doc := range docs {
		if rec.DocHashes[doc.Index] == hashes[doc.Index] &&
			remaining[hashes[doc.Index]] > 0 {
			done[doc.Index] = true
			remaining[hashes[doc.Index]]--
		}
	}
	for _, doc := range docs {
		if !done[doc.Index] && remaining[hashes[doc.Index]] > 0 {
			done[doc.Index] = true
			remaining[hashes[doc.Index]]--
		}
	}
	// Server extra done (dusre computer ke print) sirf utne,
	// jitne is computer ke journal print se zyada hon.
	serverDoneCount := 0
	for _, doc := range docs {
		if serverDone[doc.Index] {
			serverDoneCount++
		}
	}
	extra := serverDoneCount - len(rec.DocHashes)
	for _, doc := range docs {
		if extra <= 0 {
			break
		}
		if !done[doc.Index] && serverDone[doc.Index] {
			done[doc.Index] = true
			extra--
		}
	}
	uncertainPresent := false
	if rec.UncertainHash != "" {
		for _, doc := range docs {
			if hashes[doc.Index] == rec.UncertainHash && !done[doc.Index] {
				uncertainPresent = true
			}
		}
	}
	return &hashResolve{done: done, hashes: hashes,
		uncertainPresent: uncertainPresent}, -1, nil
}

// finishJob jobDone bhejta hai. 409 docs_incomplete aaye toh
// order band nahi hai — sirf kuch document ka progress server
// journal tak nahi gaya tha. Local journal mein printed docon
// ka jobProgress sync karke jobDone ek baar dobara bhejo;
// dobara print kabhi nahi, aur jo document asal mein chhapa
// hi nahi uska progress jhooth bhi nahi bolenge.
func (a *Agent) finishJob(token string, job *Job, rec *JobRecord, done map[int]bool) error {
	_, err := a.API.JobDone(token, job.OrderID, job.ClaimID, rec.Printer)
	if err == nil || !IsDocsIncomplete(err) {
		return err
	}
	var ae *APIError
	missing := []int{}
	if errors.As(err, &ae) {
		missing = ae.MissingDocs
	}
	if len(missing) == 0 {
		missing = sortedKeys(done)
	}
	a.Log.Printf("jobDone %s: docs_incomplete %v — progress sync karke dobara done", job.Token, missing)
	syncedChunk := map[string]bool{}
	for _, doc := range job.Documents {
		if doc.ChunkID == "" || !done[doc.Index] || syncedChunk[doc.ChunkID] {
			continue
		}
		needed := len(missing) == 0
		for _, idx := range missing {
			for _, di := range doc.DocIndexes {
				if di == idx {
					needed = true
				}
			}
		}
		if !needed {
			continue
		}
		syncedChunk[doc.ChunkID] = true
		if _, perr := a.API.JobProgressDoc(token, job.OrderID, job.ClaimID, doc); perr != nil {
			return perr
		}
	}
	for _, idx := range missing {
		if !done[idx] {
			continue
		}
		if _, perr := a.API.JobProgress(token, job.OrderID, job.ClaimID, idx); perr != nil {
			return perr
		}
	}
	_, err = a.API.JobDone(token, job.OrderID, job.ClaimID, rec.Printer)
	return err
}

// downloadDoc document download karta hai. Pehla download fail
// ho (signed link expire / network / adhoori file) toh
// refreshDownloadUrl se naya link lekar ek baar dobara koshish
// — seedha jobFailed nahi. Refresh par 409/revoked aaye toh
// wahi galti upar jayegi (job band / pairing gaya).
func (a *Agent) downloadDoc(token string, job *Job, doc JobDocument, file string) error {
	err := DownloadFile(doc.DownloadURL, file, "")
	if err == nil && (doc.FileSize <= 0 || a.fileReady(file, doc.FileSize)) {
		return nil
	}
	if err == nil {
		err = errors.New("downloaded print file was incomplete")
	}
	a.Log.Printf("download %s doc %d failed (%v) — naya link lekar retry", job.Token, doc.Index, err)
	res, rerr := a.API.RefreshDownloadDoc(token, job.OrderID, job.ClaimID, doc)
	if rerr != nil {
		return fmt.Errorf("%v (refresh download link: %w)", err, rerr)
	}
	if err := DownloadFile(res.DownloadURL, file, ""); err != nil {
		return err
	}
	if doc.FileSize > 0 && !a.fileReady(file, doc.FileSize) {
		return errors.New("downloaded print file was incomplete")
	}
	return nil
}

// failJob jobFailed bhejta hai (pagesPrinted ke saath, partial
// warning ke liye), cooldown lagata hai, local files mitata hai.
// Journal DocsDone bacha rehta hai — resume wahi se. Uncertain
// print (saboot nahi/partial) journal mein uncertain + lamba hold:
// owner check kare, document turant dobara kabhi na chhape.
// releaseForPrinterRetry order ke beech transient printer
// fault (offline/stuck/error) hadd tak rehne par claim bina
// fail-alert chhodta hai. Document failed nahi mana gaya:
// journal mein chhape documents done + hash ke saath surakshit
// hain, cooldown ke baad agla claim sirf bacha document
// printer Ready hote hi khud dobara bhejega. Owner ko queue
// cancel karne ko kabhi nahi kaha jayega is raaste par —
// dashboard par printer ki asal Offline/Error haalat
// heartbeat se dikhti rehti hai.
func (a *Agent) releaseForPrinterRetry(token string, job *Job, rec *JobRecord,
	save func(string) error, cleanupFiles func(), waitingState func() string,
	printerName, reason string) (time.Duration, error) {
	_, poll := a.intervals()
	rec.CurrentDoc = -1
	save(waitingState())
	cleanupFiles()
	save(waitingState())
	cooldown := a.printerRetryCooldown
	if cooldown <= 0 {
		cooldown = 20 * time.Second
	}
	a.setCooldown(job.OrderID, cooldown)
	msg := fmt.Sprintf("Printer %s is not ready (%s) The remaining documents in order %s will print automatically as soon as the printer is ready — no need to cancel the print queue.", printerName, reason, job.Token)
	a.setStatus(func(s *Status) { s.LastError = msg })
	a.Log.Printf("job %s: printer %s ready nahi (%s) — fail nahi, claim chhoda, ready hote hi bacha document khud jayega", job.Token, printerName, reason)
	if err := a.API.ReleaseJob(token, job.OrderID, job.ClaimID); errors.Is(err, ErrRevoked) {
		return 0, err
	}
	return time.Duration(poll) * time.Second, nil
}

func (a *Agent) failJob(token string, job *Job, rec *JobRecord, save func(string) error, cleanupFiles func(), docIndex int, pagesPrinted *int, uncertain bool, reason string) (time.Duration, error) {
	_, poll := a.intervals()
	rec.CurrentDoc = -1
	// Pehle ka uncertain document pending ho to ye fail bhi
	// uncertain hold par jayega — warna woh document bina
	// owner-check ke turant dobara chhap sakta hai.
	if !uncertain && rec.UncertainDoc >= 0 {
		uncertain = true
		reason += " Please also check the printer for possible partial or complete copies of an earlier document in this order."
	}
	state := "waiting"
	cooldown := a.failCooldown
	if uncertain {
		state = "uncertain"
		cooldown = a.uncertainHold
		if rec.UncertainDoc < 0 {
			rec.UncertainDoc = docIndex
		}
		rec.UncertainAt = a.now().UTC().Format(time.RFC3339)
	}
	save(state)
	cleanupFiles()
	save(state)
	a.setCooldown(job.OrderID, cooldown)
	a.setStatus(func(s *Status) { s.LastError = reason })
	a.Log.Printf("job %s failed: %s", job.Token, reason)
	if err := a.API.JobFailed(token, job.OrderID, job.ClaimID, reason, pagesPrinted, docIndex, uncertain); err != nil {
		if errors.Is(err, ErrRevoked) {
			return 0, err
		}
		if IsConflict(err) {
			save("closed")
			return 0, nil
		}
		a.Log.Printf("jobFailed report %s: %v", job.Token, err)
		return time.Duration(poll) * time.Second, err
	}
	return time.Duration(poll) * time.Second, nil
}

// printerFaulted: is printer par haal mein error/offline/atki
// queue dekhi gayi thi kya (ghost driver ka nishan)?
func (a *Agent) printerFaulted(name string) bool {
	a.prnMu.Lock()
	at, ok := a.prnFault[strings.ToLower(name)]
	a.prnMu.Unlock()
	return ok && a.now().Sub(at) < printerFaultKeep
}

// clearPrinterFault safal print ke baad fault yaad mitata hai —
// printer ne asal mein chhap kar maujoodgi saabit kar di.
// Disk wali yaad bhi saath mit ti hai, warna restart par
// saabit-shuda printer phir faulted bankar uth jayega.
func (a *Agent) clearPrinterFault(name string) {
	a.prnMu.Lock()
	_, had := a.prnFault[strings.ToLower(name)]
	delete(a.prnFault, strings.ToLower(name))
	a.prnMu.Unlock()
	if had {
		a.persistFaults()
	}
}

// safeAlternative assigned printer ke alawa woh printer deta hai
// jo ek hi safe rule (ChoosePrinter/printerRoutable) se is
// document ko chhap sakta hai; na mile to "". Double-sided par
// suitability naram rakhi hai: proven auto-duplex na ho to order
// single-side downgrade hota hai (neeche), isliye duplex-report
// na karne wala safe printer bhi chalega. allowFaulted=false par
// Faulted ummeedwar nahi chalega (assigned sirf faulted ho to
// ek faulted se dusre faulted par reroute bekaar hai).
func (a *Agent) safeAlternative(exclude string, s PrintSettings, allowFaulted bool) string {
	if c := a.safeAlternativePrinter(exclude, s, allowFaulted); c != nil {
		return c.Name
	}
	return ""
}

// safeAlternativePrinter safeAlternative ka poora printer deta
// hai — caller ko Faulted hona bhi janna hai: order ke beech
// mein saabit-shuda asal printer ke theek hone ka intezaar,
// faulted ghost par turant reroute se behtar hai.
func (a *Agent) safeAlternativePrinter(exclude string, s PrintSettings, allowFaulted bool) *Printer {
	list := a.printersWait(4*time.Second, 2*time.Second)
	others := make([]Printer, 0, len(list))
	for _, p := range list {
		if !strings.EqualFold(p.Name, exclude) {
			others = append(others, p)
		}
	}
	relaxed := s
	relaxed.Duplex = "single"
	c := ChoosePrinter(others, relaxed)
	if c == nil || (c.Faulted && !allowFaulted) {
		return nil
	}
	cp := *c
	return &cp
}

// printerProblem server-assigned printer ki abhi ki haalat dekhta
// hai. Busy theek hai (asal printing, job queue mein lagega),
// gayab/fault/paused par wajah do — paused printer ka status
// Ready jata hai (Busy sirf asal printing par), par order wahan
// bhejna matlab queue mein 20 minute latakna, isliye yahin roko.
//
// Problem dikhe to ek baar ruk kar taaza scan se phir jaancho:
// pehla document chhapne ke turant baad printer status kuch pal
// offline/error flicker karta hai (Canon status window / WSD),
// aur ek hi scan ke bharose dusra document dusre (ghost) printer
// par reroute hokar Error/cancel ho jata tha — queue khali, print
// gayab (2026-12-23 do-doc order). Sustained problem par hi
// reroute/fail hoga; asal fault par sirf ~2s ki der padegi.
func (a *Agent) printerProblem(name string) string {
	// Fault yaad pehle se thi kya: flicker wali scan khud nishan
	// laga deti hai, aur recheck saaf hone par wohi nishan
	// dusre document ko reroute kar deta. Recheck saaf ho to
	// sirf is jaanch mein laga nishan mitega — purani ghost
	// yaad (queue saaf hone par ready dikhne wali) nahi mitegi.
	a.prnMu.Lock()
	faultBefore, hadFaultBefore := a.prnFault[strings.ToLower(name)]
	a.prnMu.Unlock()
	reason := a.printerProblemOnce(name)
	if reason == "" {
		return ""
	}
	if a.printerRecheckWait > 0 {
		a.sleep(a.printerRecheckWait)
	}
	// Taaza scan lazmi: cache wali purani haalat dobara padhna
	// recheck nahi hai. Spooler atka ho to 4s baad cache se jawab.
	if done := a.kickPrinterRefresh(true); done != nil {
		select {
		case <-done:
		case <-time.After(4 * time.Second):
		}
	}
	if again := a.printerProblemOnce(name); again != "" {
		return again
	}
	a.prnMu.Lock()
	if at, ok := a.prnFault[strings.ToLower(name)]; ok &&
		(!hadFaultBefore || !at.Equal(faultBefore)) {
		delete(a.prnFault, strings.ToLower(name))
		a.prnMu.Unlock()
		a.persistFaults()
	} else {
		a.prnMu.Unlock()
	}
	a.Log.Printf("printer %s: pehle problem dikhi (%s), taaza scan mein theek hai — wahi chalega", name, reason)
	return ""
}

func (a *Agent) printerProblemOnce(name string) string {
	reason, _ := a.printerProblemKindOnce(name)
	return reason
}

// printerProblemKindOnce wajah ke saath uski kind bhi deta
// hai. Kind se faisla hota hai ke order ke beech mein ye
// haalat transient hai (offline/stuck/error/missing — Canon
// pehli sheet ke baad khud offline ho jata hai aur queue
// tail stuck dikhta hai; printer wapas Ready hote hi bacha
// document khud jayega, fail-alert aur queue-cancel ki
// zaroorat nahi) ya owner ke haath ka kaam hai
// (paper_out/paper_jam/paused — wahan alert lazmi hai).
func (a *Agent) printerProblemKindOnce(name string) (string, string) {
	for _, p := range a.printersWait(4*time.Second, 2*time.Second) {
		if strings.EqualFold(p.Name, name) {
			if p.Paused {
				return fmt.Sprintf("Printer %s is paused in Windows — please resume it in Windows printer settings.", name), "paused"
			}
			// Asal printer haalat pehle, QueueError baad mein:
			// offline printer ki queue mein error job pada ho
			// to wajah offline hai, "stuck job cancel karo"
			// nahi — purani stuck wording dashboard par wahi
			// dikhti thi jab asal baat printer offline thi
			// (2026-12-23 13:59), aur owner khali/online queue
			// mein cancel karne ko kuch dhoondta rehta tha.
			switch p.Status {
			case "offline":
				return fmt.Sprintf("Printer %s is offline — please switch it on.", name), "offline"
			case "paper_out":
				return fmt.Sprintf("Paper has finished in %s — please add paper.", name), "paper_out"
			case "paper_jam":
				return fmt.Sprintf("Paper is jammed in %s — please remove the paper and fix the printer.", name), "paper_jam"
			}
			// SoftFaultPrinting (taaza PRINTING+Error tail)
			// dashboard par Busy hai, par gate agla document
			// uske peeche submit nahi karega — tail saaf
			// hone ka intezaar hoga (waitPrinterReady),
			// purana surakshit behaviour.
			if p.QueueError || p.SoftFaultPrinting {
				return fmt.Sprintf("Printer %s has a stuck job in its queue — please open the Windows print queue for %s, cancel the stuck job, then the order will print.", name, name), "stuck"
			}
			switch p.Status {
			case "ready", "busy":
				return "", ""
			default:
				return fmt.Sprintf("Printer %s is showing an error — please check the printer display and its paper tray, fix it, then the order will print.", name), "error"
			}
		}
	}
	return fmt.Sprintf("Printer %s is not available on this computer anymore.", name), "missing"
}

// transientPrinterKind: ye haalat printer ke khud wapas
// Ready hone se theek ho sakti hai kya? Order ke beech mein
// aisi haalat par fail-alert nahi jayega — agent intezaar
// karke, phir claim chhod kar, Ready hote hi bacha document
// khud dobara bhejega. Paper/jam/paused owner ko theek
// karna hai, wahan alert hi sahi raasta hai.
func transientPrinterKind(kind string) bool {
	switch kind {
	case "offline", "stuck", "error", "missing":
		return true
	}
	return false
}

// printerWaitResult waitPrinterReady ka jawab hai. reason ""
// + alt "" = assigned printer theek ho gaya, wahi chalega.
// alt != "" = safe alternative mil gaya (altFaulted batata
// hai woh fault-yaad wala hai kya). interrupted != "" =
// owner-cancel / pause / revoke / stop beech mein aaya.
// reason != "" + alt "" = hadd tak fault sustained raha.
type printerWaitResult struct {
	reason      string
	kind        string // reason ki kind (transientPrinterKind)
	alt         string
	altFaulted  bool
	interrupted string
}

// waitPrinterReady assigned printer ke Ready/Busy-clean hone
// ka intezaar karta hai (printerReadyWait tak, taaza scan har
// poll par). Ye woh raasta hai jisse multi-document order ke
// baaki documents lazmi chhapte hain: pehli sheet ke baad
// Canon status/queue tail kuch der Error/stuck dikhata hai,
// aur v1.2.3 tak agent 2s recheck ke baad dusra document
// submit kiye bina hi order fail kar deta tha — turant error
// alert, queue khali, dusri sheet gayab (Basit 2026-12-23
// 13:44). Wait ke dauraan:
//   - owner-cancel / pause / revoke / stop turant asar karega
//   - koi dusra saaf (non-faulted) safe printer aa jaye to
//     wahi mil jayega, poori hadd ka intezaar nahi hoga
//   - faulted ghost alternative hadd khatm hone par hi
//     milega — saabit-shuda printer pehle mauqa payega
//   - wait mein laga fault nishan printer theek hote hi
//     mitega (purani ghost yaad nahi mitegi)
func (a *Agent) waitPrinterReady(job *Job, name string, s PrintSettings) printerWaitResult {
	wait := a.printerReadyWait
	if wait <= 0 {
		wait = 90 * time.Second
	}
	poll := a.printerRecheckWait
	if poll <= 0 {
		poll = 2 * time.Second
	}
	a.prnMu.Lock()
	faultBefore, hadFaultBefore := a.prnFault[strings.ToLower(name)]
	a.prnMu.Unlock()
	clearWaitMark := func() {
		a.prnMu.Lock()
		if at, ok := a.prnFault[strings.ToLower(name)]; ok &&
			(!hadFaultBefore || !at.Equal(faultBefore)) {
			delete(a.prnFault, strings.ToLower(name))
			a.prnMu.Unlock()
			a.persistFaults()
			return
		}
		a.prnMu.Unlock()
	}
	deadline := time.Now().Add(wait)
	reason, kind := "", ""
	for {
		switch {
		case a.jobCancelled(job.OrderID, job.ClaimID):
			a.setStatus(func(st *Status) { st.LastError = "" })
			return printerWaitResult{interrupted: "cancelled"}
		case !a.Snapshot().Paired:
			return printerWaitResult{interrupted: "revoked"}
		case a.Snapshot().Paused:
			a.setStatus(func(st *Status) { st.LastError = "" })
			return printerWaitResult{interrupted: "paused"}
		}
		select {
		case <-a.stop:
			a.setStatus(func(st *Status) { st.LastError = "" })
			return printerWaitResult{interrupted: "stopped"}
		default:
		}
		// Taaza scan lazmi: cache wali purani fault haalat par
		// intezaar karna bekaar hai. Spooler atka ho to 4s
		// baad cache se jawab, loop phir bhi aage badhega.
		if done := a.kickPrinterRefresh(true); done != nil {
			select {
			case <-done:
			case <-time.After(4 * time.Second):
			}
		}
		reason, kind = a.printerProblemKindOnce(name)
		if reason == "" {
			clearWaitMark()
			a.setStatus(func(st *Status) { st.LastError = "" })
			a.Log.Printf("printer %s ready ho gaya — baaki documents wahi chhapenge", name)
			return printerWaitResult{}
		}
		if alt := a.safeAlternativePrinter(name, s, true); alt != nil && !alt.Faulted {
			a.setStatus(func(st *Status) { st.LastError = "" })
			return printerWaitResult{alt: alt.Name}
		}
		if !time.Now().Before(deadline) {
			// Hadd khatm: faulted alternative ho to caller
			// usi par reroute karega (purana behaviour),
			// warna wajah ke saath fail hoga.
			if alt := a.safeAlternativePrinter(name, s, true); alt != nil {
				return printerWaitResult{reason: reason, kind: kind, alt: alt.Name, altFaulted: alt.Faulted}
			}
			return printerWaitResult{reason: reason, kind: kind}
		}
		a.setStatus(func(st *Status) {
			st.LastError = fmt.Sprintf("Printer %s is not ready yet — waiting for it to become ready so the remaining documents can print. (%s)", name, reason)
		})
		a.sleep(poll)
	}
}

func (a *Agent) fileReady(file string, wantSize int64) bool {
	st, err := os.Stat(file)
	if err != nil || st.Size() == 0 {
		return false
	}
	return wantSize <= 0 || st.Size() == wantSize
}

func (a *Agent) cooldownActive(orderID string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	until, ok := a.cooldownUntil[orderID]
	return ok && a.now().Before(until)
}

func (a *Agent) setCooldown(orderID string, d time.Duration) {
	a.mu.Lock()
	a.cooldownUntil[orderID] = a.now().Add(d)
	a.mu.Unlock()
}

func (a *Agent) clearCooldown(orderID string) {
	a.mu.Lock()
	delete(a.cooldownUntil, orderID)
	a.mu.Unlock()
}

func (a *Agent) cleanupFile(file string) {
	if file != "" {
		_ = os.Remove(file)
	}
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func sortedKeys(m map[int]bool) []int {
	out := []int{}
	for k := range m {
		out = append(out, k)
	}
	sort.Ints(out)
	return out
}

// recoverPending restart par adhure jobs sambhalta hai: jo document
// chhap raha tha woh uncertain (aadha print ho sakta hai — owner
// alert + hold, chup-chaap dobara nahi), baaki docsDone surakshit.
func (a *Agent) recoverPending() {
	for _, j := range a.Store.PendingJobs() {
		if j.State == "printing" {
			rec := j
			doneSet := map[int]bool{}
			for _, i := range rec.DocsDone {
				doneSet[i] = true
			}
			if rec.CurrentDoc >= 0 && !doneSet[rec.CurrentDoc] {
				rec.State = "uncertain"
				rec.UncertainDoc = rec.CurrentDoc
				if rec.UncertainAt == "" {
					rec.UncertainAt = a.now().UTC().Format(time.RFC3339)
				}
				a.Log.Printf("job %s doc %d was printing at restart — uncertain, owner will be alerted", rec.OrderToken, rec.CurrentDoc)
			} else {
				rec.State = "waiting"
			}
			rec.CurrentDoc = -1
			for _, f := range rec.Files {
				a.cleanupFile(f)
			}
			rec.Files = nil
			a.cleanupFile(rec.File)
			rec.File = ""
			a.Store.SetJob(rec)
		}
	}
}

// maybeUpdate har 10 minute update check (v1.3.7; pehle roz
// ek baar tha — naya fix agent tak pahunchne mein ek din lag
// sakta tha, Basit 2026-12-26). Agent start par pehla check
// turant hota hai, isliye agent band karke kholna bhi turant
// update ka raasta hai. Suraksha shartein:
//   - SHA-256 lazmi (khali/galat = refuse)
//   - download host sirf dashboard.easemyprints.in (allowlist)
//   - update sirf idle par: current job na ho, claim chal na raha
//     ho, aur download/install ke dauraan naya claim roka rahe
//     (updating flag — cycle claim gate dekhta hai)
//
// Busy ho to thodi der baad phir koshish (roz wala intezaar nahi).
// Server par endpoint na ho / network fail: chup-chaap aage badho,
// crash/print-band kabhi nahi. Revoked mile to pairing par wapas.
func (a *Agent) maybeUpdate() {
	a.updateMu.Lock()
	if a.updateRunning || (!a.nextUpdateTry.IsZero() && a.now().Before(a.nextUpdateTry)) {
		a.updateMu.Unlock()
		return
	}
	a.updateRunning = true
	a.updateMu.Unlock()
	defer func() {
		a.updateMu.Lock()
		a.updateRunning = false
		a.updateMu.Unlock()
	}()
	token := a.getToken()
	if token == "" {
		return
	}
	info, err := a.API.UpdateCheck(token)
	if errors.Is(err, ErrRevoked) {
		a.revoked()
		return
	}
	// Agli koshish 10 minute baad; busy-defer isse chhota karega.
	a.updateMu.Lock()
	a.nextUpdateTry = a.now().Add(10 * time.Minute)
	a.updateMu.Unlock()
	if err != nil || info == nil || !VersionNewer(info.LatestVersion, Version) {
		return // fail-safe: endpoint nahi / network nahi / naya nahi
	}
	if verr := ValidateUpdateInfo(info); verr != nil {
		a.Log.Printf("update refused: %v", verr)
		return
	}
	// Idle gate: job/claim chal raha ho to update abhi nahi.
	a.mu.Lock()
	if a.current != nil || a.claiming || a.updating {
		a.mu.Unlock()
		a.updateMu.Lock()
		a.nextUpdateTry = a.now().Add(2 * time.Minute)
		a.updateMu.Unlock()
		a.Log.Printf("update %s deferred: printing/claim chal raha hai", info.LatestVersion)
		return
	}
	a.updating = true
	a.updateGen++
	gen := a.updateGen
	a.mu.Unlock()
	releaseGate := func() {
		a.mu.Lock()
		if a.updateGen == gen {
			a.updating = false
		}
		a.mu.Unlock()
	}
	dest := filepath.Join(a.Store.Dir, "EaseMyPrints-PrintAgent-Setup.exe")
	if err := a.updateDownload(info.DownloadURL, dest, info.SHA256); err != nil {
		a.Log.Printf("update download: %v", err)
		releaseGate() // claim phir se khula
		return
	}
	a.Log.Printf("updating to %s", info.LatestVersion)
	if err := a.Platform.RunUpdate(dest); err != nil {
		a.Log.Printf("update run: %v", err)
		releaseGate()
		return
	}
	// Installer purane agent ko band karke naya lagata hai — gate
	// band rakho taaki beech mein naya claim na aaye. Installer
	// fail ho jaye aur yehi agent zinda rahe to 90s baad gate
	// khul jayega (order hamesha ke liye atka nahi rahega).
	go func() {
		time.Sleep(90 * time.Second)
		releaseGate()
	}()
}

func sanitize(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteRune('_')
		}
	}
	if b.Len() == 0 {
		return "job"
	}
	return b.String()
}

// TestPagePDF haath se bana chhota A4 PDF (koi library nahi).
func TestPagePDF(shop string) []byte {
	if shop == "" {
		shop = "EaseMyPrints"
	}
	esc := strings.NewReplacer("\\", "\\\\", "(", "\\(", ")", "\\)")
	text := fmt.Sprintf("BT /F1 28 Tf 60 760 Td (EaseMyPrints) Tj /F1 16 Tf 0 -40 Td (Print Agent test page) Tj /F1 13 Tf 0 -30 Td (%s) Tj 0 -24 Td (Printer is ready. Version %s) Tj ET",
		esc.Replace(shop), Version)
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>",
		fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(text), text),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica-Bold >>",
	}
	var b strings.Builder
	b.WriteString("%PDF-1.4\n")
	offsets := []int{}
	for i, o := range objs {
		offsets = append(offsets, b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for _, off := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, xref)
	return []byte(b.String())
}
