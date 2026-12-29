package core

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

// RawPrinter platform layer se aata hai (Windows EnumPrinters).
type RawPrinter struct {
	Name       string
	DriverName string
	PortName   string
	IsDefault  bool
	StatusBits uint32 // PRINTER_STATUS_* bits
	// Attributes PRINTER_INFO_2.Attributes (PRINTER_ATTRIBUTE_*).
	// USB/network printer disconnect ya band hone par Windows
	// aksar StatusBits mein OFFLINE bit NAHI deta (status 0 =
	// Ready lagta hai) — asal ishara yahin
	// PRINTER_ATTRIBUTE_WORK_OFFLINE mein aata hai, wahi jo
	// Windows Settings mein printer ko "Offline" dikhata hai.
	// Ye field pehle padha hi nahi jata tha, isliye disconnect
	// ke baad bhi dono printer dashboard par Ready dikhte the
	// (Basit, 2026-12-23 04:55).
	Attributes uint32
	QueueCount int
	// JobStatuses queue ke har job ke JOB_STATUS_* bits hain
	// (Windows EnumJobs, sirf QueueCount > 0 par bhare jate hain).
	// nil = job-level jaankari nahi mili (EnumJobs fail / dusra OS).
	// Asal printing sirf yahin se pakki hoti hai: printer-level
	// BUSY/PRINTING bits spooler atke hue queue par bhi laga deta
	// hai, isliye woh akela Busy ka saboot nahi hai (v1.1.4).
	JobStatuses []uint32
	// Jobs queue ke jobon ki poori jaankari hai (EnumJobs:
	// status + pages + Submitted UTC). JobStatuses se zyada
	// sach yahin hai: PRINTING+Error wala job asal mein chhap
	// raha hai ya ghanton se atka ghost hai, ye uski umar
	// (Submitted) aur pages se pata chalta hai. Khali ho to
	// Classify JobStatuses par wapas girta hai.
	Jobs []SpoolJob
	// Now Classify ke liye "abhi" ka pal (zero = time.Now()).
	// Test mein waqt apne haath mein rakhne ke liye.
	Now        time.Time
	Colour     bool
	Duplex     bool
	PaperNames []string // driver ke paper naam
}

// Windows PRINTER_STATUS bits
const (
	stPaused          = 0x00000001
	stError           = 0x00000002
	stPendingDeletion = 0x00000004
	stPaperJam        = 0x00000008
	stPaperOut        = 0x00000010
	stPaperProblem    = 0x00000040
	stOffline         = 0x00000080
	stBusy            = 0x00000200
	stPrinting        = 0x00000400
	stNotAvailable    = 0x00001000
	stDoorOpen        = 0x00400000
	stTonerLow        = 0x00020000
	stNoToner         = 0x00040000
	stServerUnknown   = 0x00800000
)

// Windows PRINTER_ATTRIBUTE bits (PRINTER_INFO_2.Attributes)
const (
	// attrWorkOffline: printer offline hai / "Use Printer
	// Offline" laga hai. USB cable nikle ya printer band ho to
	// spooler/port-monitor yehi bit lagata hai, StatusBits aksar
	// 0 hi rehta hai — disconnect pakadne ka asal ishara ye hai.
	attrWorkOffline = 0x00000400
)

// Windows JOB_STATUS bits (EnumJobs / JOB_INFO_1.Status)
const (
	jobPaused           = 0x00000001
	jobError            = 0x00000002
	jobDeleting         = 0x00000004
	jobSpooling         = 0x00000008
	jobPrinting         = 0x00000010
	jobOffline          = 0x00000020
	jobPaperOut         = 0x00000040
	jobPrinted          = 0x00000080
	jobDeleted          = 0x00000100
	jobBlockedDevQ      = 0x00000200
	jobUserIntervention = 0x00000400
	jobRestart          = 0x00000800
	jobComplete         = 0x00001000
	jobRetained         = 0x00002000
	jobRenderingLocally = 0x00004000
	// In bits ke saath PRINTING wala job bhi asal mein nahi
	// chhap raha — atka hua hai, Busy nahi banana chahiye.
	jobNotReallyPrinting = jobPaused | jobError | jobDeleting | jobOffline |
		jobPaperOut | jobPrinted | jobDeleted | jobBlockedDevQ |
		jobUserIntervention | jobComplete | jobRetained
)

var virtualHints = []string{
	"microsoft print to pdf", "microsoft xps", "fax", "onenote",
	"send to onenote", "adobe pdf", "pdfcreator", "cutepdf", "foxit pdf",
	"wondershare pdf", "pdf24", "dopdf", "nitro pdf",
}

// PendingDeletion: owner ne printer Windows se delete kar
// diya hai. Queue mein atka job ho toh Windows use enumeration
// mein PRINTER_STATUS_PENDING_DELETION bit ke saath rakhta hai
// jab tak queue saaf na ho jaye — woh printer computer par
// hai hi nahi, dashboard list/order selection mein kabhi
// nahi aana chahiye (Basit, 2026-12-25: delete kiya Canon
// G4080 dashboard par Offline + stuck-job dikh raha tha,
// kyunki ye bit sirf Offline bankar aage jata tha).
func PendingDeletion(r RawPrinter) bool {
	return r.StatusBits&stPendingDeletion != 0
}

func IsVirtualPrinter(name string) bool {
	n := strings.ToLower(name)
	for _, h := range virtualHints {
		if strings.Contains(n, h) {
			return true
		}
	}
	return false
}

// normalizePaperSizes driver ke paper naamon ko server ke canonical
// naamon mein badalta hai (server sirf A4/A3/A5/Letter/Legal/4x6/
// 5x7/6x8/8x10 rakhta hai — "A4 210 x 297 mm" jaisa naam wahan
// filter ho jata, isliye yahin saaf karke bhejo).
func normalizePaperSizes(names []string) []string {
	out := []string{}
	seen := map[string]bool{}
	add := func(v string) {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	for _, n := range names {
		pl := strings.ToLower(strings.TrimSpace(n))
		compact := strings.NewReplacer(" ", "", "×", "x", "*", "x").Replace(pl)
		switch {
		case hasPaper([]string{pl}, "a3") || strings.Contains(compact, "297x420"):
			add("A3")
		case hasPaper([]string{pl}, "a4") || strings.Contains(compact, "210x297"):
			add("A4")
		case hasPaper([]string{pl}, "a5") || strings.Contains(compact, "148x210"):
			add("A5")
		case strings.Contains(pl, "letter") || strings.Contains(compact, "8.5x11") || strings.Contains(compact, "216x279"):
			add("Letter")
		case strings.Contains(pl, "legal") || strings.Contains(compact, "8.5x14") || strings.Contains(compact, "216x356"):
			add("Legal")
		case strings.Contains(compact, "4x6") || strings.Contains(compact, "10x15") || strings.Contains(compact, "102x152"):
			add("4x6")
		case strings.Contains(compact, "5x7") || strings.Contains(compact, "13x18") || strings.Contains(compact, "127x178"):
			add("5x7")
		case strings.Contains(compact, "6x8") || strings.Contains(compact, "15x20") || strings.Contains(compact, "152x203"):
			add("6x8")
		case strings.Contains(compact, "8x10") || strings.Contains(compact, "20x25") || strings.Contains(compact, "203x254"):
			add("8x10")
		}
	}
	return out
}

func hasPaper(papers []string, wants ...string) bool {
	for _, p := range papers {
		pl := strings.ToLower(strings.TrimSpace(p))
		for _, w := range wants {
			if pl == w || strings.HasPrefix(pl, w+" ") || strings.HasPrefix(pl, w+"(") {
				return true
			}
		}
	}
	return false
}

func supportsPhotoPaper(papers []string) bool {
	for _, p := range papers {
		pl := strings.ToLower(p)
		if strings.Contains(pl, "4x6") || strings.Contains(pl, "4 x 6") ||
			strings.Contains(pl, "10x15") || strings.Contains(pl, "10 x 15") ||
			strings.Contains(pl, "5x7") || strings.Contains(pl, "5 x 7") ||
			strings.Contains(pl, "photo") {
			return true
		}
	}
	return false
}

// Classify raw printer ko dashboard Printer banata hai.
func Classify(r RawPrinter) Printer {
	a3 := hasPaper(r.PaperNames, "a3")
	photo := r.Colour && supportsPhotoPaper(r.PaperNames)
	kind := "bw"
	switch {
	case a3:
		kind = "a3"
	case strings.Contains(strings.ToLower(r.Name+" "+r.DriverName), "photo"):
		kind = "photo"
	case r.Colour:
		kind = "colour"
	}
	p := Printer{
		Name: r.Name, Kind: kind, PaperSizes: normalizePaperSizes(r.PaperNames),
		IsDefault: r.IsDefault, QueueCount: r.QueueCount, Port: r.PortName,
		Colour: r.Colour, A3: a3, Photo: photo, Duplex: r.Duplex,
		AutoDuplex:   ProvenAutoDuplex(r.Name, r.DriverName, r.Duplex),
		PaperStatus:  "unknown",
		Capabilities: PrinterCapabilities{Color: r.Colour, Duplex: r.Duplex, Photo: photo},
	}
	// Queue mein error/atka job hai kya (EnumJobs job-level bits)?
	// jobOffline akela printer ko Offline NAHI banata (purana atka
	// job ye bit chipka kar rakh sakta hai jab printer wapas online
	// ho) — lekin QueueError zaroor hai: naya order/test is queue
	// ke peeche nahi jayega. Asal disconnect neeche printer-level
	// WORK_OFFLINE/status bit se Offline banta hai.
	// Ek chhoot lazmi hai: PRINTING ke saath sirf naram fault
	// (Error/UserIntervention/BlockedDevQ) wala TAAZA job asal
	// mein chhap raha hai — Canon status monitor print hote hue
	// bhi Error bit lagata hai. Use QueueError/Error bolne se
	// har sheet ke beech dashboard par printer Error/Offline
	// flap karta tha aur agla document gate par ruk jata tha.
	// Wahi job hadd se purana ho (softFaultBusyAge paar) to woh
	// atka ghost hai: QueueError + Error hi sahi hai.
	for _, j := range r.queueJobs() {
		if progressingPrintingJob(j, r.now()) {
			if j.Status&(jobError|jobUserIntervention|jobBlockedDevQ) != 0 {
				p.SoftFaultPrinting = true
			}
			continue
		}
		js := j.Status
		if js&(jobError|jobUserIntervention|jobBlockedDevQ|jobOffline) != 0 ||
			(js&jobPrinting != 0 && js&jobNotReallyPrinting != 0) ||
			stuckPrintingJob(j, r.now()) {
			// Aakhri shart v1.3.6: saaf PRINTING job bhi
			// umar-hadd paar kar jaye to atka hai —
			// QueueError + Error, jhoota Busy hamesha nahi.
			p.QueueError = true
			break
		}
	}
	// Basit ka locked rule (2026-12-23):
	//   offline printer        -> sirf Offline (queue kuch bhi ho)
	//   online + asal printing -> Busy
	//   online + aam queued jobs (koi error nahi)
	//                          -> Ready, queueCount alag field mein
	//   online + koi job nahi  -> Ready
	// Paper jam / paper out / error apni fault haalat hi rahenge.
	// Queue mein ERROR/atka job ho to status Error hi hoga, Ready
	// KABHI nahi (2026-12-23 ghost-printer case): purana ghost
	// driver (asal printer hai hi nahi) queue mein 1 error job ke
	// saath Ready report hota raha, server/test print usi ko
	// chunta raha aur har job Error hota raha, jabki asal Ready
	// printer paas khada tha. Error label + QueueError dono se
	// routing/test selection use chhod kar safe printer chunti hai.
	// Queue ginati asal jobs se (Basit 2026-12-24 22:59: tile
	// par 2 jobs, popup mein 1 job — cJobs mein printed/
	// retained/deleted purane job bhi gine ja sakte hain).
	// EnumJobs ki jaankari ho toh sirf zinda job gino; na ho
	// toh cJobs hi sach hai.
	if jobs := r.queueJobs(); len(jobs) > 0 {
		active := 0
		for _, j := range jobs {
			if j.Status&(jobPrinted|jobDeleted|jobComplete) == 0 {
				active++
			}
		}
		p.QueueCount = active
	}
	b := r.StatusBits
	p.Paused = b&stPaused != 0
	// Asal printing saboot status se alag rakho: offline/error
	// bit ke saath bhi job asal mein chhap raha ho sakta hai
	// (Canon status monitor), aur flap damping ko wahi farq
	// chahiye — warna hold ki ghadi print ke beech se chal
	// padti thi aur sheet nikalte hi Offline leak hota tha.
	printing := activelyPrinting(r)
	p.JobPrinting = printing
	// Paper-out bit ke saath taaza PRINTING job (v1.3.7):
	// Canon sheet chhapte/chhapne ke baad paper-out chipka
	// deta hai; print chal raha ho to Busy hi sach hai,
	// jhoota "Paper finished" nahi. Umar-hadd paar wala
	// atka job ismein nahi aata — woh paper_out/error hi
	// dikhega.
	printingPaperOut := false
	for _, j := range r.queueJobs() {
		if j.Status&jobPrinting != 0 &&
			j.Status&(jobPaused|jobOffline|jobDeleted|jobPrinted|jobComplete) == 0 &&
			!j.Submitted.IsZero() &&
			r.now().Sub(j.Submitted) < SpoolSoftFaultLimit(max(int(j.TotalPages), 1)) {
			printingPaperOut = true
			break
		}
	}
	switch {
	case b&(stOffline|stNotAvailable|stServerUnknown|stPendingDeletion) != 0 ||
		r.Attributes&attrWorkOffline != 0:
		// Offline jab Windows khud bole: PRINTER_STATUS_OFFLINE /
		// NOT_AVAILABLE / SERVER_UNKNOWN / PENDING_DELETION, ya
		// Attributes mein WORK_OFFLINE. Aakhri wala sabse zaroori
		// hai — USB printer disconnect/band hone par StatusBits
		// aksar 0 rehta hai (Ready jaisa) aur sirf WORK_OFFLINE
		// bit aata hai; woh na padhne se disconnect printer
		// dashboard par Ready dikhta raha (2026-12-23 04:55).
		// Queue job ka Error hona akela offline NAHI banata (woh
		// QueueError + status Error hai, neeche). Canon par
		// manual-duplex prompt / paper mismatch mein job
		// Printing -> Error hota hai, printer status jawab dena
		// band kar deta hai aur Windows/WSD port use offline
		// mark kar deta hai — wahi bit yahan aata hai. Koi
		// sticky state nahi: agli scan mein bit saaf ho to
		// printer foran Ready report hota hai.
		p.Status = "offline"
		p.AlertMessage = "Printer offline"
	case b&stPaperJam != 0:
		p.Status = "paper_jam"
		p.AlertMessage = "Paper jam"
	case b&stPaperOut != 0 && !printing && !printingPaperOut:
		p.Status = "paper_out"
		p.PaperStatus = "out"
		p.AlertMessage = "Paper finished"
	case b&(stDoorOpen|stNoToner) != 0:
		p.Status = "error"
		p.AlertMessage = "Printer error"
	case b&stError != 0 && !printing:
		// Printer-level Error bit akela, jab koi job asal mein
		// chhap raha ho, Busy ko nahi rokega: Canon status
		// monitor print hote hue bhi Error bit lagata hai aur
		// dashboard har sheet par Error/Offline flap karta tha.
		// Koi job na chhap raha ho to Error hi sach hai.
		p.Status = "error"
		p.AlertMessage = "Printer error"
		// Queue saaf ho to ye Canon ki sheet-baad error-tail
		// ho sakti hai (naram): print ke turant baad kuch
		// second damp hogi. Atki queue saath ho to sakht
		// error hai, kabhi damp nahi (ghost rule).
		p.SoftError = !p.QueueError
	case p.QueueError && !printing && !printingPaperOut:
		// Queue atki hai aur asal printing bhi nahi ho rahi:
		// Error, Ready kabhi nahi. (Asal printing chal rahi ho
		// aur peeche error job ho to Busy sach hai; QueueError
		// flag phir bhi naye order ko is queue par rokta hai.)
		p.Status = "error"
		p.AlertMessage = "Stuck job in print queue — clear the queue in Windows printer settings"
	case p.Paused:
		// Windows mein paused printer print nahi kar raha, isliye
		// Busy nahi — Ready + wajah. Local Paused flag test print
		// aur order print ko is par job bhejne se rokta hai.
		p.Status = "ready"
		p.AlertMessage = "Printer paused in Windows"
	case printing || printingPaperOut:
		p.Status = "busy"
		p.JobPrinting = true
	default:
		p.Status = "ready"
	}
	if p.Status == "busy" {
		p.Printing = true
	}
	if b&stPaperProblem != 0 && p.PaperStatus == "unknown" {
		p.PaperStatus = "low"
	}
	return p
}

// activelyPrinting: printer asal mein chhap raha hai kya?
//
// Saboot sirf job-level hai (EnumJobs): koi job JOB_STATUS_PRINTING
// mein ho aur usi job par paused/offline/paper-out jaisi sakht
// atki haalat na ho. Sirf naram Error bit (Canon status monitor
// print hote hue lagata hai) Busy nahi rokta, jab tak job taaza
// ho (progressingPrintingJob). Queue mein khade, spooling, sirf
// error ya retained jobs Busy nahi banate.
//
// Printer-level PRINTER_STATUS_BUSY / PRINTING bits akela saboot
// NAHI hain — Windows spooler atke hue queue (maslan 7 purane jobs,
// printer band tha) par bhi ye bits laga deta hai, aur wahi
// dashboard par galat "Printers busy 1" dikhata tha. Sirf ek
// halki chhoot: queue khali ho aur PRINTING bit ho (direct print /
// job abhi-abhi nikla) to Busy mano. Queue ho par job-level
// jaankari na mile to bhi jhoota Busy nahi — Ready + queueCount.
func (r RawPrinter) now() time.Time {
	if !r.Now.IsZero() {
		return r.Now
	}
	return time.Now()
}

// queueJobs job-level jaankari ek shakl mein deta hai: Jobs
// (poori jaankari) ho to wahi, warna JobStatuses se bane job
// (Submitted pata nahi).
func (r RawPrinter) queueJobs() []SpoolJob {
	if len(r.Jobs) > 0 {
		return r.Jobs
	}
	out := make([]SpoolJob, len(r.JobStatuses))
	for i, js := range r.JobStatuses {
		out[i] = SpoolJob{Status: js}
	}
	return out
}

// progressingPrintingJob: ye job asal mein chhap raha hai kya,
// naram fault (Canon Error bit) ke saath bhi? Sakht fault
// (Paused/Offline/PaperOut/Deleted/Printed…) ho to nahi.
// Job hadd se purana ho jaye to woh chhap nahi raha, atka hai
// — hadd page count ke saath badhti hai (SpoolSoftFaultLimit,
// wahi jo monitor cancel ke liye hai), taaki bada chunk print
// hote hue Error na ban jaye aur ghanton purana ghost Busy
// bhi na dikhe. Ye umar-hadd v1.3.6 se saaf PRINTING par bhi
// hai: passport sheet chhap jaane ke baad job saaf PRINTING
// "1 of 0 pages" mein atka raha aur printer hamesha Busy
// dikhta raha, kyunki saaf PRINTING ki koi umar-hadd hi nahi
// thi. Lamba asal colour print agent ke apne print ke dauraan
// flap damping se Busy hi rehta hai (printingHere), isliye
// hadd paar hone par bhi woh beech mein Error nahi banta;
// hadd ke baad bhi queue mein pada job atka hi hai aur
// Error/QueueError hi sach hai. Submitted pata na ho (purana
// caller/test) to taaza mana jata hai.
func progressingPrintingJob(j SpoolJob, now time.Time) bool {
	if j.Status&jobPrinting == 0 {
		return false
	}
	const hardFault = jobPaused | jobDeleting | jobOffline |
		jobPaperOut | jobPrinted | jobDeleted | jobComplete | jobRetained
	if j.Status&hardFault != 0 {
		return false
	}
	if j.Submitted.IsZero() {
		return true
	}
	return now.Sub(j.Submitted) < SpoolSoftFaultLimit(max(int(j.TotalPages), 1))
}

// stuckPrintingJob: PRINTING bit hai par umar-hadd paar ho
// chuki hai — job chhap nahi raha, queue mein atka hai.
// Classify ise QueueError dega (Busy kabhi nahi), chahe job
// saaf PRINTING hi kyun na ho (v1.3.6 passport case).
func stuckPrintingJob(j SpoolJob, now time.Time) bool {
	return j.Status&jobPrinting != 0 && !j.Submitted.IsZero() &&
		now.Sub(j.Submitted) >= SpoolSoftFaultLimit(max(int(j.TotalPages), 1))
}

func activelyPrinting(r RawPrinter) bool {
	for _, j := range r.queueJobs() {
		if progressingPrintingJob(j, r.now()) {
			return true
		}
	}
	if len(r.queueJobs()) == 0 && r.QueueCount == 0 && r.StatusBits&stPrinting != 0 {
		return true
	}
	return false
}

// PrinterFlapHold: print ke baad ki offline/error tail kitni
// der roki jaye. Canon (khaaskar WSD/USB status monitor) har
// sheet ke baad kuch second ke liye WORK_OFFLINE/offline ya
// Error bit laga deta hai, phir khud saaf ho jata hai —
// dashboard par printer har sheet par Offline/Ready flap
// karta tha aur owner ko lagta tha printer band ho gaya,
// jabki print chal raha tha.
//
// Ghadi kab se chalti hai, yahi v1.2.7 ki bachi hui jad thi:
// hold pehle offline SCAN se ginna jata tha, aur Canon offline
// bit aksar print ke BEECH mein hi laga deta hai. Lambi sheet
// (colour A4) mein woh ghadi print khatm hone se pehle hi
// 15s paar kar jati thi, isliye sheet nikalte hi bachi hui
// tail bina damping ke Offline bankar dashboard par gayi
// (Basit test 2026-12-23 14:50, v1.2.7 — damping ke baad bhi
// har print ke baad kuch second Offline). Ab ghadi tab se
// chalti hai jab asal printing ka saboot (queue mein
// progressing PRINTING job, Printer.JobPrinting) khatm ho —
// print ke beech ka offline bit jhootha hai, woh ghadi shuru
// hi nahi karta. Asal disconnect print ke turant baad ho to
// Offline tail-hold ke baad pakka dikhega; idle disconnect
// (haal ka print nahi) kabhi damp nahi hota, woh agle scan
// par hi Offline hai.
//
// Kul stacking hisaab (v1.2.9, Basit 15:09): agent hold 12s
// hi asal jad ka ilaaj hai. Undamped Offline report ke saath
// OfflineSinceAt (tail ka pehla scan) jata hai, isliye server
// (8s hold, sirf bina-stamp purane agent par) aur dashboard
// (10s grace, stamp se ginna) ke hold iske UPAR nahi judte —
// overlap hote hain. Print ke turant baad asal disconnect:
// scan <=5s + hold 12s + heartbeat <=2s + dashboard poll
// <=1s = zyada se zyada ~20s, aam taur par ~15-17s. Idle
// disconnect: scan+heartbeat+poll <= ~8s. Print ke BEECH
// disconnect par PrintPDF ka fault monitor pehle job fail
// karta hai (~30s grace), phir tail hold 12s — kul ~45s,
// ye tradeoff sach hai, chhupaya nahi gaya.
const PrinterFlapHold = 12 * time.Second

// printerFlapRecentPrint: print activity itni der pehle tak
// hui ho to offline/error tail ko flap mana ja sakta hai
// (aakhri sheet nikalne ke baad ka flicker, jab agent ka
// current job bhi khatm ho chuka ho). Idle printer ka
// disconnect ismein kabhi nahi aata — woh foran Offline hi
// dikhega (Basit ka sach wala rule: disconnected printer
// Ready kabhi nahi). Tail ek baar damp hona shuru ho jaye to
// woh hold poora hone tak damp rehti hai, chahe beech mein
// ye recent-window khatm ho jaye (TailDamped) — warna
// error/offline badalti tail window khatm hote hi leak hoti
// thi, hold bacha hone ke baad bhi.
const printerFlapRecentPrint = 30 * time.Second

// PrinterFlapState ek printer ki flap-damping yaad hai.
type PrinterFlapState struct {
	LastGoodStatus string // ready|busy
	LastGoodAt     time.Time
	LastBusyAt     time.Time
	// LastPrintAt aakhri print activity ka pal hai: Busy scan,
	// asal printing saboot wala scan (JobPrinting), agent ka
	// chal raha job (printingHere scan), ya agent ka khud
	// bheja print (NotePrintActivity — test print / order
	// document). v1.2.6 ki jad yahi thi: damping sirf aakhri
	// Busy SCAN se ginni jati thi. Lamba print ho to Busy scan
	// purana pad jata tha, aur chhota/test print 5s scan ke
	// beech nikal jaye to Busy kabhi dikha hi nahi — dono
	// haal mein sheet nikalte hi flap bina damping ke Offline
	// bankar gaya (Basit test 2026-12-23 14:35, v1.2.6).
	LastPrintAt time.Time
	// OfflineSince tail (offline ya naram Error) ke pehle
	// scan ka pal hai — lekin sirf tab ka jab asal printing
	// saboot khatm ho chuka ho. Print ke beech ke offline
	// scan ise nahi lagate (v1.2.7 jad, upar PrinterFlapHold).
	OfflineSince time.Time
	// TailDamped: chal rahi tail asal mein damp ho rahi hai
	// (recent print par shuru hui thi). Iske bina recent-
	// window khatm hote hi badalti error/offline tail hold
	// ke beech mein leak ho jati thi. Idle disconnect par ye
	// kabhi nahi lagta, isliye woh foran Offline hi rehta hai.
	TailDamped bool
}

// NotePrintActivity agent ke khud bheje print ko flap yaad
// mein darj karta hai (test print shuru/khatm, order document
// chhapa). Scan par Busy dikha ho ya na dikha ho, iske baad
// ke kuch-second offline flicker ko flap mana jayega. Print
// activity maujoodgi ka saboot hai, isliye purani tail ghadi
// bhi saaf hoti hai — sheet ke baad ki tail ko poora hold
// milega, aadha bacha hua nahi.
func NotePrintActivity(st *PrinterFlapState, now time.Time) {
	if st == nil {
		return
	}
	st.LastPrintAt = now
	st.OfflineSince = time.Time{}
	st.TailDamped = false
	if st.LastGoodStatus == "" {
		// Print gaya hai matlab printer haal mein maujood tha;
		// scan yaad khali ho (agent abhi utha) tab bhi held
		// haalat Ready hogi, Offline nahi.
		st.LastGoodStatus = "ready"
		st.LastGoodAt = now
	}
}

// DampPrinterFlap taaza scan ki haalat ko flap-damping se
// guzarta hai. printingHere = agent ka apna print abhi asal
// mein is printer par chal raha hai (PrintPDF ke andar;
// order ke download/wait pal ismein nahi aate). Damp sirf
// tail hoti hai: offline, ya naram
// Error (Printer.SoftError — sirf printer-level Error bit,
// queue saaf; Canon ki sheet-baad error-tail). Woh bhi sirf
// jab print haal mein chal raha tha aur tail PrinterFlapHold
// se kam der se hai — tab pichli sach wali haalat (Busy/Ready)
// hi jayegi, QueueError aur alert saaf karke. Asal printing
// saboot (JobPrinting) ho to offline/error bit jhootha hai:
// Busy hi sach hai aur tail ghadi shuru hi nahi hoti. Paper
// jam/out aur sakht error (atki queue, door, toner) kabhi
// damp nahi hote — woh owner ke haath ka kaam hai, foran
// dikhna chahiye. Idle disconnect bhi foran Offline.
func DampPrinterFlap(st *PrinterFlapState, fresh Printer, now time.Time, printingHere bool) Printer {
	if st == nil {
		return fresh
	}
	// Stuck-queue error bhi tail hai (Basit 2026-12-24 22:59):
	// colour print ke beech job par OFFLINE bit lagne se
	// Classify use QueueError + "Stuck job" error bolta tha,
	// aur ye sakht error samajh kar damp hi nahi hoti thi —
	// dashboard par Busy ke bajaye Offline/alert + "Printer
	// problem" popup aaya jabki print nikal raha tha. Print
	// chal raha ho (JobPrinting/printingHere) ya abhi-abhi
	// hua ho toh ye flap hai; idle ghost stuck queue par
	// recent-print na hone se Error pakka dikhega (neeche
	// tail wala hisaab wahi rokta hai).
	// Sirf print chalte hue: print ke baad ki sakht stuck
	// error asal rukawat hai, woh foran dikhegi (purana rule).
	stuckTail := fresh.Status == "error" && fresh.QueueError &&
		strings.Contains(fresh.AlertMessage, "Stuck job") &&
		(printingHere || fresh.JobPrinting)
	// Paper-out print ke dauraan (v1.3.7): Canon sheet ke
	// baad paper-out bit chipka deta hai; agent ka print
	// chal raha ho ya asal PRINTING job ho to ye flap hai,
	// Busy hi sach hai. Idle paper-out kabhi damp nahi —
	// woh foran dikhega.
	paperOutTail := fresh.Status == "paper_out" &&
		(printingHere || fresh.JobPrinting)
	tail := fresh.Status == "offline" ||
		(fresh.Status == "error" && fresh.SoftError) || stuckTail ||
		paperOutTail
	switch {
	case fresh.Status == "ready" || fresh.Status == "busy":
		st.LastGoodStatus = fresh.Status
		st.LastGoodAt = now
		if fresh.Status == "busy" || fresh.Printing || fresh.JobPrinting {
			st.LastBusyAt = now
			st.LastPrintAt = now
		}
		if printingHere {
			// Agent ka job is printer par hai (spooling/queue
			// mein bhi status Ready aa sakta hai) — print
			// activity ki ghadi taaza rakho, taaki job khatm
			// hone ke baad ka flap bhi damp ho, chahe Busy
			// scan kabhi aaya hi na ho.
			st.LastPrintAt = now
		}
		st.OfflineSince = time.Time{}
		st.TailDamped = false
		fresh.OfflineSinceAt = ""
		return fresh
	case tail && fresh.JobPrinting:
		// Queue mein asal progressing PRINTING job hai aur
		// printer-level offline/error bit bhi — Canon status
		// monitor print hote hue ye bit lagata hai, printer
		// asal mein chhap raha hai. Busy hi sach hai, aur
		// tail ghadi yahan se bilkul nahi chalegi: woh asal
		// printing saboot khatm hone par shuru hogi, warna
		// lambi sheet mein ghadi print ke beech hi khatm
		// hokar sheet-baad Offline leak karti thi (v1.2.7).
		// Asal disconnect beech print mein ho to job sakht
		// fault (Error/Offline bit job par) mein jayega,
		// JobPrinting khatm hoga aur tail hold ke baad
		// Offline pakka dikhega.
		st.LastGoodStatus = "busy"
		st.LastGoodAt = now
		st.LastBusyAt = now
		st.LastPrintAt = now
		st.OfflineSince = time.Time{}
		st.TailDamped = false
		held := fresh
		held.Status = "busy"
		held.Printing = true
		held.AlertMessage = ""
		held.QueueError = false
		// SoftFaultPrinting jyon ka tyon: dashboard Busy hai,
		// par agent ka gate agla document is tail ke peeche
		// submit nahi karega (purana surakshit behaviour).
		held.SoftError = false
		held.Paused = false
		held.PaperStatus = "unknown"
		held.OfflineSinceAt = ""
		return held
	case tail && printingHere:
		// Agent ka apna print is printer par abhi chal raha
		// hai (PrintPDF ke andar: spool/monitor/sheet nikal
		// rahi hai), par queue se asal printing saboot nahi
		// mila — job par OFFLINE bit (sakht fault, JobPrinting
		// band), job sirf spooling, EnumJobs fail, ya job
		// queue se nikal chuka aur sheet abhi khatm ho rahi
		// hai. v1.2.8 tak yahi bachi hui jad thi: tail ghadi
		// yahin se chal padti thi, aur sheet 15s se lambi ho
		// (colour A4) to ghadi print ke beech/ sheet nikalte
		// hi khatm hokar Offline dashboard par leak hota tha
		// kuch second ke liye (Basit test 2026-12-23 15:09,
		// har sheet ke baad Offline). Apna print chal raha ho
		// to offline bit jhootha mana jayega aur ghadi shuru
		// hi nahi hogi — woh print khatm hone ke baad ke
		// pehle tail scan se chalegi, phir sustained tail
		// PrinterFlapHold par pakka Offline hogi. Asal
		// disconnect beech print mein ho to PrintPDF ka apna
		// fault monitor (30s grace) job fail karega, uske
		// baad tail hold ke baad Offline pakka dikhega —
		// jhootha Ready usse aage kabhi nahi.
		st.LastPrintAt = now
		st.OfflineSince = time.Time{}
		st.TailDamped = false
		held := fresh
		if st.LastGoodStatus == "busy" || fresh.QueueCount > 0 {
			held.Status = "busy"
			held.Printing = true
			st.LastGoodStatus = "busy"
			st.LastGoodAt = now
			st.LastBusyAt = now
		} else {
			// Job spool ho raha hai, queue khali dikhi:
			// Ready hi sach ke sabse paas hai, Busy bina
			// asal printing saboot ke kabhi nahi.
			held.Status = "ready"
			held.Printing = false
			if st.LastGoodStatus == "" {
				st.LastGoodStatus = "ready"
				st.LastGoodAt = now
			}
		}
		held.AlertMessage = ""
		held.QueueError = false
		held.SoftFaultPrinting = false
		held.SoftError = false
		held.Paused = false
		held.PaperStatus = "unknown"
		held.OfflineSinceAt = ""
		return held
	case tail:
		if st.OfflineSince.IsZero() {
			st.OfflineSince = now
		}
		lastPrint := st.LastPrintAt
		if st.LastBusyAt.After(lastPrint) {
			lastPrint = st.LastBusyAt
		}
		recentPrint := !lastPrint.IsZero() &&
			now.Sub(lastPrint) <= printerFlapRecentPrint
		if !(recentPrint || st.TailDamped) || st.LastGoodStatus == "" ||
			now.Sub(st.OfflineSince) >= PrinterFlapHold {
			st.TailDamped = false
			// Pakka Offline: tail kab shuru hui thi woh pal
			// saath bhejo taaki server/dashboard apna hold
			// iske upar na jodein (stacking hisaab upar).
			// Idle disconnect par ye pal abhi ka scan hai,
			// isliye wahan bhi koi extra hold nahi lagega.
			if fresh.Status == "offline" && !st.OfflineSince.IsZero() {
				fresh.OfflineSinceAt = st.OfflineSince.UTC().Format(time.RFC3339)
			} else {
				fresh.OfflineSinceAt = ""
			}
			return fresh
		}
		st.TailDamped = true
		held := fresh
		// Sheet nikal chuki / apna print khatm: Ready. Bina
		// asal printing ke Busy kabhi nahi (Basit ka rule) —
		// purana code yahan bhi Busy chipka deta tha.
		held.Status = "ready"
		held.Printing = false
		held.AlertMessage = ""
		held.QueueError = false
		held.SoftFaultPrinting = false
		held.SoftError = false
		held.Paused = false
		held.PaperStatus = "unknown"
		held.OfflineSinceAt = ""
		return held
	default:
		// Asal fault (sakht error/paper jam/paper out): foran
		// sach, tail ghadi bhi saaf — agli tail nayi ginni
		// jayegi. (Naram Error-tail upar damp hoti hai; use
		// yahan girne dene se woh dashboard par Error dikhti
		// thi aur saath mein OfflineSince bhi saaf karke
		// badalti tail ki ghadi bigaad deti thi — v1.2.7.)
		st.OfflineSince = time.Time{}
		st.TailDamped = false
		// Kagaz wala fault (paper jam/out) khud kabhi damp
		// nahi hota — foran sach. Lekin print-yaad
		// (LastPrintAt) yahan mat mitao: sheet nikalte pal
		// Canon ek scan paper bit flicker karke agle scan
		// offline tail de sakta hai, aur yaad miti ho to
		// woh tail bina damping ke Offline leak hota tha.
		// Yaad bachi rahe to agli tail zyada se zyada hold
		// bhar damp hogi, sustained offline phir bhi pakka
		// Offline — jhootha Ready hold se aage kabhi nahi.
		fresh.OfflineSinceAt = ""
		return fresh
	}
}

// suitable: ye printer is job ko chhap sakta hai kya.
func suitable(p Printer, s PrintSettings) bool {
	if s.Colour && !p.Colour {
		return false
	}
	// Local choice ke liye double-sided sirf duplex-report wale
	// printer par. Order print server-assigned printer par jata
	// hai aur wahan proven auto-duplex na ho to single-side
	// downgrade hota hai (agent.go) — manual-duplex Canon par
	// duplexlong kabhi nahi jata (Basit test 2026-12-23).
	if strings.EqualFold(s.Duplex, "double") && !p.Duplex {
		return false
	}
	switch strings.ToUpper(s.Paper) {
	case "A3":
		if !p.A3 {
			return false
		}
	case "PHOTO", "4X6", "5X7", "6X8", "8X10":
		if !p.Photo && p.Kind != "photo" && !hasPaper(p.PaperSizes, strings.ToLower(s.Paper)) {
			return false
		}
	}
	if s.Kind == "passport" && !p.Colour && s.Colour {
		return false
	}
	return true
}

// printerRoutable ek hi safe rule hai jo test print aur order
// dono par lagta hai: sirf Ready/Busy, Windows-paused kabhi nahi,
// queue mein error/atka job (QueueError) kabhi nahi.
// Offline/Error/paper-jam/paper-out is rule se bahar hain —
// ghost driver (asal printer hai hi nahi, queue mein error job)
// isiliye kabhi chuna nahi jata, chahe woh Windows default hi
// kyun na ho (2026-12-23 case).
func printerRoutable(p Printer) bool {
	return !p.Paused && !p.QueueError && !p.SoftFaultPrinting &&
		(p.Status == "ready" || p.Status == "busy")
}

// betterCandidate: naya ummeedwar purane se behtar hai kya?
// Faulted (haal mein error/offline/atki queue dekhi gayi) hamesha
// peeche — queue saaf hote hi ghost Ready-clean + default bankar
// phir chuna jata tha; dusra safe printer ho to wahi jeetega.
// Uske baad Windows default ko preference.
func betterCandidate(p, cur *Printer) bool {
	if cur == nil {
		return true
	}
	if p.Faulted != cur.Faulted {
		return !p.Faulted
	}
	return p.IsDefault && !cur.IsDefault
}

// ChoosePrinter order ke liye sahi printer chunta hai:
// offline/error/paper-out/paused/QueueError kabhi nahi
// (printerRoutable). Ranking: sabse pehle Faulted peeche —
// faulted ready-clean ghost, asal printer ke busy/queue wale
// darje se bhi peeche rahega (pehla document chhap raha asal
// printer Busy dikhta hai, usi pal dusra document khali-queue
// ghost ko mil jata tha aur Error/cancel hokar gayab ho jata
// tha, 2026-12-23 do-doc order). Uske baad darja: ready +
// khali queue, phir ready + aam queue, phir busy (asal
// printing, job queue mein lagega); darje ke andar chhoti
// queue, phir Windows default ko preference. Na mile to nil.
// Dhyaan: busy/queue fallback ka matlab hai job us queue ke peeche
// lagega. Isliye test print jaise turant-jawab wale kaam
// ChooseReadyPrinter use karein, ye nahi. Order mein server
// printer assign karta hai; assigned printer unsafe/faulted ho
// aur dusra safe printer ho to agent yahi rule se reroute karta
// hai (agent.go), warna order fail hota hai — ghost par kabhi
// nahi jata.
func ChoosePrinter(printers []Printer, s PrintSettings) *Printer {
	var best *Printer
	bestTier := 0
	for i := range printers {
		p := &printers[i]
		if !printerRoutable(*p) || !suitable(*p, s) {
			continue
		}
		tier := 2 // busy
		switch {
		case p.Status == "ready" && p.QueueCount == 0:
			tier = 0
		case p.Status == "ready":
			tier = 1
		}
		if best == nil || betterOrderCandidate(p, tier, best, bestTier) {
			best, bestTier = p, tier
		}
	}
	return best
}

// betterOrderCandidate order ranking hai: Faulted sabse peeche
// (darje se bhi peeche), phir darja, phir chhoti queue, phir
// Windows default.
func betterOrderCandidate(p *Printer, tier int, cur *Printer, curTier int) bool {
	if p.Faulted != cur.Faulted {
		return !p.Faulted
	}
	if tier != curTier {
		return tier < curTier
	}
	if p.QueueCount != cur.QueueCount {
		return p.QueueCount < cur.QueueCount
	}
	return p.IsDefault && !cur.IsDefault
}

// ChooseReadyPrinter test print ke liye sirf woh READY printer
// chunta hai jiski queue bilkul khali ho, jo Windows mein paused
// na ho aur jiski queue mein error/atka job na ho
// (printerRoutable) — busy par kabhi nahi, Ready lekin queue
// wale par bhi nahi (test page unke peeche latak jata tha aur
// owner ko koi jawab nahi milta tha — v1.1.2 bug). Saare
// printers dekhe jate hain: default (ghost) ki queue atki ho ya
// woh Faulted ho to dusra saaf ready printer chuna jayega.
func ChooseReadyPrinter(printers []Printer, s PrintSettings) *Printer {
	var best *Printer
	for i := range printers {
		p := &printers[i]
		if p.Status != "ready" || p.QueueCount > 0 || !printerRoutable(*p) || !suitable(*p, s) {
			continue
		}
		if betterCandidate(p, best) {
			best = p
		}
	}
	return best
}

// PrinterStatusReason owner ko dikhane wali ek-line wajah:
// printer ready kyun nahi hai aur kya karna hai.
func PrinterStatusReason(p Printer) string {
	switch p.Status {
	case "ready":
		if p.Paused {
			return "Ready, but paused in Windows — resume it in Windows printer settings"
		}
		if p.QueueCount > 0 {
			return fmt.Sprintf("Ready — %d job(s) waiting in its queue (not printing); clear the stuck queue in Windows printer settings, then try again", p.QueueCount)
		}
		return "Ready"
	case "busy":
		if p.QueueCount > 0 {
			return fmt.Sprintf("Busy — printing right now (%d job(s) in its queue)", p.QueueCount)
		}
		return "Busy — printing right now"
	case "offline":
		if p.QueueCount > 0 {
			return fmt.Sprintf("Offline — switch the printer on and check its cable/Wi-Fi (%d job(s) waiting in its queue)", p.QueueCount)
		}
		return "Offline — switch the printer on and check its cable/Wi-Fi"
	case "paper_out":
		return "Paper finished — add paper"
	case "paper_jam":
		return "Paper jam — remove the stuck paper"
	case "error":
		if p.QueueCount > 0 {
			return fmt.Sprintf("Error — %d stuck job(s) in its queue (not printing); check the printer is switched on and connected, clear the stuck queue in Windows printer settings, then try again", p.QueueCount)
		}
		return "Printer error — check the printer display"
	}
	return "Not ready — please check the printer"
}

// manualDuplexModels woh mashhoor inkjet khandan hain jinke driver
// DC_DUPLEX par "supported" bol dete hain lekin asal mein sirf
// MANUAL duplex hai: driver status window khol kar kagaz palatne
// ko kehta hai, aur silent print mein woh window kisi ko dikhti
// nahi — job queue mein Printing -> Error hokar latak jata hai,
// printer status jawab band karke Windows mein offline ho jata
// hai (Basit Canon G2010/G4080 test, 2026-12-23). Server 2+ page
// par hamesha double bhejta hai, isliye ye jaanch sabse zaroori hai.
var manualDuplexModels = regexp.MustCompile(`(?i)` +
	`canon.*\bg[234]\d{3}\b|` + // PIXMA G2xxx/G3xxx/G4xxx (G2010, G3010, G4080…)
	`epson.*\bl[13]\d{3}\b|` + // EcoTank L1xxx/L3xxx (L3150…)
	`epson.*\bet-[23]\d{3}\b|` +
	`\b(deskjet|ink tank|smart tank)\b|` + // HP DeskJet / Ink Tank / Smart Tank
	`brother.*\bdcp-t\d`) // Brother ink tank DCP-Txxx
// Baaki anjaan inkjet bhi proven nahi mane jate (allowlist ke
// bahar = single-side), isliye har manual model ginna zaroori nahi.

// autoDuplexModels woh khandan hain jahan DC_DUPLEX ka matlab asal
// auto duplex hai: laser printer (manual duplex laser aaj kal
// hota hi nahi) aur chune hue auto-duplex inkjet series.
var autoDuplexModels = regexp.MustCompile(`(?i)` +
	`\blaser(jet)?\b|\bimageclass\b|\blbp\d|\becosys\b|\bxerox\b|\bricoh\b|\bkyocera\b|` +
	`brother.*\b(hl|dcp-l|mfc-l)-?\d|` + // Brother laser HL/DCP-L/MFC-L
	`canon.*\bg[67]\d{3}\b|canon.*\bgx\d{3,4}\b|` + // PIXMA G6xxx/G7xxx/GX auto duplex
	`epson.*\bl[69]\d{3}\b|epson.*\bet-[458]\d{3}\b|` + // EcoTank L6xxx/L9xxx, ET-4/5/8xxx
	`\bofficejet pro\b|\bworkforce\b|\bpagewide\b`)

// ProvenAutoDuplex: duplexlong bhejna surakshit hai kya?
//
// Windows DC_DUPLEX manual-duplex driver par bhi 1 de deta hai,
// isliye akela woh saboot nahi hai. Sakht jaanch:
//   - driver DC_DUPLEX na bole -> kabhi nahi
//   - mashhoor manual-duplex model -> kabhi nahi
//   - laser / mashhoor auto-duplex series -> haan
//   - baaki sab (anjaan inkjet) -> nahi, saboot nahi hai
//
// "Nahi" ka matlab job rokna nahi hai: double order single-side
// chhapta hai (agent.go), kagaz zyada lag sakta hai lekin job
// kabhi latakta nahi aur printer offline nahi jata.
func ProvenAutoDuplex(name, driver string, dcDuplex bool) bool {
	if !dcDuplex {
		return false
	}
	id := name + " " + driver
	if manualDuplexModels.MatchString(id) {
		return false
	}
	return autoDuplexModels.MatchString(id)
}

// exactKindLabels server ke insani kind label jo exact-size sheet
// batate hain. Server kind mein "id"/"passport" code nahi, label
// bhejta hai ("Aadhaar card", "Passport photos · 8 copies on…"),
// isliye purani code-list match hi nahi hoti thi aur A4 ID/passport
// sheet shrink hokar 2-3% chhoti chhapti thi (2026-12-23 jaanch).
// Marksheet/certificate/bank passbook jaan-bujh kar nahi hain:
// woh poori page ke document hain, unpar shrink hi surakshit hai.
var exactKindLabels = []string{
	"aadhaar", "aadhar", "pan card", "voter id", "voter-id",
	"driving licence", "driving license", "ration card",
	"id card", "id-card", "identity card", "school id",
	"college id", "employee id", "health card", "vehicle rc",
	"passport",       // "Passport" aur "Passport photos · …" dono
	"passport-photo", // purana code naam bhi
}

// isExactSize: ye sheet exact size par noscale chhapni hai kya?
// Pakke ishare pehle (server exactSize flag / passport copies /
// photo paper type conversion mein ExactSize ban chuke hain),
// phir category "id", phir kind label, phir photo paper size.
// "Edited photo" jaisi aam photo exact nahi mani jati — woh
// shrink se surakshit chhapti hai, borderless maang kar Canon
// driver ko Error/offline nahi karti.
func isExactSize(s PrintSettings) bool {
	if s.ExactSize {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(s.Category), "id") {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(s.PaperType), "photo") {
		return true
	}
	kind := strings.ToLower(strings.TrimSpace(s.Kind))
	for _, label := range exactKindLabels {
		if kind == label || strings.Contains(kind, label) {
			return true
		}
	}
	// Bare code naam sirf exact match par ("id" substring
	// "Video"/"Valid" mein bhi aa jata hai, woh exact nahi).
	if kind == "photo" || kind == "id" {
		return true
	}
	switch strings.ToUpper(strings.TrimSpace(s.Paper)) {
	case "4X6", "5X7", "6X8", "8X10", "PHOTO":
		return true
	}
	return false
}

// SumatraSettings SumatraPDF -print-settings string banata hai.
// Sirf zaroori settings, sabse halki surakshit shakl mein (v1.1.7):
//   - scale: document shrink (printable area ke andar, Canon
//     borderless nahi maangta), ID/passport/photo sheet noscale
//     (exact size, 2-3% chhota kabhi nahi)
//   - colour/B&W: order jo maange wahi
//   - copies: order ki copies
//   - paper: sirf order ka paper size
//   - duplexlong: sirf proven auto-duplex printer par; baaki
//     har haal mein simplex token lazmi (v1.2.0) — warna driver
//     ke saved default mein manual duplex ON ho to test page
//     bhi kagaz-palatne wale prompt par latak kar Error hota
//     tha aur printer offline chala jata tha (Basit Canon
//     G4080, 2026-12-23). Simplex driver default ko override
//     karke ek-side pakka karta hai.
//   - landscape token kabhi nahi: server print-ready PDF ki page
//     geometry asal orientation mein banata hai (landscape page
//     842x595pt) aur SumatraPDF chaudi page ko khud ghuma kar
//     kagaz par poora fit karta hai (auto-rotation default).
//     3.5.2 mein "landscape" token kagaz ki orientation nahi
//     badalta, content ko aur 90 degree ghuma deta hai — woh
//     document ko ulta/sideways kar dega. Isliye token nahi.
//   - duplex edge orientation se: portrait duplexlong, landscape
//     duplexshort — warna landscape document ki peeche wali side
//     ulti chhapti hai. Sirf proven auto-duplex par hi jata hai.
//   - media type / quality / borderless: SumatraPDF se set ho hi
//     nahi sakte, hamesha printer driver ke default par rehte
//     hain — agent inhe kabhi chhuta nahi
func SumatraSettings(s PrintSettings) string {
	scale := "shrink"
	if isExactSize(s) {
		scale = "noscale"
	}
	parts := []string{scale}
	if s.Colour {
		parts = append(parts, "color")
	} else {
		parts = append(parts, "monochrome")
	}
	if strings.EqualFold(s.Duplex, "double") && s.AutoDuplex {
		if strings.EqualFold(s.Orientation, "landscape") {
			parts = append(parts, "duplexshort")
		} else {
			parts = append(parts, "duplexlong")
		}
	} else {
		parts = append(parts, "simplex")
	}
	copies := s.Copies
	if copies < 1 {
		copies = 1
	}
	if copies > 999 {
		copies = 999
	}
	parts = append(parts, fmt.Sprintf("%dx", copies))
	switch strings.ToUpper(strings.TrimSpace(s.Paper)) {
	case "A3", "A4", "A5":
		parts = append(parts, "paper="+strings.ToUpper(strings.TrimSpace(s.Paper)))
	case "LETTER":
		parts = append(parts, "paper=Letter")
	case "LEGAL":
		parts = append(parts, "paper=Legal")
	case "4X6", "PHOTO":
		// Sumatra paper=4x6 driver ke paper naam se match nahi
		// karta; custom size mm mein pakka match hota hai.
		parts = append(parts, "paper=102mm x 152mm")
	case "5X7":
		parts = append(parts, "paper=127mm x 178mm")
	case "6X8":
		parts = append(parts, "paper=152mm x 203mm")
	case "8X10":
		parts = append(parts, "paper=203mm x 254mm")
	}
	return strings.Join(parts, ",")
}

// ============================================================
// DEVMODE scale 100% force (v1.3.6, Basit 2026-12-26):
// passport photo vertical ~1.26x stretch hokar 6th row dusri
// sheet par gayi, jabki PDF/compose/Sumatra settings exact
// the (1 page A4, cell 31.67x40.71mm, noscale). Stretch Canon
// driver ki saved private Page Layout/scaling setting se tha
// (Printing Preferences mein saved Fit-to-Page/layout), jo
// agent kabhi reset nahi karta tha — Sumatra ka noscale sirf
// apni rendering ka scale hai, driver uske upar apna layout
// scale phir laga deta tha.
// Ilaaj platform layer mein hai: submit se pehle per-user
// DEVMODE DocumentProperties se merge karke (private hissa
// driver se regenerate karwa kar, taaki saved layout khatm
// ho) scale 100% + paper force, submit ke baad purana
// per-user DEVMODE wapas. Yahan sirf settings ka DEVMODE
// roop hai (pure, testable); Windows API platform mein hai.
// Ye har print par lagta hai, sirf exact-size par nahi:
// Sumatra shrink/noscale rendering khud karta hai, driver ka
// scale/layout har document par 100%/normal hi hona chahiye,
// warna aam document bhi double-scale hoga. Media type, paper
// source (tray) aur quality jaise owner ke saved public
// fields platform preserve karta hai — woh badle nahi jate.
// ============================================================

// DevModeSettings DEVMODE public fields ka woh hissa hai jo
// agent force karta hai. PaperWidth/PaperLength tenths of mm
// mein hain (DEVMODE ka unit).
type DevModeSettings struct {
	PaperSize   int16 // DMPAPER_* (A4=9; custom=256)
	PaperWidth  int16 // tenths of mm
	PaperLength int16 // tenths of mm
	Orientation int16 // 1=portrait, 2=landscape
	Scale       int16 // hamesha 100
	Copies      int16 // hamesha 1 (copies Sumatra token sambhalta hai)
	Colour      bool
	Duplex      int16 // 1=simplex, 2=long-edge, 3=short-edge
}

// DevModeForSettings print settings ko DEVMODE roop deta hai.
// Orientation hamesha portrait hai, settings landscape ho tab
// bhi: server PDF ki page geometry asal orientation mein
// banata hai aur Sumatra chaudi page ko khud ghuma kar
// portrait kagaz par fit karta hai (SumatraSettings mein
// landscape token na hone ki wahi wajah). DEVMODE landscape
// karne se Sumatra ka auto-rotation dohra ho sakta hai aur
// confirmed landscape flow bigad sakta hai; saved landscape
// DEVMODE ko portrait par laana hi stretch/clip ka ilaaj hai.
// Duplex Sumatra token jaisa hi hai: sirf proven auto-duplex
// par double, warna simplex pakka (saved manual-duplex
// default prompt par job latka deta tha).
func DevModeForSettings(s PrintSettings) DevModeSettings {
	dm := DevModeSettings{
		Orientation: 1, // DMORIENT_PORTRAIT
		Scale:       100,
		Copies:      1,
		Colour:      s.Colour,
		Duplex:      1, // DMDUP_SIMPLEX
	}
	if strings.EqualFold(s.Duplex, "double") && s.AutoDuplex {
		if strings.EqualFold(s.Orientation, "landscape") {
			dm.Duplex = 3 // DMDUP_HORIZONTAL (short edge)
		} else {
			dm.Duplex = 2 // DMDUP_VERTICAL (long edge)
		}
	}
	// Standard size par sirf PaperSize: width/length 0 rehte
	// hain taaki driver khud sahi form chune. v1.3.6 mein A4
	// par width/length + form-naam saaf karne se Canon ne
	// custom/landscape form resolve kiya aur sheet 90 degree
	// ghum gayi (Basit 2026-12-26 00:56, 6th column kata).
	// Width/length sirf custom photo size (256) par hain.
	switch strings.ToUpper(strings.TrimSpace(s.Paper)) {
	case "A3":
		dm.PaperSize = 8
	case "A5":
		dm.PaperSize = 11
	case "LETTER":
		dm.PaperSize = 1
	case "LEGAL":
		dm.PaperSize = 5
	case "4X6", "PHOTO":
		// Custom size: Sumatra paper=102mm x 152mm jaisa hi.
		dm.PaperSize, dm.PaperWidth, dm.PaperLength = 256, 1020, 1520
	case "5X7":
		dm.PaperSize, dm.PaperWidth, dm.PaperLength = 256, 1270, 1780
	case "6X8":
		dm.PaperSize, dm.PaperWidth, dm.PaperLength = 256, 1520, 2030
	case "8X10":
		dm.PaperSize, dm.PaperWidth, dm.PaperLength = 256, 2030, 2540
	default: // A4 aur anjaan paper: A4 hi surakshit hai
		dm.PaperSize = 9
	}
	return dm
}
