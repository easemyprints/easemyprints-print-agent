package core

import "strings"

// ============================================================
// SERVER API CONTRACT — Worker 1 ka asal contract
// (easemyprints-prod/docs/print-agent-api.md, wahi sach hai).
//
//   POST https://dashboard.easemyprints.in/api/agent   JSON
//   Pair ke alawa har action: Authorization: Bearer <agentToken>
//   Har jawab {ok:true,...} ya {ok:false,error,code?}
//
//   pair        {action,code:"XXXX-XXXX",name,os,agentVersion,printers}
//               -> {ok,agentToken,computerId,shopName,
//                   heartbeatSeconds:2,pollSeconds:2,apiVersion:1}
//               Galat/expired code 400, plan limit full 403,
//               zyada galat koshish 429.
//   heartbeat   har 2s {action,printers?,paused,os?,agentVersion?,
//                   currentJob?:{orderId,claimId}}
//               name KABHI nahi jata (dashboard rename overwrite na ho);
//               printers sirf tab jab scan safal ho — scan fail par
//               field hi gayab, khali list kabhi nahi (server purani
//               list rakhe). paused computer-level haalat hai.
//               -> {ok,serverTime,heartbeatSeconds,pollSeconds,
//                   jobsWaiting,leaseUntil,paused,
//                   cancelledJobs:[{orderId,token,claimId,reason}]}
//               currentJob se chal rahe job ki lease (120s) renew.
//               cancelledJobs = owner ne order band kiya: chal
//               raha print turant roko (spool cancel), local
//               file saaf, jobFailed/jobDone mat bhejo. paused
//               server store karta hai (dashboard Paused pill,
//               alert wajah mein paused pehle).
//   nextJob     har 2s jab free ho {action,printers?}
//               -> {ok,job|null,waiting,retryAfterSeconds:2}
//               Server FIFO claim karke deta hai; documents[].printer
//               server-chosen hai, agent wahi printer use kare.
//               printed:true wala document dobara kabhi nahi.
//   jobProgress har document chhapne ke baad
//               {action,orderId,claimId,docIndex,state:"printed"}
//               -> {ok,docsDone,leaseUntil}
//               409 (orderStatus ready/rejected/completed ya
//               not_claimed) = job turant roko, local file delete.
//   jobDone     {action,orderId,claimId,printerName?}
//               -> {ok,orderStatus:"ready"} (dobara: alreadyDone)
//               409 code:"docs_incomplete" + missingDocs = order
//               band nahi, sirf progress journal adhoora hai:
//               local journal ke printed doc ka jobProgress
//               sync karke jobDone dobara bhejo, print dobara nahi.
//   refreshDownloadUrl {action,orderId,claimId,docIndex}
//               -> {ok,docIndex,downloadUrl,expiresInSeconds,
//                   leaseUntil} — download fail par jobFailed se
//                   pehle ek baar naya signed link lekar retry.
//   jobFailed   {action,orderId,claimId,reason,pagesPrinted?} —
//               claim chhootta hai, docsDone bacha rehta hai, owner
//               alert. pagesPrinted spooler ka asal count hai
//               (partial copies warning ke liye).
//   disconnect  {action} — owner ne agent se disconnect kiya,
//               server ko best-effort khabar (jawab ka intezaar
//               local disconnect ko nahi rokta). Server claimed
//               job 5-min owner-check hold par rakhta hai
//               (duplicate na ho), phir computer row delete —
//               ghost computer plan limit nahi bharega.
//   releaseJob  {action,orderId,claimId} — wahi bina alert (pause).
//   status      {action} -> {ok,computerId,computerName,shopName,
//                   apiVersion,heartbeatSeconds,pollSeconds}
//
//   401 code:"revoked" = dashboard se computer remove. Token mitao,
//   pairing screen dikhao, print band.
//
//   Auto-update: agent har 10 minute agentUpdateCheck try karta (start par turant bhi)
//   hai; server jawab {ok,latestVersion,updateAvailable,
//   downloadUrl,sha256} (hash khali/galat ho toh downloadUrl
//   khali). Error par chup-chaap aage badhta hai, crash kabhi
//   nahi. Purane naam bhi accept hote hain.
// ============================================================

const (
	Version    = "1.3.7" // Passport sheet sideways + 6th column kata + print ke baad Paper finished/Busy atka (Basit 2026-12-26 00:56): DEVMODE ek hi merge, merge ke baad public fields badalna band, merged values verify karke hi install (mismatch par purana raasta), standard A4 par width/length/form-naam driver par, base per-user hatane ke baad whitelist preserve, forced DEVMODE monitor khatm tak; paper-out print proof-clear/reaper/Classify ko nahi rokega; cancel fail par job reaper list mein; update check roz ki jagah har 10 minute
	ServerBase = "https://dashboard.easemyprints.in"
	APIPath    = "/api/agent"

	ActionPair        = "pair"
	ActionHeartbeat   = "heartbeat"
	ActionNextJob     = "nextJob"
	ActionJobProgress = "jobProgress"
	ActionJobDone     = "jobDone"
	ActionJobFailed   = "jobFailed"
	ActionReleaseJob  = "releaseJob"
	ActionStatus      = "status"
	ActionDisconnect  = "disconnect"
	// ActionRefreshDownloadURL download fail par naya signed link.
	ActionRefreshDownloadURL = "refreshDownloadUrl"
	// ActionUpdateCheck server par abhi nahi hai — fail-safe try.
	ActionUpdateCheck = "agentUpdateCheck"
)

// DocSettings server ki exact document settings (documents[].settings).
// File print-ready PDF hai (paper par fitted); agent sirf zaroori
// printer settings lagaye (printer, copies, colour/B&W, order ka
// paper size; duplex sirf proven auto-duplex par). Media type /
// quality / borderless SumatraPDF se set nahi hote — woh hamesha
// printer driver ke default par rehte hain, agent kabhi force
// nahi karta.
type DocSettings struct {
	PaperSize      string `json:"paperSize"` // A4 | A3 | A5 | 4x6 | 5x7 | ...
	PaperType      string `json:"paperType"` // standard | photo | ...
	ColorMode      string `json:"colorMode"` // bw | color
	Sides          string `json:"sides"`     // single | double
	Copies         int    `json:"copies"`    // >=1
	Pages          int    `json:"pages"`
	Orientation    string `json:"orientation"` // portrait | landscape
	PassportCopies int    `json:"passportCopies"`
	Kind           string `json:"kind"`     // insani label bhi ho sakta hai ("Aadhaar card")
	Category       string `json:"category"` // document | photo | id | ...
	// ExactSize server ka pakka ishara: sheet exact size ki hai
	// (ID/passport/photo), noscale chhape, shrink kabhi nahi.
	// Server abhi na bheje to agent kind/category label se
	// pehchanta hai (printers.go isExactSize).
	ExactSize bool `json:"exactSize"`
}

// PrintSettings platform print layer ke liye normalized settings.
type PrintSettings struct {
	Paper       string // A4 | A3 | A5 | Letter | Legal | 4x6 | 5x7 | 6x8 | 8x10 | photo
	Colour      bool   // true=colour, false=black & white
	Duplex      string // single | double (double sirf AutoDuplex par asal mein lagta hai)
	Copies      int    // >=1
	Pages       int    // document ke kul page (print saboot ke liye)
	Kind        string
	Category    string
	PaperType   string
	Orientation string // portrait | landscape (token nahi jata — PDF geometry + Sumatra auto-rotation; sirf duplex edge tay karta hai)
	// ExactSize: ID/passport/photo sheet — noscale, size bilkul exact.
	ExactSize bool
	// AutoDuplex: chuna hua printer proven auto-duplex hai.
	// false ho to double order bhi single-side chhapta hai —
	// manual-duplex driver (Canon G2010/G4080) status window
	// khol kar job latka deta hai, woh kabhi nahi hona chahiye.
	AutoDuplex bool
}

// ToPrintSettings server settings ko print layer settings banata hai.
func (d DocSettings) ToPrintSettings() PrintSettings {
	paper := strings.TrimSpace(d.PaperSize)
	if paper == "" {
		paper = "A4"
	}
	copies := d.Copies
	if copies < 1 {
		copies = 1
	}
	sides := "single"
	if strings.EqualFold(d.Sides, "double") {
		sides = "double"
	}
	orient := "portrait"
	if strings.EqualFold(d.Orientation, "landscape") {
		orient = "landscape"
	}
	return PrintSettings{
		Paper:       paper,
		Colour:      strings.EqualFold(d.ColorMode, "color"),
		Duplex:      sides,
		Copies:      copies,
		Pages:       d.Pages,
		Kind:        d.Kind,
		Category:    d.Category,
		PaperType:   d.PaperType,
		Orientation: orient,
		// Exact sheet ke pakke ishare: server flag, passport
		// copies, ya photo paper type. Label-matching
		// (Aadhaar/passport/ID) SumatraSettings mein bhi hai.
		ExactSize: d.ExactSize || d.PassportCopies > 0 ||
			strings.EqualFold(strings.TrimSpace(d.PaperType), "photo"),
	}
}

// AssignedPrinter server-chosen printer ek document ke liye.
type AssignedPrinter struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
}

// JobDocument job ka ek document (index order mein chhapta hai).
type JobDocument struct {
	Index       int             `json:"index"`
	FileName    string          `json:"fileName"`
	FileType    string          `json:"fileType"`
	FileSize    int64           `json:"fileSize"`
	DownloadURL string          `json:"downloadUrl"` // signed, 10 minute
	Settings    DocSettings     `json:"settings"`
	Printer     AssignedPrinter `json:"printer"` // server-chosen
	Printed     bool            `json:"printed"` // true = dobara mat chhapo
	// ChunkID/DocIndexes: ye entry ek multi-page chunk hai
	// (kai document, EK spool job). Progress chunkId ke saath
	// jayega, server saare docIndexes ek saath done karega.
	ChunkID    string `json:"chunkId,omitempty"`
	DocIndexes []int  `json:"docIndexes,omitempty"`
}

// Job nextJob se mila claimed order.
type Job struct {
	OrderID    string        `json:"orderId"`
	Token      string        `json:"token"`
	ClaimID    string        `json:"claimId"`
	LeaseUntil string        `json:"leaseUntil"`
	Sheets     int           `json:"sheets"`
	DocsDone   []int         `json:"docsDone"`
	Documents  []JobDocument `json:"documents"`
	// OwnerRetryAt: owner ne dashboard par "Print again" dabaya
	// hai (copy nahi nikli) — uncertain journal/cooldown saaf
	// karke turant print karo, 5-minute hold ka wait nahi.
	OwnerRetryAt string `json:"ownerRetryAt,omitempty"`
}

// PrinterCapabilities server routing ke liye (capabilities{...}).
type PrinterCapabilities struct {
	Color  bool `json:"color"`
	Duplex bool `json:"duplex"`
	Photo  bool `json:"photo"`
}

// Printer heartbeat/pair/nextJob mein jata hai — shape contract exact.
// Colour/A3/Photo/Duplex sirf local routing/test-print ke liye hain,
// wire par nahi jate (server capabilities padhta hai).
type Printer struct {
	Name              string              `json:"name"`
	Kind              string              `json:"kind"` // bw|colour|photo|a3|unknown
	PaperSizes        []string            `json:"paperSizes"`
	IsDefault         bool                `json:"isDefault"`
	Status            string              `json:"status"` // ready|busy|offline|paper_out|paper_jam|error|unknown
	CurrentOrderToken string              `json:"currentOrderToken"`
	QueueCount        int                 `json:"queueCount"`
	PaperStatus       string              `json:"paperStatus"` // ok|low|out|unknown
	PaperLevelPercent *int                `json:"paperLevelPercent"`
	AlertMessage      string              `json:"alertMessage"`
	Capabilities      PrinterCapabilities `json:"capabilities"`
	// Printing: asal job-level printing ka saboot (EnumJobs).
	// CurrentOrderToken akela Busy ka saboot NAHI hai — order
	// queue mein atka ho sakta hai (Basit rule, v1.1.5).
	Printing bool `json:"printing,omitempty"`
	// QueueError: queue mein error/atka job hai — naya order is
	// printer par mat bhejo, owner ko queue saaf karne ko bolo.
	QueueError bool `json:"queueError,omitempty"`
	// OfflineSinceAt: printer asal mein kab se offline hai
	// (tail ka pehla scan), sirf undamped Offline report par.
	// Server/dashboard isi pal se apna hold gin-te hain, isliye
	// teenon hold judte nahi — overlap hote hain aur asal
	// disconnect kul 15-20s hadd mein dikhta hai (v1.2.9
	// stacking hisaab). Stamp kabhi jhootha Ready nahi bana
	// sakta: server is par hold chhod kar Offline turant
	// store karta hai, hold sirf bina-stamp (purane agent)
	// report par lagta hai.
	OfflineSinceAt string `json:"offlineSinceAt,omitempty"`

	// SoftFaultPrinting: queue mein taaza PRINTING+naram-Error
	// job hai (Canon asal print). Dashboard par ye Busy hai,
	// QueueError nahi — lekin agent ka apna gate agla document
	// is tail ke peeche submit nahi karega, tail saaf hone ka
	// intezaar karega (purana surakshit behaviour). Sirf local,
	// wire par nahi jata.
	SoftFaultPrinting bool `json:"-"`
	// JobPrinting: queue mein asal progressing PRINTING job ka
	// saboot hai, printer-level status kuch bhi bole (Canon
	// print hote hue bhi WORK_OFFLINE/Error bit lagata hai, tab
	// Classify status offline/error deta hai par ye saboot
	// zinda rehta hai). Flap damping isi se jaanti hai ke
	// offline bit jhootha hai aur hold ki ghadi abhi shuru
	// hi nahi hui — ghadi print saboot khatm hone se chalegi.
	// Sirf local, wire par nahi jata.
	JobPrinting bool `json:"-"`
	// SoftError: status error sirf printer-level Error bit se
	// hai, queue mein atka/error job nahi aur door/toner fault
	// bhi nahi — Canon ki sheet-baad wali error-tail ki shakl.
	// Print ke turant baad ye kuch second damp hoga; atki queue
	// wala error (QueueError) kabhi naram nahi, foran dikhega.
	// Sirf local, wire par nahi jata.
	SoftError bool `json:"-"`
	Colour    bool `json:"-"`
	A3        bool `json:"-"`
	Photo     bool `json:"-"`
	// Duplex driver ki DC_DUPLEX report hai (manual-duplex bhi
	// ismein aa sakta hai) — server routing ke liye jaisa hai
	// waisa jata hai taaki double order is computer ko mile.
	Duplex bool `json:"-"`
	// AutoDuplex proven auto-duplex hai (ProvenAutoDuplex).
	// duplexlong sirf isi par lagta hai; warna double order
	// single-side chhapta hai, job kabhi latakta nahi.
	AutoDuplex bool `json:"-"`
	// Paused: printer Windows mein paused hai. Status Ready hi
	// jata hai (Busy sirf asal printing par) aur wajah
	// alertMessage mein; ye local flag test print / order print
	// ko paused printer par job bhejne se rokta hai.
	Paused bool `json:"paused,omitempty"`
	// Port Windows port naam hai (USB001 / WSD-… / IP_…), sirf
	// local: agent window mein fault wale printer ki pehchan ke
	// liye, wire par nahi jata.
	Port string `json:"-"`
	// Faulted: is printer par haal mein error/atki queue
	// dekhi gayi hai (agent ki disk-persist yaad, Agent.prnFault;
	// sirf offline hona fault nahi — asal printer band/on roz
	// hota hai). Queue saaf
	// hote hi ghost driver Ready-clean dikhne lagta hai aur
	// Windows default hone par test/order phir usi par ja kar
	// Error hota tha (2026-12-23) — isliye Faulted printer
	// selection mein sabse peeche rehta hai: dusra safe printer
	// ho to wahi chuna jata hai, akela ho to yahi chalega aur
	// safal print par ye nishan mit jata hai. Wire par nahi jata.
	Faulted bool `json:"-"`
}
