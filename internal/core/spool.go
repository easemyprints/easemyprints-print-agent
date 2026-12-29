package core

import (
	"errors"
	"fmt"
	"net/url"
	"path"
	"strings"
	"time"
)

// PrintError print fail ki poori jaankari hai: kitne page chhap
// chuke (server ko pagesPrinted jata hai taaki owner ko partial
// copies ki warning mile) aur print uncertain hai kya (aadha/poora
// print ho sakta hai — owner pehle printer check kare, document
// turant dobara kabhi na chhape).
type PrintError struct {
	Msg          string
	PagesPrinted int
	PagesKnown   bool // PagesPrinted asal spooler count hai (0 bhi pakka)
	TotalPages   int
	Uncertain    bool
	// JobGone: apna spool job queue mein nahi hai (gayab ho gaya
	// ya kabhi dikha hi nahi) aur printer fault mein nahi hai.
	// Aisi uncertain haalat mein agent baaki documents chhap
	// sakta hai — sirf ye document owner-check hold ke baad
	// retry hoga, poora order iske peeche nahi rukega.
	JobGone bool
	// RetrySafe: pakka kuch print nahi hua aur apna job queue
	// mein bhi nahi hai (submit stage par fail, job bana hi
	// nahi ya agent ne use cancel kar diya). Sirf tab agent
	// usi document ko turant dobara submit kar sakta hai —
	// duplicate ka koi khatra nahi. Monitor-stage fail
	// (fault grace ke baad cancel, stuck, timeout) par ye
	// kabhi nahi lagta: wahan dobara submit se pehle owner
	// alert / cooldown sahi hai.
	RetrySafe bool
	// NotPrinted: apna job queue se gayab ho gaya par print
	// shuru hi nahi hua tha (PRINTING kabhi dekha nahi,
	// pagesPrinted 0) — maslan pehli sheet ke baad printer
	// offline ho gaya aur driver ne khada dusra job hata
	// diya. Aisa document failed maan kar chhodna galat hai:
	// printer Ready hote hi agent use khud dobara bhejega.
	// PRINTING dekha gaya ho to ye kabhi nahi lagta — sheet
	// nikal chuki ho sakti hai, woh uncertain hold par hi
	// rahega, duplicate nahi banega.
	NotPrinted bool
}

func (e *PrintError) Error() string { return e.Msg }

// AsPrintError err se PrintError nikalta hai (nil = aam error).
func AsPrintError(err error) *PrintError {
	var pe *PrintError
	if errors.As(err, &pe) {
		return pe
	}
	return nil
}

// SpoolJob Windows print queue ka ek job (EnumJobs JOB_INFO_1).
// Document pDocument hai — apna job pehchanne ka ekmatra pakka
// ishara. Sirf "naya job ID" par bharosa race hai: usi pal koi
// aur print kare to uska job apna samajh kar cancel ho sakta hai.
type SpoolJob struct {
	ID           uint32
	Status       uint32
	PagesPrinted uint32
	TotalPages   uint32
	Document     string
	Submitted    time.Time // zero = pata nahi
}

// SpoolSubmittedTime JOB_INFO_1.Submitted SYSTEMTIME ko time.Time
// banata hai. Microsoft ke mutabiq ye value UTC mein hoti hai,
// local time mein NAHI (JOB_INFO_1 docs: "This time value is in
// Universal Time Coordinate (UTC) format"). Pehle ye time.Local
// se parse hota tha: IST (UTC+5:30) par har naya job submit se
// saade-paanch ghante PURANA lagta tha, MatchOwnSpoolJob use
// hamesha reject kar deta tha, aur teeno sheet safalta se chhap
// jaane ke baad bhi agent "print job could not be found in the
// Windows print queue" bol kar order ko uncertain/Printing par
// atka deta tha — Ready popup/sound kabhi aata hi nahi tha
// (Basit test 2026-12-23 14:19 IST, 3-sheet order). UTC parse
// hi asal fix hai; positive UTC offset wale har timezone mein
// ye bug tha, negative offset par chhup jata tha.
func SpoolSubmittedTime(st [8]uint16) time.Time {
	if st[0] == 0 || st[1] == 0 || st[3] == 0 {
		return time.Time{}
	}
	return time.Date(int(st[0]), time.Month(st[1]), int(st[3]),
		int(st[4]), int(st[5]), int(st[6]),
		int(st[7])*int(time.Millisecond), time.UTC)
}

// NormalizeSpoolDocument job naam ko file ke base naam mein badalta
// hai (driver poora path bhi de sakta hai, slash dono tarah ke).
func NormalizeSpoolDocument(doc string) string {
	doc = strings.TrimSpace(strings.ReplaceAll(doc, "\\", "/"))
	if doc == "" {
		return ""
	}
	return strings.ToLower(path.Base(doc))
}

// MatchOwnSpoolJob queue mein APNA job dhoondta hai. Shartein:
//   - pDocument ka base naam hamari file se exact mile
//   - job submit se pehle ke snapshot mein na ho
//   - submitted time pata ho to submit shuru hone se pehle ka na ho
//     (snapshot fail hua ho tab bhi purana same-name job apna nahi)
//
// Match na mile to nil — dusre ka job kabhi apna nahi mana jayega,
// isliye woh cancel bhi kabhi nahi hoga.
func MatchOwnSpoolJob(before map[uint32]bool, docName string, submitStart time.Time, jobs []SpoolJob) *SpoolJob {
	want := NormalizeSpoolDocument(docName)
	if want == "" {
		return nil
	}
	var best *SpoolJob
	for i := range jobs {
		j := &jobs[i]
		if before[j.ID] {
			continue
		}
		if NormalizeSpoolDocument(j.Document) != want {
			continue
		}
		if !j.Submitted.IsZero() && !submitStart.IsZero() &&
			j.Submitted.Before(submitStart.Add(-5*time.Second)) {
			continue
		}
		if best == nil ||
			(!j.Submitted.IsZero() && (best.Submitted.IsZero() || j.Submitted.Before(best.Submitted))) ||
			(j.Submitted.Equal(best.Submitted) && j.ID < best.ID) {
			cp := *j
			best = &cp
		}
	}
	return best
}

// SpoolPrintedEvidence: job queue se gayab hone par "print ho
// gaya" bolne ka pakka saboot hai kya? Sirf gayab hona saboot
// NAHI hai — owner ne queue se cancel/delete kiya ho sakta hai,
// ya job error par hataya gaya ho. Saboot sirf ye hain:
//   - JOB_STATUS_PRINTED / COMPLETE bit dekha gaya ho, ya
//   - pagesPrinted kul pages (totalPages, ya order ke expected
//     pages) tak pahunch gaya ho
//
// Saboot na ho to caller uncertain/fail karega, done kabhi nahi.
func SpoolPrintedEvidence(pagesPrinted, totalPages, expectedPages int, sawPrintedBit bool) bool {
	if sawPrintedBit {
		return true
	}
	if pagesPrinted <= 0 {
		return false
	}
	if totalPages > 0 && pagesPrinted >= totalPages {
		return true
	}
	if expectedPages > 0 && pagesPrinted >= expectedPages {
		return true
	}
	return false
}

// VanishedJobPrinted queue se gayab hue job ka poora saboot
// jaanchta hai. Upar wale sakht saboot ke alawa ek aur asal
// haalat hai jo Canon inkjet par aam hai: job saaf PRINTING
// mein dekha gaya, pagesPrinted driver ne kabhi badhaya hi
// nahi (0 par atka), aur job bina kisi fault ke queue se
// gayab ho gaya — page asal mein chhap chuka hai. Use
// uncertain manne se wahi document hold ke baad dobara
// chhapta tha aur baaki documents ruk jate the (duplicate +
// gayab, 2026-12-23 do-doc order). Shartein sakht hain:
//   - saaf PRINTING (koi fault bit nahi) kam se kam ~1s dekha
//     gaya ho (spooling/rendering akela saboot nahi — cancel
//     wahan bhi ho sakta hai)
//   - gayab hone par printer fault mein na ho
//   - partial pages ka ishara na ho (pagesPrinted kul se kam
//     pakka ho to saboot nahi)
func VanishedJobPrinted(pagesPrinted, totalPages, expectedPages int,
	sawPrintedBit, sawCleanPrinting bool, cleanPrintingFor time.Duration,
	printerFault string) bool {
	if !sawCleanPrinting {
		cleanPrintingFor = 0 // spooling akela saboot nahi
	}
	return VanishedJobPrintedEvidence(VanishedEvidence{
		PagesPrinted: pagesPrinted, TotalPages: totalPages,
		ExpectedPages: expectedPages, SawPrintedBit: sawPrintedBit,
		CleanPrintingFor: cleanPrintingFor, PrinterFault: printerFault,
	})
}

// VanishedEvidence queue se gayab hue job ke saare dekhe hue
// saboot hain (SpoolTracker bharta hai). CleanPrintingFor saaf
// PRINTING (koi fault bit nahi) ki kul muddat hai;
// ProgressingPrintingFor PRINTING ke saath sirf naram fault
// (Error/UserIntervention/BlockedDevQ — Canon status monitor
// print hote hue bhi Error bit lagata hai) wali muddat hai.
// Pehle sirf saaf PRINTING ginna jata tha: Canon par job aksar
// poora print PRINTING+Error mein rehta hai, pagesPrinted 0 par
// atka rehta hai, aur gayab hone par saboot zero ban kar chhapa
// hua order uncertain ho jata tha.
type VanishedEvidence struct {
	PagesPrinted, TotalPages, ExpectedPages int
	SawPrintedBit                           bool
	CleanPrintingFor                        time.Duration
	ProgressingPrintingFor                  time.Duration
	PrinterFault                            string
}

// MinPrintingEvidenceFor gayab job ko "chhap gaya" bolne ke liye
// kam se kam itni der asal PRINTING dekha gaya ho. Hadd page
// count ke saath badhti hai: 3-sheet job 2 second mein gayab ho
// jaye to woh chhapa nahi, cancel/hataya gaya hai — jhoota
// Ready kabhi nahi. Asal inkjet par har sheet kai second leti
// hai aur tez laser par bhi ~2-3s/page se kam nahi, isliye
// asal print is hadd se hamesha aage nikal jata hai. Naram
// fault (PRINTING+Error) wale saboot par hadd thodi sakht hai
// kyunki wahi haalat atke hue job ki bhi ho sakti hai.
func MinPrintingEvidenceFor(expectedPages int, softFault bool) time.Duration {
	pages := expectedPages
	if pages < 1 {
		pages = 1
	}
	base := time.Second
	if softFault {
		base = 3 * time.Second
	}
	return base + time.Duration(pages-1)*2*time.Second
}

// VanishedJobPrintedEvidence VanishedJobPrinted ka poora roop
// hai: sakht saboot (PRINTED bit / pages kul tak) ke alawa
// saaf PRINTING ya naram-fault progressing PRINTING ki kaafi
// muddat + bina printer-fault gayab hona + partial pages ka
// koi ishara na hona = chhap gaya. Printer fault ke saath
// gayab ho to saboot nahi banta — caller pehle fault ke saaf
// hone ka chhota intezaar (flap grace) karke dobara jaanchega,
// kyunki Canon har sheet ke baad kuch second offline/error
// flicker karta hai aur job aksar usi pal queue se nikalta hai.
func VanishedJobPrintedEvidence(ev VanishedEvidence) bool {
	if SpoolPrintedEvidence(ev.PagesPrinted, ev.TotalPages,
		ev.ExpectedPages, ev.SawPrintedBit) {
		return true
	}
	if ev.PrinterFault != "" {
		return false
	}
	// Pages ka pakka partial count ho (0 se zyada, kul se kam)
	// to poora print saabit nahi hota.
	if ev.PagesPrinted > 0 {
		total := ev.TotalPages
		if ev.ExpectedPages > total {
			total = ev.ExpectedPages
		}
		if total > 0 && ev.PagesPrinted < total {
			return false
		}
	}
	if ev.CleanPrintingFor >= MinPrintingEvidenceFor(ev.ExpectedPages, false) {
		return true
	}
	if ev.ProgressingPrintingFor >= MinPrintingEvidenceFor(ev.ExpectedPages, true) {
		return true
	}
	return false
}

// SpoolTracker ek spool job ki dekhi hui haalat jama karta hai
// (submit ke dauraan watcher + baad mein monitor, dono yahi
// istemal karte hain). Submit ke DAURAAN dekhna lazmi hai:
// SumatraPDF spool karke wapas aata hai, aur tez print / direct
// printing mein job uske wapas aane se pehle hi chhap kar queue
// se nikal sakta hai — pehle pehchan sirf submit ke BAAD shuru
// hoti thi, isliye aisa job kabhi dikhta hi nahi tha aur safal
// print bhi "could not be found" uncertain ban jata tha.
type SpoolTracker struct {
	JobID           uint32
	Seen            bool
	Gone            bool
	MaxPages        int
	TotalPages      int
	SawPrintedBit   bool
	SawAnyPrinting  bool
	SawDeleted      bool
	FirstSeen       time.Time
	LastSeen        time.Time
	cleanFor        time.Duration
	cleanSince      time.Time
	progressingFor  time.Duration
	progressingFrom time.Time
}

// Observe ek poll ka natija note karta hai: job mile to uski
// haalat, na mile (nil) to gayab hona. now caller deta hai taaki
// test mein waqt apne haath mein rahe.
func (t *SpoolTracker) Observe(job *SpoolJob, now time.Time) {
	if job == nil {
		if t.Seen && !t.Gone {
			t.Gone = true
			t.closeIntervals(now)
		}
		return
	}
	if !t.Seen {
		t.Seen = true
		t.JobID = job.ID
		t.FirstSeen = now
	}
	t.Gone = false
	t.LastSeen = now
	if int(job.PagesPrinted) > t.MaxPages {
		t.MaxPages = int(job.PagesPrinted)
	}
	if job.TotalPages > 0 {
		t.TotalPages = int(job.TotalPages)
	}
	if job.Status&(0x00000080|0x00001000) != 0 { // PRINTED|COMPLETE
		t.SawPrintedBit = true
	}
	if job.Status&0x00000100 != 0 { // DELETED
		t.SawDeleted = true
	}
	printing := job.Status&JobStatusPrinting != 0
	if printing {
		t.SawAnyPrinting = true
	}
	const faultBits = JobStatusPaused | JobStatusError |
		JobStatusOffline | JobStatusPaperOut |
		JobStatusBlockedDevQ | JobStatusUserIntervention
	clean := printing && job.Status&faultBits == 0
	// Progressing printing: PRINTING asal mein aage badh raha
	// hai, sirf naram fault saath hai (Canon Error bit).
	progressing := printing && SpoolJobProgressing(job.Status)
	if clean {
		if t.cleanSince.IsZero() {
			t.cleanSince = now
		}
	} else if !t.cleanSince.IsZero() {
		t.cleanFor += now.Sub(t.cleanSince)
		t.cleanSince = time.Time{}
	}
	if progressing {
		if t.progressingFrom.IsZero() {
			t.progressingFrom = now
		}
	} else if !t.progressingFrom.IsZero() {
		t.progressingFor += now.Sub(t.progressingFrom)
		t.progressingFrom = time.Time{}
	}
}

func (t *SpoolTracker) closeIntervals(now time.Time) {
	if !t.cleanSince.IsZero() {
		t.cleanFor += now.Sub(t.cleanSince)
		t.cleanSince = time.Time{}
	}
	if !t.progressingFrom.IsZero() {
		t.progressingFor += now.Sub(t.progressingFrom)
		t.progressingFrom = time.Time{}
	}
}

// CleanPrintingFor saaf PRINTING ki kul muddat hai (chal raha
// interval now tak gina jata hai).
func (t *SpoolTracker) CleanPrintingFor(now time.Time) time.Duration {
	d := t.cleanFor
	if !t.cleanSince.IsZero() && now.After(t.cleanSince) {
		d += now.Sub(t.cleanSince)
	}
	return d
}

// ProgressingPrintingFor PRINTING (naram fault ke saath bhi) ki
// kul muddat hai. Saaf PRINTING ismein bhi gina jata hai —
// dono muddatein alag-alag hadd se jaanchi jati hain.
func (t *SpoolTracker) ProgressingPrintingFor(now time.Time) time.Duration {
	d := t.progressingFor
	if !t.progressingFrom.IsZero() && now.After(t.progressingFrom) {
		d += now.Sub(t.progressingFrom)
	}
	return d
}

// Evidence tracker ki haalat ko VanishedEvidence banata hai.
func (t *SpoolTracker) Evidence(expectedPages int, printerFault string, now time.Time) VanishedEvidence {
	return VanishedEvidence{
		PagesPrinted: t.MaxPages, TotalPages: t.TotalPages,
		ExpectedPages: expectedPages, SawPrintedBit: t.SawPrintedBit,
		CleanPrintingFor:       t.CleanPrintingFor(now),
		ProgressingPrintingFor: t.ProgressingPrintingFor(now),
		PrinterFault:           printerFault,
	}
}

// Windows JOB_STATUS bits (EnumJobs JOB_INFO_1 Status).
const (
	JobStatusPaused           = 0x00000001
	JobStatusError            = 0x00000002
	JobStatusSpooling         = 0x00000008
	JobStatusPrinting         = 0x00000010
	JobStatusOffline          = 0x00000020
	JobStatusPaperOut         = 0x00000040
	JobStatusBlockedDevQ      = 0x00000200
	JobStatusUserIntervention = 0x00000400
)

// SpoolJobProgressing: job asal mein aage badh raha hai kya?
// PRINTING/SPOOLING/RENDERING bit ke saath sirf naram fault
// (Error/UserIntervention/BlockedDevQ) ho to bhi progressing
// hai — Canon status monitor print hote hue bhi Error bit
// lagata hai (ink warning / status window), aur use "atka"
// maan kar agent apna hi chhapta hua job cancel kar deta tha:
// sheet gayab, queue khali, printer phir Ready (Basit test
// 2026-12-23, dusra document). Sakht fault (Paused/Offline/
// PaperOut) ke saath progressing nahi — woh asal rukaav hai.
func SpoolJobProgressing(status uint32) bool {
	const active = JobStatusPrinting | JobStatusSpooling | 0x00004000 // PRINTING|SPOOLING|RENDERING
	const hardFault = JobStatusPaused | JobStatusOffline | JobStatusPaperOut
	return status&active != 0 && status&hardFault == 0
}

// CancelledSpoolJobOutcome agent ke khud cancel kiye spool job
// ka outcome deta hai (fault grace / stuck-queue / timeout par
// failWithCancel). Cancel pakka ho, ek bhi page na chhapa ho
// aur PRINTING kabhi dekha hi na gaya ho to print shuru hi
// nahi hua tha — NotPrinted: agent printer Ready hote hi wahi
// document khud dobara bhejega. Pehle ye haalat aam fail
// (Uncertain=false, NotPrinted=false) banti thi: dusra
// document submit hone ke baad printer offline gaya, 30s
// grace par agent ne apna hi job queue se cancel karke order
// fail kar diya, printer baad mein online aaya to queue khali
// aur sheet gayab (Basit test 2026-12-23 13:59) — 90s
// printer-ready wait sirf submit se PEHLE gate par tha,
// submit ke baad ke offline par woh kabhi chalta hi nahi tha.
// PRINTING dekha gaya ho (Canon par pagesPrinted 0 par atka
// rehta hai, sheet nikal chuki ho sakti hai), pages chhap
// chuke hon, ya cancel hi na hua ho (job baad mein flush ho
// sakta hai) to uncertain — owner-check hold, turant dobara
// kabhi nahi.
func CancelledSpoolJobOutcome(cancelled bool, pagesPrinted int, sawAnyPrinting bool) (uncertain, notPrinted bool) {
	return CancelledSpoolJobOutcomeFor(cancelled, pagesPrinted, sawAnyPrinting, 0)
}

// CancelledSpoolJobOutcomeFor observedFor ke saath: job queue
// mein 4s ya zyada raha ho toh sheet nikal chuki ho sakti hai
// (Canon PRINTING bit miss + pagesPrinted 0 par atka) — cancel
// safal hona print-na-hone ka saboot nahi. Woh uncertain hai,
// khud dobara kabhi nahi chhapega (Basit 2026-12-25 continuous
// print). Sirf kuch-pal wala job hi NotPrinted hai.
func CancelledSpoolJobOutcomeFor(cancelled bool, pagesPrinted int, sawAnyPrinting bool, observedFor time.Duration) (uncertain, notPrinted bool) {
	if !cancelled || pagesPrinted > 0 || sawAnyPrinting || observedFor >= 4*time.Second {
		return true, false
	}
	return false, true
}

// VanishedFaultGrace: job queue se gayab ho aur usi pal printer
// fault (offline/error flicker) dikhaye, par baaki saboot
// (PRINTING ki muddat/pages) poora ho, to fault ke saaf hone
// ka itna intezaar hoga. Canon har sheet ke baad kuch second
// offline flicker karta hai aur job aksar usi pal nikalta hai
// — usi pal uncertain bolne se chhapa hua order Printing par
// atka rehta tha. Fault grace ke baad bhi rahe to uncertain
// hi hoga (asal fail par jhoota Ready kabhi nahi), aur job
// queue mein wapas dikh jaye to monitoring jaari rahegi.
const VanishedFaultGrace = 15 * time.Second

// SpoolFaultGrace: fault sustained kitni der ho tab agent apna
// job cancel karke fail kare. Pehle 6s tha — pehla document
// chhapne ke baad Canon status kuch pal error/offline flicker
// karta hai, aur dusra document queue mein khada usi flicker
// par cancel ho jata tha (page queue se gayab, print kabhi
// nahi). 30s mein flicker khatm ho jata hai / printer apna
// kaam poora kar leta hai; asal fault (paper khatm/jam) par
// owner ko alert sirf ~24s der se milega, page nahi ghumega.
const SpoolFaultGrace = 30 * time.Second

// SpoolFaultCancelDue fault itni der sustained raha kya ke
// apna job cancel karke fail karna sahi hai.
func SpoolFaultCancelDue(faultFor time.Duration) bool {
	return faultFor >= SpoolFaultGrace
}

// QueueAheadProgressing: queue mein apne job ke alawa koi aur
// job asal mein aage badh raha hai kya (pehla document abhi
// chhap raha hai, dusra uske peeche khada hai)? Aisi haalat
// mein peeche khade job ka "90s bina progress = stuck" timer
// aur printer-tail fault timer nahi chalna chahiye — warna
// agent dusre document ko pehle ke khatm hone se pehle hi
// cancel kar deta tha (multi-page pehla document + dusra
// document gayab). Queue aage badh rahi hai, apna job apni
// baari par chhapega; kul hadd phir bhi monitor deadline hai.
func QueueAheadProgressing(jobs []SpoolJob, myID uint32) bool {
	for _, j := range jobs {
		if j.ID == myID || !SpoolJobProgressing(j.Status) {
			continue
		}
		// Aage ka job hadd se purana ho to woh aage nahi badh
		// raha, atka hai — peeche wale job ke stuck timer phir
		// chalne chahiye, warna woh 20-minute deadline tak
		// latka rahega. Ye hadd saaf PRINTING par bhi hai
		// (v1.3.6): passport sheet chhap jaane ke baad job
		// saaf PRINTING "1 of 0 pages" mein atka raha aur
		// peeche wala har kaam Busy ke peeche ruk gaya.
		// Hadd page-count ke saath badhti hai, isliye lamba
		// asal colour chunk beech mein atka nahi mana jata.
		if j.Status&JobStatusPrinting != 0 &&
			!j.Submitted.IsZero() &&
			time.Since(j.Submitted) >= SpoolSoftFaultLimit(max(int(j.TotalPages), 1)) {
			continue
		}
		return true
	}
	return false
}

// SpoolSoftFaultLimit: PRINTING/SPOOLING ke saath naram fault
// (Error/UserIntervention/BlockedDevQ) aur pagesPrinted bina
// badhe itni der sustained rahe to job asal mein atka mana
// jayega aur cancel hoga. Progressing maan kar hamesha
// intezaar karna bhi galat hai (ghost job Printing+Error mein
// 20-minute deadline tak latka rehta). Hadd page-count ke
// saath badhti hai kyunki Canon par pagesPrinted aksar 0 par
// atka rehta hai aur bada colour document asal mein kai
// minute le sakta hai — use beech mein cancel karna dusra
// document gayab karne jaisa hi hoga.
func SpoolSoftFaultLimit(expectedPages int) time.Duration {
	if expectedPages < 1 {
		expectedPages = 1
	}
	return 3*time.Minute + time.Duration(expectedPages-1)*time.Minute
}

// StaleOwnJobs queue mein pade woh purane job deta hai jinka
// naam hamari file se exact milta hai (pichli koshish ka atka
// job). Naya job submit karne se pehle inhe cancel karna
// lazmi hai: warna queue saaf hote hi purana job flush hokar
// wahi document dobara chhap deta hai (duplicate), aur naya
// job uske peeche Error/cancel ho sakta hai. Naam order+index
// se bandha hai, isliye dusre order/customer ka job ismein
// kabhi nahi aayega.
func StaleOwnJobs(jobs []SpoolJob, docName string) []SpoolJob {
	want := NormalizeSpoolDocument(docName)
	if want == "" {
		return nil
	}
	var out []SpoolJob
	for _, j := range jobs {
		if NormalizeSpoolDocument(j.Document) == want {
			out = append(out, j)
		}
	}
	return out
}

// ExpectedPrintedPages order settings se kul kitne page chhapne
// chahiye (pages x copies; proven duplex par sheet aadhi, par
// pagesPrinted driver kabhi page kabhi sheet ginata hai — isliye
// duplex par bhi poora page count hi rakha hai, saboot sakht rahe).
func ExpectedPrintedPages(s PrintSettings) int {
	pages := s.Pages
	if pages <= 0 {
		return 0
	}
	copies := s.Copies
	if copies < 1 {
		copies = 1
	}
	return pages * copies
}

// ValidateUpdateInfo auto-update ki suraksha jaanch hai:
//   - SHA-256 lazmi hai (khali/galat = refuse, bina checksum ke
//     download ki hui file kabhi nahi chalegi)
//   - download URL sirf https://dashboard.easemyprints.in se
//     (host allowlist — server jawab bigda/compromise ho tab bhi
//     agent kisi aur jagah se Setup nahi layega)
func ValidateUpdateInfo(info *UpdateInfo) error {
	if info == nil {
		return errors.New("no update info")
	}
	sha := strings.TrimSpace(info.SHA256)
	if len(sha) != 64 {
		return errors.New("update refused: sha256 missing or invalid")
	}
	for _, r := range sha {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F') {
			return errors.New("update refused: sha256 missing or invalid")
		}
	}
	u, err := url.Parse(strings.TrimSpace(info.DownloadURL))
	if err != nil || u.Scheme != "https" ||
		!strings.EqualFold(u.Hostname(), "dashboard.easemyprints.in") ||
		u.User != nil || (u.Port() != "" && u.Port() != "443") {
		return fmt.Errorf("update refused: download host not allowed: %s", info.DownloadURL)
	}
	return nil
}

// CapsFailed: DeviceCapabilities ke jawab fail hain kya? Fail wali
// capability cache mein kabhi nahi jayegi — warna printer 15
// minute tak galat (bw / bina paper) report hota rehta hai aur
// order galat printer ko jata hai. colourRaw/duplexRaw driver ke
// kachche jawab hain (-1 = fail), paperCount DC_PAPERNAMES count.
func CapsFailed(colourRaw, duplexRaw, paperCount int) bool {
	if colourRaw < 0 || duplexRaw < 0 {
		return true
	}
	if paperCount <= 0 {
		return true
	}
	return false
}

// VanishedNotPrinted: queue se gayab job "print shuru hi nahi
// hua" kab mana jaye. PRINTING kabhi na dikha ho, page 0 ho,
// AUR job queue mein sirf kuch pal raha ho — driver ne khada
// job hataya hai (printer offline), dobara submit surakshit
// hai. Job kai second queue mein raha ho toh sheet nikal
// chuki ho sakti hai (colour sheet spool+print mein waqt
// lagta hai, PRINTING bit miss ho sakta hai) — woh uncertain
// hai, owner-check par jayega, khud dobara kabhi nahi
// chhapega (Basit 2026-12-24: 1 sheet ke 5 print).
func VanishedNotPrinted(sawAnyPrinting bool, pagesPrinted int, observedFor time.Duration) bool {
	return !sawAnyPrinting && pagesPrinted == 0 && observedFor < 4*time.Second
}

// ============================================================
// v1.3.6 — atka PRINTING job (Basit 2026-12-26, Canon G2010):
// passport sheet chhap gayi, par job queue mein PRINTING
// "1 of 0 pages" atka raha, printer hamesha Busy, haath se
// cancel karna pada. Teen jad theen:
//   1. pages-atka ghadi har saaf-PRINTING transition par reset
//      hoti thi — Canon Error bit flicker karta hai, har
//      flicker ke baad saaf PRINTING aate hi 120s ghadi nayi
//      shuru, atka job kabhi pakda hi nahi gaya.
//   2. Naram-fault ghadi bhi flicker (saaf pal) par reset ho
//      jati thi — wahi haal.
//   3. Pages saboot poora (1 of 1 chhap chuka) hone par bhi
//      queue mein atke job ko saaf karke done bolne ka koi
//      raasta hi nahi tha; done sirf job ke gayab hone par tha.
// Neeche ki ghadi/ faisle core mein hain taaki unit test ho
// sakein; platform monitor sirf inhe chalata hai.
// ============================================================

// SpoolNoProgressLimit: PRINTING (kisi bhi roop mein — saaf ya
// naram fault ke saath) mein pagesPrinted itni der na badhe to
// job atka hai, action lazmi hai (saboot ho to queue se saaf
// karke done, warna cancel karke uncertain/owner-check —
// dobara submit khud kabhi nahi). Pehle page ke liye 120s;
// har extra expected page par 60s aur, kyunki Canon par
// pagesPrinted aksar 0 par atka rehta hai aur lamba colour
// chunk asal mein kai minute le sakta hai — use beech mein
// cancel karna sheet gayab karna hoga (confirmed multi-page
// flow). Ek-page passport/ID sheet par hadd 120s hi hai.
func SpoolNoProgressLimit(expectedPages int) time.Duration {
	if expectedPages < 1 {
		expectedPages = 1
	}
	return 120*time.Second + time.Duration(expectedPages-1)*time.Minute
}

// SpoolProgressClock monitor ki cumulative ghadi hai. Asal
// usool: ghadi SIRF pagesPrinted badhne par reset hoti hai.
// Saaf PRINTING aana, Error bit flicker hona, ya fault saaf
// hona — inmein se kuch bhi ghadi reset nahi karta, warna
// flicker wala atka job hamesha ke liye Busy chipka rehta
// hai (v1.3.6 jad). Pages ki ghadi pehle PRINTING pal se
// chalti hai: spooling ke dauraan pagesPrinted ka jump
// (kuch driver spool hote hi kul pages likh dete hain)
// printing ki static-muddat mein nahi gina jayega.
type SpoolProgressClock struct {
	maxPages       int
	pagesChangedAt time.Time // aakhri pages-badhne ka pal (ya pehla PRINTING)
	printingSeen   bool
	softFaultSince time.Time // pehla naram-fault progressing pal
}

// NewSpoolProgressClock watcher ke dekhe maxPages se shuru
// hota hai, taaki monitor ka pehla poll purane pages ko
// "abhi badha" samajh kar ghadi reset na kar de.
func NewSpoolProgressClock(maxPages int) SpoolProgressClock {
	return SpoolProgressClock{maxPages: maxPages}
}

// Observe ek poll ki haalat note karta hai.
func (c *SpoolProgressClock) Observe(status uint32, pagesPrinted int, now time.Time) {
	printing := status&JobStatusPrinting != 0
	if printing && !c.printingSeen {
		c.printingSeen = true
		if c.pagesChangedAt.IsZero() {
			c.pagesChangedAt = now
		}
	}
	if pagesPrinted > c.maxPages {
		c.maxPages = pagesPrinted
		if c.printingSeen {
			// Asal progress: dono ghadiyan nayi. Naram-fault
			// ghadi bhi sirf yahin reset hoti hai — flicker
			// (saaf pal) par kabhi nahi.
			c.pagesChangedAt = now
			c.softFaultSince = time.Time{}
		}
	}
	const softBits = JobStatusError | JobStatusUserIntervention | JobStatusBlockedDevQ
	if SpoolJobProgressing(status) && status&softBits != 0 && c.softFaultSince.IsZero() {
		c.softFaultSince = now
	}
}

// PagesStaticFor pagesPrinted kitni der se nahi badha
// (PRINTING shuru hone ke baad se). PRINTING kabhi na dikha
// ho to 0 — queue mein khade job ki ye ghadi nahi hai, uske
// liye 90s stuck timer alag hai.
func (c *SpoolProgressClock) PagesStaticFor(now time.Time) time.Duration {
	if !c.printingSeen || c.pagesChangedAt.IsZero() || !now.After(c.pagesChangedAt) {
		return 0
	}
	return now.Sub(c.pagesChangedAt)
}

// NoProgressDue: PRINTING kisi bhi roop mein chal raha hai
// (caller abhi ki haalat deta hai) aur pages hadd bhar static
// hain — action ka waqt hai. Saaf/naram ka farq nahi: flicker
// ghadi ko bacha nahi sakta.
func (c *SpoolProgressClock) NoProgressDue(currentlyPrinting bool, expectedPages int, now time.Time) bool {
	return currentlyPrinting &&
		c.PagesStaticFor(now) >= SpoolNoProgressLimit(expectedPages)
}

// SoftFaultDue: naram fault (Canon Error bit) ke saath
// progressing job pages bina badhe hadd paar kar gaya.
// Ghadi cumulative hai: beech ke saaf pal use reset nahi
// karte, sirf pages badhna karta hai. Caller abhi ki haalat
// mein progressing+naram-fault hona bhi jaanchega; saaf
// PRINTING mein atka job NoProgressDue pakadta hai.
func (c *SpoolProgressClock) SoftFaultDue(expectedPages int, now time.Time) bool {
	if c.softFaultSince.IsZero() {
		return false
	}
	base := c.softFaultSince
	if c.pagesChangedAt.After(base) {
		base = c.pagesChangedAt
	}
	return !now.Before(base.Add(SpoolSoftFaultLimit(expectedPages)))
}

// InQueueProofStaticFor: pages saboot poora hone ke baad
// pages itni der static rahein tabhi queue wala job saaf
// hoga. Kuch driver page shuru hote hi pagesPrinted badha
// dete hain; turant cancel karne se sheet aadhi reh sakti
// hai. 15s static + PRINTING muddat ka saboot mil kar woh
// khatra band karte hain, aur atka job bhi Busy chipka nahi
// rehta.
const InQueueProofStaticFor = 15 * time.Second

// InQueueProofMinPrintingFor in-queue proof-clear ke liye
// PRINTING muddat ki kam se kam hadd hai. Kuch driver page
// shuru hote hi pagesPrinted badha dete hain, sheet asal mein
// uske baad bhi kai second chhapti rehti hai (colour A4) —
// sirf pages saboot + 15s static par cancel karne se sheet
// aadhi kat sakti hai aur done jhoota hoga. Isliye pehle page
// par 30s aur har extra page par 15s aur: atka job Busy kuch
// der aur dikhega, par sheet kabhi nahi kategi. Ye hadd
// no-progress hadd (120s+) se hamesha pehle aati hai.
func InQueueProofMinPrintingFor(expectedPages int) time.Duration {
	if expectedPages < 1 {
		expectedPages = 1
	}
	floor := 30*time.Second + time.Duration(expectedPages-1)*15*time.Second
	if ev := MinPrintingEvidenceFor(expectedPages, true); ev > floor {
		return ev
	}
	return floor
}

// InQueueProofClear: job ab bhi queue mein PRINTING hai, par
// print poora hone ka saboot pakka hai kya — tab monitor apna
// job ID+naam verify karke cancel karega, queue se gaya
// confirm karke done (nil) dega; cancel fail ho tab bhi done
// hi hoga aur job reaper list mein jayega (dobara submit
// kabhi nahi, duplicate guard jyon ka tyon). Shartein:
//   - expected pages pata hon aur maxPages wahan pahunch chuka ho
//   - PRINTING muddat ka saboot InQueueProofMinPrintingFor se
//     kam na ho (queue se cancel karna gayab job ko done
//     bolne se zyada sakht kaam hai)
//   - pages InQueueProofStaticFor se static hon
//   - printer/job sakht fault mein na ho (offline/paused/
//     jam par sheet asal mein ruki ho sakti hai — woh
//     fault-grace wala purana raasta hi chalega). Paper-out
//     ismein NAHI hai (v1.3.7): aakhri sheet ke baad tray
//     khali hona aam hai, aur Canon print ke baad paper-out
//     bit chipka deta hai — use rokne se chhapa hua job
//     queue mein atka raha, Busy/"Paper finished" hamesha
//     (Basit 2026-12-26 00:56). Pages saboot + PRINTING
//     muddat + static time hi asal shartein hain.
//   - job abhi PRINTING roop mein ho (khada/paused job is
//     raaste se kabhi saaf nahi hoga)
//
// Saboot na ho to false: purana uncertain/owner-check raasta
// hi chalega, jhoota done kabhi nahi.
func InQueueProofClear(maxPages, expectedPages int, printingFor, pagesStaticFor time.Duration, printerFault string, currentlyPrinting bool) bool {
	if expectedPages <= 0 || maxPages < expectedPages {
		return false
	}
	if !currentlyPrinting ||
		(printerFault != "" && printerFault != "paper_out") {
		return false
	}
	if printingFor < InQueueProofMinPrintingFor(expectedPages) {
		return false
	}
	return pagesStaticFor >= InQueueProofStaticFor
}

// IsOwnSpoolDocument: ye queue job hamara bheja hua hai kya?
// Naam ka pattern docFileName se bandha hai:
// EaseMyPrints-<order>-doc<index>.pdf (order hissa khali nahi,
// index sirf ank). Reaper sirf isi pattern wale job ko haath
// lagata hai — dusre app/customer ka job kabhi nahi, chahe
// woh kitna hi atka kyun na ho. Test page (test-page.pdf)
// is pattern mein nahi hai: woh monitored PrintPDF se jata
// hai aur uska atka job wahi monitor saaf karta hai.
func IsOwnSpoolDocument(doc string) bool {
	name := NormalizeSpoolDocument(doc)
	const prefix = "easemyprints-"
	const suffix = ".pdf"
	if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, suffix) {
		return false
	}
	mid := name[len(prefix) : len(name)-len(suffix)]
	i := strings.LastIndex(mid, "-doc")
	if i <= 0 { // order hissa lazmi hai
		return false
	}
	digits := mid[i+len("-doc"):]
	if digits == "" {
		return false
	}
	for _, r := range digits {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// StuckOwnJobAgeLimit: apna job itna purana ho jaye to woh
// asal print nahi, atka hai. Wahi page-count wali hadd jo
// Classify aur soft-fault cancel mein hai, taaki lamba asal
// colour print beech mein atka na mana jaye. TotalPages 0
// ho (Canon "1 of 0 pages") to pagesPrinted hi kam se kam
// page-count hai.
func StuckOwnJobAgeLimit(j SpoolJob) time.Duration {
	pages := max(int(j.TotalPages), int(j.PagesPrinted), 1)
	return SpoolSoftFaultLimit(pages)
}

// ReapableStuckJob: heartbeat scan par ye job cancel retry ke
// layak hai kya? Ye post-completion reaper hai: order done/
// fail ho chuka, agent restart/update ho gaya, ya monitor ka
// cancel fail hua — journal mein job ho ya na ho, naam-pattern
// + printed saboot + umar hadd se purana atka apna job saaf
// hoga, warna woh hamesha Busy/QueueError chipka kar agle
// order rokta rahega (update ke baad purana atka job bhi).
// Shartein sakht hain:
//   - naam hamara pattern ho (dusre ka job kabhi nahi)
//   - Submitted pata ho aur umar hadd paar ho (taaza job
//     asal print ho sakta hai, use kabhi haath nahi)
//   - printed saboot ho: PRINTED/COMPLETE bit, ya pages kul
//     pages tak, ya TotalPages pata na ho (Canon 0 deta hai)
//     to kam se kam 1 page chhapa ho aur job ab bhi PRINTING
//     mein ho bina sakht fault ke (paper-out/paused/offline
//     par sheet ruki ho sakti hai, owner use poora karega)
//
// Saboot na ho (pages 0, Canon ka aam haal) to reaper haath
// nahi lagayega: Classify umar-hadd par Error/QueueError
// dikhayega aur owner queue saaf karega — bina saboot cancel
// karke asal print kaatna duplicate/gayab dono se bura hai.
func ReapableStuckJob(j SpoolJob, now time.Time) bool {
	if !IsOwnSpoolDocument(j.Document) {
		return false
	}
	if j.Submitted.IsZero() || now.Sub(j.Submitted) < StuckOwnJobAgeLimit(j) {
		return false
	}
	const printedBits = 0x00000080 | 0x00001000 // PRINTED|COMPLETE
	if j.Status&printedBits != 0 {
		return true
	}
	if j.TotalPages > 0 && j.PagesPrinted >= j.TotalPages {
		return true
	}
	if j.TotalPages == 0 && j.PagesPrinted >= 1 &&
		j.Status&JobStatusPrinting != 0 {
		// PaperOut yahan rok nahi hai (v1.3.7): chhapi sheet
		// ke baad Canon paper-out bit chipka deta hai aur
		// job kabhi reap hi nahi hota tha. Paused/Offline
		// par sheet asal mein ruki ho sakti hai, woh rok hai.
		const hardFault = JobStatusPaused | JobStatusOffline
		return j.Status&hardFault == 0
	}
	return false
}
