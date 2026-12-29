//go:build windows

package platform

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"easemyprints/printagent/internal/core"
)

var (
	winspool = syscall.NewLazyDLL("winspool.drv")
	crypt32  = syscall.NewLazyDLL("crypt32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")
	advapi32 = syscall.NewLazyDLL("advapi32.dll")

	procEnumPrinters       = winspool.NewProc("EnumPrintersW")
	procOpenPrinter        = winspool.NewProc("OpenPrinterW")
	procEnumJobs           = winspool.NewProc("EnumJobsW")
	procSetJob             = winspool.NewProc("SetJobW")
	procGetPrinter         = winspool.NewProc("GetPrinterW")
	procSetPrinter         = winspool.NewProc("SetPrinterW")
	procDocumentProperties = winspool.NewProc("DocumentPropertiesW")
	procClosePrinter       = winspool.NewProc("ClosePrinter")
	procGetDefaultPrinter  = winspool.NewProc("GetDefaultPrinterW")
	procDeviceCapabilities = winspool.NewProc("DeviceCapabilitiesW")
	procCryptProtect       = crypt32.NewProc("CryptProtectData")
	procCryptUnprotect     = crypt32.NewProc("CryptUnprotectData")
	procLocalFree          = kernel32.NewProc("LocalFree")
	procCreateMutex        = kernel32.NewProc("CreateMutexW")
	procRegCreateKeyEx     = advapi32.NewProc("RegCreateKeyExW")
	procRegSetValueEx      = advapi32.NewProc("RegSetValueExW")
	procRegDeleteValue     = advapi32.NewProc("RegDeleteValueW")
	procRegCloseKey        = advapi32.NewProc("RegCloseKey")
)

type Windows struct {
	DataDir string // %LOCALAPPDATA%\EaseMyPrints\PrintAgent
	ExeDir  string
	// Log agent ki log file hai (main set karta hai). DEVMODE
	// force / reaper jaise platform faisle yahin darj hote
	// hain taaki agli baar stretch/atka job aaye to saboot
	// mile, andaza nahi. Nil ho to chup.
	Log *log.Logger

	// submitLocks per-printer submit taala hai: DEVMODE
	// set -> submit -> restore ek hi printer par do submit
	// ke beech na ghuse (dusra printer alag chal sakta hai).
	submitMu    sync.Mutex
	submitLocks map[string]*sync.Mutex
	// reapPending woh atke job hain jinka printed saboot
	// pakka tha, done report ho gaya, par queue se cancel
	// usi pal nahi hua (v1.3.6 in-queue proof-clear).
	// Heartbeat scan (ListPrinters) par hadd ke saath cancel
	// retry hota hai.
	reapMu      sync.Mutex
	reapPending map[string]*pendingReap

	// DeviceCapabilities printer driver DLL load karke chalta hai —
	// offline/network printer par ye call bahut slow/atki ho sakti
	// hai. Capability (colour/duplex/paper) lagbhag kabhi nahi
	// badalti, isliye per-printer cache; har heartbeat par driver
	// ko dobara nahi jagate. Yahi purane version mein spooler par
	// har 2 second (heartbeat + poll dono) bojh dalta tha.
	capsMu    sync.Mutex
	capsCache map[string]capsEntry
}

type capsEntry struct {
	colour, duplex bool
	paperNames     []string
	at             time.Time
}

func New() (*Windows, error) {
	local := os.Getenv("LOCALAPPDATA")
	if local == "" {
		home, _ := os.UserHomeDir()
		local = filepath.Join(home, "AppData", "Local")
	}
	dir := filepath.Join(local, "EaseMyPrints", "PrintAgent")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	exe, _ := os.Executable()
	return &Windows{DataDir: dir, ExeDir: filepath.Dir(exe)}, nil
}

func (w *Windows) OSName() string { return "Windows" }

// logf platform faisla log file mein darj karta hai (nil-safe).
func (w *Windows) logf(format string, args ...any) {
	if w != nil && w.Log != nil {
		w.Log.Printf(format, args...)
	}
}

// printerSubmitLock us printer ka submit taala deta hai.
func (w *Windows) printerSubmitLock(printer string) *sync.Mutex {
	w.submitMu.Lock()
	defer w.submitMu.Unlock()
	if w.submitLocks == nil {
		w.submitLocks = map[string]*sync.Mutex{}
	}
	key := strings.ToLower(printer)
	m := w.submitLocks[key]
	if m == nil {
		m = &sync.Mutex{}
		w.submitLocks[key] = m
	}
	return m
}

func utf16(s string) *uint16 {
	p, _ := syscall.UTF16PtrFromString(s)
	return p
}

func utf16ToString(p *uint16) string {
	if p == nil {
		return ""
	}
	var out []uint16
	for i := 0; ; i++ {
		c := *(*uint16)(unsafe.Add(unsafe.Pointer(p), i*2))
		if c == 0 {
			break
		}
		out = append(out, c)
		if len(out) > 1024 {
			break
		}
	}
	return syscall.UTF16ToString(out)
}

// PRINTER_INFO_2W (64-bit layout)
type printerInfo2 struct {
	pServerName, pPrinterName, pShareName, pPortName, pDriverName *uint16
	pComment, pLocation                                           *uint16
	pDevMode                                                      uintptr
	pSepFile, pPrintProcessor, pDatatype, pParameters             *uint16
	pSecurityDescriptor                                           uintptr
	Attributes, Priority, DefaultPriority                         uint32
	StartTime, UntilTime, Status, cJobs, AveragePPM               uint32
}

func defaultPrinter() string {
	var size uint32
	procGetDefaultPrinter.Call(0, uintptr(unsafe.Pointer(&size)))
	if size == 0 {
		return ""
	}
	buf := make([]uint16, size)
	r, _, _ := procGetDefaultPrinter.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)))
	if r == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf)
}

const (
	dcPapers     = 2
	dcPaperNames = 16
	dcDuplex     = 7
	dcColor      = 32
)

func deviceCaps(printer, port string, capID int) int {
	r, _, _ := procDeviceCapabilities.Call(
		uintptr(unsafe.Pointer(utf16(printer))),
		uintptr(unsafe.Pointer(utf16(port))),
		uintptr(capID), 0, 0)
	return int(int32(r))
}

// paperNames naam + driver ka count deta hai; count <= 0 matlab
// driver call fail (caps cache nahi hoga).
func paperNames(printer, port string) ([]string, int) {
	count := deviceCaps(printer, port, dcPaperNames)
	if count <= 0 || count > 512 {
		return nil, count
	}
	buf := make([]uint16, count*64) // har naam 64 WCHAR
	r, _, _ := procDeviceCapabilities.Call(
		uintptr(unsafe.Pointer(utf16(printer))),
		uintptr(unsafe.Pointer(utf16(port))),
		uintptr(dcPaperNames), uintptr(unsafe.Pointer(&buf[0])), 0)
	if int(int32(r)) <= 0 {
		return nil, -1
	}
	names := []string{}
	for i := 0; i < count; i++ {
		name := syscall.UTF16ToString(buf[i*64 : (i+1)*64])
		if name != "" {
			names = append(names, name)
		}
	}
	return names, count
}

func (w *Windows) ListPrinters() ([]core.RawPrinter, error) {
	// Heartbeat scan hi reaper ka mauka hai: pehle pending
	// atke job saaf karne ki koshish, phir taaza list — saaf
	// hua job usi scan mein Busy/QueueError nahi dikhega.
	w.processPendingReaps()
	return w.listPrinters(true)
}

// CancelSpoolJob core reaper ke liye hai: ID+naam verify karke
// hi cancel hota hai (cancelOwnSpoolJob), dusre ka job kabhi
// nahi.
func (w *Windows) CancelSpoolJob(printer string, jobID uint32, docName string) (bool, bool) {
	return cancelOwnSpoolJob(printer, jobID, docName)
}

// pendingReap done-report ho chuka par queue mein atka apna
// job hai (printed saboot pakka, cancel usi pal fail hua).
type pendingReap struct {
	printer  string
	jobID    uint32
	docName  string
	attempts int
	nextTry  time.Time
}

// Pending reaper ki hadd: itni koshish ke baad chhod do —
// agent scan wala pattern reaper aur Classify ka
// Error/QueueError phir bhi owner ko sach dikhayenge.
const pendingReapMaxAttempts = 12

// queueReap atke job ko reaper list mein dalta hai. Pehli
// retry kuch second baad (monitor abhi-abhi cancel try kar
// chuka hai), phir backoff ke saath.
func (w *Windows) queueReap(printer string, jobID uint32, docName string) {
	w.reapMu.Lock()
	defer w.reapMu.Unlock()
	if w.reapPending == nil {
		w.reapPending = map[string]*pendingReap{}
	}
	key := strings.ToLower(printer) + "|" + fmt.Sprint(jobID) + "|" +
		core.NormalizeSpoolDocument(docName)
	if _, ok := w.reapPending[key]; !ok {
		w.reapPending[key] = &pendingReap{
			printer: printer, jobID: jobID, docName: docName,
			nextTry: time.Now().Add(15 * time.Second),
		}
	}
}

// processPendingReaps due pending jobon ka cancel retry karta
// hai (heartbeat scan par). Cancel ho jaye ya job queue mein
// mile hi na to entry khatm; fail ho to backoff (15s, 30s,
// 60s… zyada se zyada 2 minute) aur hadd ke baad entry khatm.
func (w *Windows) processPendingReaps() {
	now := time.Now()
	var due []*pendingReap
	w.reapMu.Lock()
	for _, p := range w.reapPending {
		if !now.Before(p.nextTry) {
			due = append(due, p)
		}
	}
	w.reapMu.Unlock()
	for _, p := range due {
		cancelled, found := cancelOwnSpoolJob(p.printer, p.jobID, p.docName)
		w.reapMu.Lock()
		key := strings.ToLower(p.printer) + "|" + fmt.Sprint(p.jobID) + "|" +
			core.NormalizeSpoolDocument(p.docName)
		switch {
		case cancelled || !found:
			delete(w.reapPending, key)
			w.logf("reaper: stuck printed job %d (%s) on %q cleared (cancelled %v, found %v)",
				p.jobID, core.NormalizeSpoolDocument(p.docName), p.printer, cancelled, found)
		default:
			p.attempts++
			if p.attempts >= pendingReapMaxAttempts {
				delete(w.reapPending, key)
				w.logf("reaper: stuck printed job %d (%s) on %q could not be cancelled after %d tries — leaving it to the queue error message",
					p.jobID, core.NormalizeSpoolDocument(p.docName), p.printer, p.attempts)
			} else {
				backoff := 15 * time.Second << min(p.attempts, 3)
				p.nextTry = now.Add(backoff)
				w.logf("reaper: stuck printed job %d (%s) on %q cancel failed (try %d), retry in %s",
					p.jobID, core.NormalizeSpoolDocument(p.docName), p.printer, p.attempts, backoff)
			}
		}
		w.reapMu.Unlock()
	}
}

// listPrinters withCaps=false par driver (DeviceCapabilities) ko
// bilkul nahi chhuta — sirf EnumPrinters ki halki jaanch (print ke
// beech queue dekhne ke liye). Caller core mein single-flight +
// cache ke peeche hai, isliye ye call ek samay mein ek hi chalti hai.
func (w *Windows) listPrinters(withCaps bool) ([]core.RawPrinter, error) {
	// Sirf LOCAL: CONNECTIONS network par shared printers dhoondhne
	// jata hai — slow/offline network par spooler wahi atka rehta
	// tha aur poora system slow lagta tha. Is computer par install
	// kiye hue printer (USB/network port wale) LOCAL mein aate hain.
	const flags = 0x00000002 // PRINTER_ENUM_LOCAL
	var buf []byte
	var returned uint32
	for attempt := 0; attempt < 3; attempt++ {
		var needed uint32
		procEnumPrinters.Call(flags, 0, 2, 0, 0,
			uintptr(unsafe.Pointer(&needed)), uintptr(unsafe.Pointer(&returned)))
		if needed == 0 {
			return nil, nil
		}
		if needed > 64<<20 {
			return nil, fmt.Errorf("EnumPrinters: unreasonable size %d", needed)
		}
		buf = make([]byte, needed)
		r, _, err := procEnumPrinters.Call(flags, 0, 2,
			uintptr(unsafe.Pointer(&buf[0])), uintptr(needed),
			uintptr(unsafe.Pointer(&needed)), uintptr(unsafe.Pointer(&returned)))
		if r != 0 {
			break
		}
		if attempt == 2 {
			return nil, fmt.Errorf("EnumPrinters: %v", err)
		}
		// Beech mein printer jud gaya hoga (buffer chhota pada) — retry.
	}
	def := defaultPrinter()
	out := []core.RawPrinter{}
	size := unsafe.Sizeof(printerInfo2{})
	for i := uint32(0); i < returned; i++ {
		info := (*printerInfo2)(unsafe.Pointer(&buf[uintptr(i)*size]))
		name := utf16ToString(info.pPrinterName)
		port := utf16ToString(info.pPortName)
		rp := core.RawPrinter{
			Name:       name,
			DriverName: utf16ToString(info.pDriverName),
			PortName:   port,
			IsDefault:  strings.EqualFold(name, def),
			StatusBits: info.Status,
			// Attributes zaroor: disconnect/band printer ka
			// WORK_OFFLINE bit yahin aata hai, Status aksar 0
			// rehta hai (core.Classify isi se Offline banata hai).
			Attributes: info.Attributes,
			QueueCount: int(info.cJobs),
		}
		if withCaps && !core.IsVirtualPrinter(name) {
			caps := w.printerCaps(name, rp.DriverName, port)
			rp.Colour = caps.colour
			rp.Duplex = caps.duplex
			rp.PaperNames = caps.paperNames
			// Asal printing ka saboot job-level hai (EnumJobs).
			// Sirf queue wale printer par, aur ye poori scan
			// core ke cache/single-flight ke peeche zyada se
			// zyada har 5 second chalti hai — low-end halka.
			if rp.QueueCount > 0 {
				// Poori job jaankari (status+pages+Submitted
				// UTC): Classify PRINTING+Error wale taaza
				// job ko asal printing (Busy) aur purane
				// atke ghost ko Error alag kar sakta hai.
				if infos, ok := jobInfos(name, rp.QueueCount); ok {
					rp.Jobs = infos
					rp.JobStatuses = make([]uint32, len(infos))
					for i, j := range infos {
						rp.JobStatuses[i] = j.Status
					}
				}
			}
		}
		out = append(out, rp)
	}
	return out, nil
}

// JOB_INFO_1W layout (64-bit par 96 byte, 32-bit par 64 byte —
// Go alignment dono par Windows layout se milta hai).
type jobInfo1 struct {
	JobID                           uint32
	pPrinterName, pMachineName      *uint16
	pUserName, pDocument, pDatatype *uint16
	pStatus                         *uint16
	Status, Priority, Position      uint32
	TotalPages, PagesPrinted        uint32
	Submitted                       [8]uint16 // SYSTEMTIME
}

// jobInfos queue ke har job ka ID + pDocument naam + status bits +
// pages deta hai (EnumJobs level 1). Dusra jawab ok=false matlab
// EnumJobs fail hua (khali queue se alag hai — pehchan par bharosa
// tab nahi kar sakte).
func jobInfos(printer string, queueCount int) ([]core.SpoolJob, bool) {
	var handle uintptr
	r, _, _ := procOpenPrinter.Call(
		uintptr(unsafe.Pointer(utf16(printer))),
		uintptr(unsafe.Pointer(&handle)), 0)
	if r == 0 || handle == 0 {
		return nil, false
	}
	defer procClosePrinter.Call(handle)
	noJobs := queueCount
	if noJobs > 128 {
		noJobs = 128
	}
	if noJobs < 16 {
		noJobs = 16
	}
	var buf []byte
	for attempt := 0; attempt < 3; attempt++ {
		var needed, returned uint32
		var bufPtr uintptr
		if len(buf) > 0 {
			bufPtr = uintptr(unsafe.Pointer(&buf[0]))
		}
		r, _, _ := procEnumJobs.Call(handle, 0, uintptr(noJobs), 1,
			bufPtr, uintptr(len(buf)),
			uintptr(unsafe.Pointer(&needed)),
			uintptr(unsafe.Pointer(&returned)))
		if r != 0 {
			if returned > uint32(noJobs) {
				returned = uint32(noJobs)
			}
			size := unsafe.Sizeof(jobInfo1{})
			if uintptr(len(buf)) < uintptr(returned)*size {
				return nil, false
			}
			out := make([]core.SpoolJob, 0, returned)
			for i := uint32(0); i < returned; i++ {
				info := (*jobInfo1)(unsafe.Pointer(&buf[uintptr(i)*size]))
				out = append(out, core.SpoolJob{
					ID: info.JobID, Status: info.Status,
					PagesPrinted: info.PagesPrinted, TotalPages: info.TotalPages,
					Document: utf16ToString(info.pDocument),
					// Submitted UTC hai, local NAHI — local
					// parse karne se IST par har job 5.5
					// ghante purana lag kar match se bahar
					// ho jata tha (core.SpoolSubmittedTime).
					Submitted: core.SpoolSubmittedTime(info.Submitted),
				})
			}
			return out, true
		}
		if needed == 0 || needed > 16<<20 {
			return nil, false
		}
		buf = make([]byte, needed)
	}
	return nil, false
}

// cancelOwnSpoolJob APNA job queue se hatata hai — cancel se pehle
// dobara EnumJobs karke pakka karta hai ke is ID par ab bhi hamari
// file ke naam wala job hi hai (ID reuse / race mein dusre ka job
// kabhi cancel nahi hoga). Jawab: (cancel hua, matching job mila).
func cancelOwnSpoolJob(printer string, jobID uint32, docName string) (bool, bool) {
	queue, _, _, _ := (&Windows{}).printerState(printer)
	jobs, ok := jobInfos(printer, queue)
	if !ok {
		return false, false
	}
	found := false
	for _, j := range jobs {
		if j.ID == jobID && core.NormalizeSpoolDocument(j.Document) == core.NormalizeSpoolDocument(docName) {
			found = true
			break
		}
	}
	if !found {
		return false, false // dusre ka job hai ya gaya — haath nahi lagayenge
	}
	var handle uintptr
	r, _, _ := procOpenPrinter.Call(
		uintptr(unsafe.Pointer(utf16(printer))),
		uintptr(unsafe.Pointer(&handle)), 0)
	if r == 0 || handle == 0 {
		return false, true
	}
	defer procClosePrinter.Call(handle)
	const jobControlDelete = 5
	r, _, _ = procSetJob.Call(handle, uintptr(jobID), 0, 0, jobControlDelete)
	return r != 0, true
}

// printerCaps driver se capability sirf cache miss / 15 minute baad
// padhta hai. Cache lock driver call ke dauraan nahi pakda jata.
func (w *Windows) printerCaps(name, driver, port string) capsEntry {
	key := strings.ToLower(name + "|" + driver + "|" + port)
	w.capsMu.Lock()
	if w.capsCache == nil {
		w.capsCache = map[string]capsEntry{}
	}
	if e, ok := w.capsCache[key]; ok && time.Since(e.at) < 15*time.Minute {
		w.capsMu.Unlock()
		return e
	}
	w.capsMu.Unlock()
	colourRaw := deviceCaps(name, port, dcColor)
	duplexRaw := deviceCaps(name, port, dcDuplex)
	names, paperCount := paperNames(name, port)
	e := capsEntry{
		colour:     colourRaw == 1,
		duplex:     duplexRaw == 1,
		paperNames: names,
		at:         time.Now(),
	}
	// Driver call fail ho to cache BILKUL nahi: warna printer 15
	// minute tak galat capability (bw/bina paper) report karta
	// rehta hai. Agli scan par phir koshish hogi.
	if core.CapsFailed(colourRaw, duplexRaw, paperCount) || len(names) == 0 {
		return e
	}
	w.capsMu.Lock()
	w.capsCache[key] = e
	w.capsMu.Unlock()
	return e
}

// printerState us printer ke queue count + status/attribute bits
// deta hai. Attributes bhi: disconnect printer ka WORK_OFFLINE
// bit wahi aata hai, Status aksar 0 rehta hai.
func (w *Windows) printerState(name string) (queue int, status, attrs uint32, found bool) {
	raw, err := w.listPrinters(false) // driver caps nahi — halki jaanch
	if err != nil {
		return 0, 0, 0, false
	}
	for _, p := range raw {
		if strings.EqualFold(p.Name, name) {
			return p.QueueCount, p.StatusBits, p.Attributes, true
		}
	}
	return 0, 0, 0, false
}

// ============================================================
// DEVMODE scale 100% force (v1.3.6): driver ki saved private
// Page Layout/scaling setting (Canon Printing Preferences
// mein saved Fit-to-Page/layout) Sumatra ke noscale ke upar
// apna scale laga kar passport photo ~1.26x stretch kar rahi
// thi. Submit se pehle per-user DEVMODE (PRINTER_INFO_9)
// DocumentProperties se merge karke badla jata hai:
//   - input DEVMODE sirf public hissa hai (dmDriverExtra=0),
//     isliye driver private layout apne default se regenerate
//     karta hai — saved Fit-to-Page/scaling khatm
//   - usse pehle per-user default hata diya jata hai, taaki
//     driver merge ke waqt registry se saved layout wapas na
//     utha le
//   - dmScale=100, paper settings ke hisaab se (A4=9, photo
//     custom width/length), orientation portrait (Sumatra
//     auto-rotation confirmed flow hai), dmCopies=1 (copies
//     Sumatra token sambhalta hai), colour/duplex settings se
//   - media type / paper source (tray) / quality jaise owner
//     ke saved public fields preserve rehte hain
// Submit ke baad purana per-user DEVMODE wapas lag jata hai
// (job ka DEVMODE spool hote hi pakka ho chuka hota hai), is
// liye owner ki baaki apps ki settings nahi badalti. Koi bhi
// kadam fail ho to print rukta nahi: purane raaste se submit
// hota hai aur wajah log mein jaati hai.
// ============================================================

// devModeW DEVMODEW ka public hissa hai (220 byte). Private
// driver data iske baad aata hai aur hum use kabhi haath se
// nahi banate — woh hamesha driver DocumentProperties se
// deta hai.
type devModeW struct {
	DeviceName    [32]uint16
	SpecVersion   uint16
	DriverVersion uint16
	Size          uint16
	DriverExtra   uint16
	Fields        uint32
	Orientation   int16
	PaperSize     int16
	PaperLength   int16
	PaperWidth    int16
	Scale         int16
	Copies        int16
	DefaultSource int16
	PrintQuality  int16
	Color         int16
	Duplex        int16
	YResolution   int16
	TTOption      int16
	Collate       int16
	FormName      [32]uint16
	LogPixels     uint16
	BitsPerPel    uint32
	PelsWidth     uint32
	PelsHeight    uint32
	DisplayFlags  uint32
	DisplayFreq   uint32
	ICMMethod     uint32
	ICMIntent     uint32
	MediaType     uint32
	DitherType    uint32
	Reserved1     uint32
	Reserved2     uint32
	PanningWidth  uint32
	PanningHeight uint32
}

const devModePublicSize = 220

// printerDefaultsW PRINTER_DEFAULTSW hai.
type printerDefaultsW struct {
	pDatatype     *uint16
	pDevMode      uintptr
	DesiredAccess uint32
}

// printerInfo9 PRINTER_INFO_9 hai (per-user default DEVMODE).
type printerInfo9 struct {
	pDevMode uintptr
}

const (
	printerAccessUse   = 0x00000008
	printerAllAccess   = 0x000F000C
	dmInBuffer         = 8
	dmOutBuffer        = 2
	dmFieldOrientation = 0x00000001
	dmFieldPaperSize   = 0x00000002
	dmFieldPaperLength = 0x00000004
	dmFieldPaperWidth  = 0x00000008
	dmFieldScale       = 0x00000010
	dmFieldCopies      = 0x00000100
	dmFieldColor       = 0x00000800
	dmFieldDuplex      = 0x00001000
	dmFieldFormName    = 0x00010000
	dmColorColour      = 1
	dmColorMonochrome  = 2
)

// openPrinterForDevMode DEVMODE kaam ke liye printer kholta
// hai. Pehle ALL_ACCESS (SetPrinter ke liye pakka), fail ho
// to ACCESS_USE (per-user default ke liye aam taur par kaafi;
// network printer par ALL_ACCESS aksar mana hota hai).
func openPrinterForDevMode(printer string) (uintptr, bool) {
	for _, access := range []uint32{printerAllAccess, printerAccessUse} {
		pd := printerDefaultsW{DesiredAccess: access}
		var handle uintptr
		r, _, _ := procOpenPrinter.Call(
			uintptr(unsafe.Pointer(utf16(printer))),
			uintptr(unsafe.Pointer(&handle)),
			uintptr(unsafe.Pointer(&pd)))
		if r != 0 && handle != 0 {
			return handle, true
		}
	}
	return 0, false
}

// getPerUserDevMode abhi ka per-user DEVMODE bytes deta hai
// (nil = per-user default hai hi nahi, global default chal
// raha hai). ok=false matlab GetPrinter fail — purana
// DEVMODE surakshit nahi hai, isliye kuch badalna bhi nahi.
func getPerUserDevMode(handle uintptr) (dm []byte, ok bool) {
	var needed uint32
	procGetPrinter.Call(handle, 9, 0, 0, uintptr(unsafe.Pointer(&needed)))
	if needed == 0 || needed > 1<<20 {
		return nil, false
	}
	buf := make([]byte, needed)
	r, _, _ := procGetPrinter.Call(handle, 9,
		uintptr(unsafe.Pointer(&buf[0])), uintptr(needed),
		uintptr(unsafe.Pointer(&needed)))
	if r == 0 {
		return nil, false
	}
	info := (*printerInfo9)(unsafe.Pointer(&buf[0]))
	if info.pDevMode == 0 {
		return nil, true
	}
	// pDevMode isi buffer ke andar ka pointer hai; offset se
	// padho taaki hadd ke bahar kabhi na jayein.
	offset := int(info.pDevMode - uintptr(unsafe.Pointer(&buf[0])))
	if offset < 0 || offset+devModePublicSize > len(buf) {
		return nil, false
	}
	pub := (*devModeW)(unsafe.Pointer(&buf[offset]))
	size := int(pub.Size) + int(pub.DriverExtra)
	if size < devModePublicSize || offset+size > len(buf) {
		return nil, false
	}
	out := make([]byte, size)
	copy(out, buf[offset:offset+size])
	return out, true
}

// setPerUserDevMode per-user DEVMODE lagata hai; dm nil ho to
// per-user default hat jata hai (global default chalega).
func setPerUserDevMode(handle uintptr, dm []byte) bool {
	info := printerInfo9{}
	if len(dm) > 0 {
		info.pDevMode = uintptr(unsafe.Pointer(&dm[0]))
	}
	r, _, _ := procSetPrinter.Call(handle, 9,
		uintptr(unsafe.Pointer(&info)), 0)
	return r != 0
}

// currentDevMode driver ka abhi ka poora DEVMODE deta hai
// (DocumentProperties DM_OUT_BUFFER — per-user default ke
// hisaab se). Public fields preserve karne ke liye hai.
func currentDevMode(handle uintptr, printer string) []byte {
	r, _, _ := procDocumentProperties.Call(0, handle,
		uintptr(unsafe.Pointer(utf16(printer))), 0, 0, 0)
	size := int(int32(r))
	if size < devModePublicSize || size > 1<<20 {
		return nil
	}
	buf := make([]byte, size)
	r, _, _ = procDocumentProperties.Call(0, handle,
		uintptr(unsafe.Pointer(utf16(printer))),
		uintptr(unsafe.Pointer(&buf[0])), 0, dmOutBuffer)
	if int32(r) < 0 {
		return nil
	}
	return buf
}

// applyDevModeSettings DEVMODE buffer ke public fields par
// force wali settings lagata hai (scale/paper/orientation/
// copies/colour/duplex). Baaki public fields (media, tray,
// quality) jyon ke tyon rehte hain.
func applyDevModeSettings(buf []byte, printer string, s core.PrintSettings) {
	dm := (*devModeW)(unsafe.Pointer(&buf[0]))
	want := core.DevModeForSettings(s)
	if dm.DeviceName[0] == 0 {
		name, _ := syscall.UTF16FromString(printer)
		copy(dm.DeviceName[:], name)
	}
	if dm.SpecVersion == 0 {
		dm.SpecVersion = 0x0401
	}
	dm.Orientation = want.Orientation
	dm.PaperSize = want.PaperSize
	dm.Scale = want.Scale
	dm.Copies = want.Copies
	if want.Colour {
		dm.Color = dmColorColour
	} else {
		dm.Color = dmColorMonochrome
	}
	dm.Duplex = want.Duplex
	dm.Fields |= dmFieldOrientation | dmFieldPaperSize |
		dmFieldScale | dmFieldCopies | dmFieldColor | dmFieldDuplex
	if want.PaperSize == 256 {
		// Custom photo size: width/length lazmi hain.
		dm.PaperWidth = want.PaperWidth
		dm.PaperLength = want.PaperLength
		dm.Fields |= dmFieldPaperLength | dmFieldPaperWidth
	} else {
		// Standard size (A4/A3/...): width/length aur form
		// naam driver khud bharega. v1.3.6 mein ye dono
		// zabardasti dene/saaf karne se Canon ne landscape
		// form resolve kiya aur passport sheet 90 degree
		// ghum gayi, 6th column kata (Basit 2026-12-26).
		dm.PaperWidth = 0
		dm.PaperLength = 0
		dm.Fields &^= dmFieldPaperLength | dmFieldPaperWidth
	}
}

// forcePrintDevMode submit se pehle per-user DEVMODE ko
// scale-100/normal-layout par lata hai aur restore function
// deta hai jo submit ke baad purana per-user DEVMODE wapas
// lagata hai. Har fail par print purane raaste se jayega
// (restore tab bhi purana DEVMODE wapas lagayega agar
// per-user default hataya ja chuka tha) aur wajah log hogi.
func (w *Windows) forcePrintDevMode(printer string, s core.PrintSettings) func() {
	noop := func() {}
	if unsafe.Sizeof(devModeW{}) != devModePublicSize {
		w.logf("devmode: DEVMODE layout %d byte hai, %d chahiye — purana raasta", unsafe.Sizeof(devModeW{}), devModePublicSize)
		return noop
	}
	handle, ok := openPrinterForDevMode(printer)
	if !ok {
		w.logf("devmode: printer %q khula nahi — purana raasta", printer)
		return noop
	}
	orig, ok := getPerUserDevMode(handle)
	if !ok {
		w.logf("devmode: printer %q ka per-user DEVMODE padha nahi gaya — purana raasta", printer)
		procClosePrinter.Call(handle)
		return noop
	}
	restored := false
	restore := func() {
		if restored {
			return
		}
		restored = true
		if !setPerUserDevMode(handle, orig) {
			w.logf("devmode: printer %q ka purana per-user DEVMODE wapas nahi laga", printer)
		}
		procClosePrinter.Call(handle)
	}
	// Saved private layout registry se wapas na aaye: per-user
	// default pehle hatao, phir base padho, phir merge karo.
	// Hatana fail ho to bhi merge try hoga, sirf log hoga.
	if orig != nil && !setPerUserDevMode(handle, nil) {
		w.logf("devmode: printer %q ka saved per-user DEVMODE hata nahi — merge phir bhi try hoga", printer)
	}
	// Base per-user hatane KE BAAD ka driver default hai.
	// Usmein se sirf tray/media/quality whitelist preserve
	// hoga — poora saved public block uthane se saved
	// orientation/layout ke beej merge mein chale jate the
	// (v1.3.6 sideways sheet ki ek jad).
	base := currentDevMode(handle, printer)
	// Input sirf public hissa: private layout driver apne
	// default se regenerate karega, saved Fit-to-Page khatm.
	in := make([]byte, devModePublicSize)
	inDM := (*devModeW)(unsafe.Pointer(&in[0]))
	if len(base) >= devModePublicSize {
		b := (*devModeW)(unsafe.Pointer(&base[0]))
		inDM.DefaultSource = b.DefaultSource
		inDM.PrintQuality = b.PrintQuality
		inDM.YResolution = b.YResolution
		inDM.MediaType = b.MediaType
		inDM.DitherType = b.DitherType
		inDM.ICMMethod = b.ICMMethod
		inDM.ICMIntent = b.ICMIntent
		const preserveFields = 0x00000200 | // DM_DEFAULTSOURCE
			0x00000400 | // DM_PRINTQUALITY
			0x00002000 | // DM_YRESOLUTION
			0x00200000 | // DM_ICMMETHOD
			0x01000000 | // DM_ICMINTENT
			0x02000000 | // DM_MEDIATYPE
			0x04000000 // DM_DITHERTYPE
		inDM.Fields |= b.Fields & preserveFields
	}
	inDM.Size = devModePublicSize
	inDM.DriverExtra = 0
	applyDevModeSettings(in, printer, s)
	r, _, _ := procDocumentProperties.Call(0, handle,
		uintptr(unsafe.Pointer(utf16(printer))), 0, 0, 0)
	size := int(int32(r))
	if size < devModePublicSize || size > 1<<20 {
		w.logf("devmode: printer %q DocumentProperties size %d — submit global default par jayega", printer, size)
		return restore
	}
	out := make([]byte, size)
	r, _, _ = procDocumentProperties.Call(0, handle,
		uintptr(unsafe.Pointer(utf16(printer))),
		uintptr(unsafe.Pointer(&out[0])),
		uintptr(unsafe.Pointer(&in[0])),
		dmInBuffer|dmOutBuffer)
	if int32(r) < 0 {
		w.logf("devmode: printer %q DocumentProperties merge fail (%d) — submit global default par jayega", printer, int32(r))
		return restore
	}
	// EK hi merge, aur merge ke baad public fields ko haath
	// NAHI lagana. v1.3.6 merge ke baad public portrait
	// dobara likh kar bina verify install kar deta tha:
	// public portrait, Canon private layout landscape —
	// driver ne sheet 90 degree ghuma di, 6th column kata
	// (Basit 2026-12-26 00:56). Ab merged DEVMODE jyon ka
	// tyon verify hoga; mismatch ho to woh install hi nahi
	// hoga, purana per-user DEVMODE wapas lagega aur print
	// purane raaste se jayega — inconsistent DEVMODE kabhi
	// nahi.
	merged := out
	got := (*devModeW)(unsafe.Pointer(&merged[0]))
	want := core.DevModeForSettings(s)
	wantColor := int16(dmColorMonochrome)
	if want.Colour {
		wantColor = dmColorColour
	}
	mismatch := got.Orientation != want.Orientation ||
		got.PaperSize != want.PaperSize ||
		got.Scale != want.Scale ||
		got.Copies != want.Copies ||
		got.Duplex != want.Duplex ||
		got.Color != wantColor ||
		(want.PaperSize == 256 &&
			(got.PaperWidth != want.PaperWidth ||
				got.PaperLength != want.PaperLength))
	if mismatch {
		w.logf("devmode: printer %q merged DEVMODE mismatch — orientation %d (want %d), paper %d %dx%d (want %d %dx%d), scale %d, copies %d, duplex %d, color %d — install nahi kiya, purana raasta",
			printer, got.Orientation, want.Orientation,
			got.PaperSize, got.PaperWidth, got.PaperLength,
			want.PaperSize, want.PaperWidth, want.PaperLength,
			got.Scale, got.Copies, got.Duplex, got.Color)
		restore()
		return noop
	}
	if !setPerUserDevMode(handle, merged) {
		w.logf("devmode: printer %q par merged DEVMODE laga nahi — submit global default par jayega", printer)
		return restore
	}
	// Log ASAL merged values ka hai, want ka nahi — taaki
	// laptop log se pakka ho kya install hua tha.
	w.logf("devmode: printer %q merged DEVMODE install — orientation %d, paper %d %dx%d, scale %d, copies %d, duplex %d, color %d",
		printer, got.Orientation, got.PaperSize,
		got.PaperWidth, got.PaperLength, got.Scale,
		got.Copies, got.Duplex, got.Color)
	return restore
}

// errSubmitTimeout: SumatraPDF spool karte-karte atka. Job queue
// mein ban chuka ho sakta hai aur baad mein chhap sakta hai —
// caller apna job dhoondh kar cancel karega, na mile/cancel na ho
// to uncertain (duplicate print rokna sabse pehle).
var errSubmitTimeout = errors.New("print engine timed out")

// submitPDF SumatraPDF se job spooler queue mein dalta hai aur
// spool hote hi wapas aata hai. Engine atke to timeout par process
// band karke error — kabhi hamesha ke liye latka nahi rehta.
// Submit se pehle DEVMODE scale 100% force hota hai (driver ki
// saved Page Layout/scaling khatm, v1.3.6) aur spool hote hi
// purana per-user DEVMODE wapas lag jata hai; DEVMODE fail ho
// to print purane raaste se hi jata hai, rukta kabhi nahi.
func (w *Windows) submitPDF(file, printer string, s core.PrintSettings, timeout time.Duration) error {
	restore, err := w.submitPDFHeld(file, printer, s, timeout)
	restore()
	return err
}

// submitPDFHeld submitPDF jaisa hi hai, par forced DEVMODE
// ka restore caller ko deta hai: PrintPDF use monitor khatm
// hone tak rakhta hai, taaki job render/despool hote waqt
// purana saved DEVMODE beech mein wapas na aa jaye
// (v1.3.7 — spool hote hi restore ek uncontrolled variable
// tha). Restore hamesha non-nil hai.
func (w *Windows) submitPDFHeld(file, printer string, s core.PrintSettings, timeout time.Duration) (func(), error) {
	noop := func() {}
	sumatra := filepath.Join(w.ExeDir, "SumatraPDF.exe")
	if _, err := os.Stat(sumatra); err != nil {
		sumatra = filepath.Join(w.DataDir, "SumatraPDF.exe")
	}
	if _, err := os.Stat(sumatra); err != nil {
		return noop, errors.New("print engine missing — please reinstall the Print Agent")
	}
	lock := w.printerSubmitLock(printer)
	lock.Lock()
	defer lock.Unlock()
	restoreDevMode := w.forcePrintDevMode(printer, s)
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	// Sirf file ka naam do, poora path nahi — Windows print queue
	// mein job naam saaf dikhe ("EaseMyPrints-order-doc0.pdf"),
	// customer/owner ko computer ka poora path na dikhe. Yahi naam
	// pDocument mein aata hai aur apna job isi se pehchana jata hai.
	cmd := exec.CommandContext(ctx, sumatra,
		"-print-to", printer,
		"-print-settings", core.SumatraSettings(s),
		"-silent", filepath.Base(file))
	cmd.Dir = filepath.Dir(file)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out, err := cmd.CombinedOutput()
	if err != nil {
		if ctx.Err() != nil {
			return restoreDevMode, fmt.Errorf("%w — please check the printer", errSubmitTimeout)
		}
		return restoreDevMode, fmt.Errorf("print failed: %v %s", err, strings.TrimSpace(string(out)))
	}
	return restoreDevMode, nil
}

// spoolSnapshot submit se pehle queue ke job ID note karta hai.
func (w *Windows) spoolSnapshot(printer string) map[uint32]bool {
	queue, _, _, _ := w.printerState(printer)
	before := map[uint32]bool{}
	if jobs, ok := jobInfos(printer, queue); ok {
		for _, j := range jobs {
			before[j.ID] = true
		}
	}
	return before
}

// findOwnJob queue mein apna (naam-match wala, naya) job dhoondta hai.
func (w *Windows) findOwnJob(printer string, before map[uint32]bool, docName string, submitStart time.Time) *core.SpoolJob {
	job, _ := w.findOwnJobState(printer, before, docName, submitStart)
	return job
}

// findOwnJobState findOwnJob ke saath ye bhi batata hai ke
// EnumJobs safal hua kya — fail hone par "job gayab" nahi mana
// jayega (watcher/monitor dono ke liye lazmi farq hai).
func (w *Windows) findOwnJobState(printer string, before map[uint32]bool, docName string, submitStart time.Time) (*core.SpoolJob, bool) {
	queue, _, _, _ := w.printerState(printer)
	jobs, ok := jobInfos(printer, queue)
	if !ok {
		return nil, false
	}
	return core.MatchOwnSpoolJob(before, docName, submitStart, jobs), true
}

// spoolWatch submit ke DAURAAN apne job ko dekhta rehta hai.
// Pehchan pehle submit ke BAAD shuru hoti thi: SumatraPDF spool
// karke wapas aata hai aur tez/direct print mein job tab tak
// chhap kar queue se nikal chuka ho sakta hai — phir woh kabhi
// dikhta hi nahi tha aur safal print bhi "could not be found"
// uncertain ban jata tha. Watcher har 250ms poll karke
// SpoolTracker mein saboot (PRINTING muddat, pages, PRINTED
// bit) jama karta hai; monitor wahi tracker aage badhata hai.
type spoolWatch struct {
	mu      sync.Mutex
	tracker core.SpoolTracker
	stop    chan struct{}
	done    chan struct{}
}

func (w *Windows) startSpoolWatch(printer string, before map[uint32]bool, docName string, submitStart time.Time) *spoolWatch {
	sw := &spoolWatch{stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(sw.done)
		for {
			if job, ok := w.findOwnJobState(printer, before, docName, submitStart); ok {
				sw.mu.Lock()
				sw.tracker.Observe(job, time.Now())
				sw.mu.Unlock()
			}
			select {
			case <-sw.stop:
				return
			case <-time.After(250 * time.Millisecond):
			}
		}
	}()
	return sw
}

// finish watcher rok kar jama kiya tracker deta hai.
func (sw *spoolWatch) finish() core.SpoolTracker {
	close(sw.stop)
	<-sw.done
	sw.mu.Lock()
	defer sw.mu.Unlock()
	return sw.tracker
}

// cleanupSubmitted submit fail/timeout ke baad apna job dhoondh kar
// cancel karta hai (wait tak poll — job der se dikh sakta hai).
// Jawab: mila hua job (nil = nahi mila) aur cancel hua kya.
// Dusre ke job ko kabhi haath nahi lagta (naam match lazmi hai).
func (w *Windows) cleanupSubmitted(printer string, before map[uint32]bool, docName string, submitStart time.Time, wait time.Duration) (*core.SpoolJob, bool) {
	deadline := time.Now().Add(wait)
	for {
		if mine := w.findOwnJob(printer, before, docName, submitStart); mine != nil {
			cancelled, _ := cancelOwnSpoolJob(printer, mine.ID, docName)
			return mine, cancelled
		}
		if time.Now().After(deadline) {
			return nil, false
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// SubmitPDF sirf spooler mein job dalta hai (test print): print
// khatm hone ka intezaar nahi, isliye owner ko turant jawab milta
// hai chahe queue mein purana atka job hi kyun na ho. 45s hadd
// low-end laptop par bhi spool ke liye bahut hai. Timeout/fail par
// apna aadha-bana job cancel karne ki koshish hoti hai taaki test
// page baad mein achanak na nikle.
func (w *Windows) SubmitPDF(file, printer string, s core.PrintSettings) error {
	docName := filepath.Base(file)
	before := w.spoolSnapshot(printer)
	submitStart := time.Now()
	if err := w.submitPDF(file, printer, s, 45*time.Second); err != nil {
		wait := 2 * time.Second
		if errors.Is(err, errSubmitTimeout) {
			wait = 5 * time.Second
		}
		w.cleanupSubmitted(printer, before, docName, submitStart, wait)
		return err
	}
	return nil
}

// PrintPDF SumatraPDF se silent print karta hai aur APNE job ko
// pDocument naam se pehchan kar job-level par dekhta hai:
//   - pehchan sirf naam-match + naya job (race mein dusre ka job
//     kabhi apna nahi, kabhi cancel nahi); watcher submit ke
//     DAURAAN dekhta hai taaki tez print job pehchan se pehle
//     chhap kar gayab na ho jaye (Submitted UTC parse hota hai —
//     local parse IST par har match fail karta tha, v1.2.6)
//   - queue se gayab = done SIRF printed saboot par (PRINTED bit,
//     pagesPrinted kul pages tak, ya kaafi der saaf/progressing
//     PRINTING — Canon pagesPrinted 0 + PRINTING+Error wala case);
//     gayab hote pal offline flicker ho to fault saaf hone ka
//     chhota intezaar; warna uncertain, owner printer check
//     kare — jhoota done kabhi nahi
//   - pages saboot poora ho (maxPages >= expected) aur job
//     queue mein PRINTING atka ho to apna job cancel karke
//     done (v1.3.6 in-queue proof-clear; cancel fail ho to
//     reaper list, dobara submit kabhi nahi)
//   - PRINTING kisi bhi roop mein hadd bhar (pehla page 120s,
//     har extra page +60s) pagesPrinted na badhe = atka job;
//     ghadi cumulative hai, fault flicker use reset nahi
//     karta; saboot na ho to cancel karke uncertain fail
//   - fault sustained 30s (core.SpoolFaultGrace) / queue mein
//     90s bina progress = apna job cancel karke fail; PRINTING
//     ke saath naram Error bit progressing hai, cancel nahi
//   - submit timeout par apna job cancel, na ho to uncertain
//   - ctx cancel (revoked/disconnect) par apna job cancel karke
//     turant wapas
//
// Fail hamesha *core.PrintError hai: pagesPrinted server tak jata
// hai (partial warning) aur Uncertain par document hold par jata
// hai, turant dobara nahi chhapta.
func (w *Windows) PrintPDF(ctx context.Context, file, printer string, s core.PrintSettings) error {
	docName := filepath.Base(file)
	// Pichli koshish ka atka same-name job pehle saaf karo:
	// queue saaf hote hi woh flush hokar wahi document dobara
	// chhap deta tha (duplicate), aur naya job uske peeche
	// Error/cancel ho sakta tha (dusra document gayab).
	// Naam order+index se bandha hai — dusre ka job kabhi
	// haath nahi lagega (cancelOwnSpoolJob naam verify karta hai).
	if queue, _, _, found := w.printerState(printer); found {
		if jobs, ok := jobInfos(printer, queue); ok {
			for _, stale := range core.StaleOwnJobs(jobs, docName) {
				// PRINTING bit, fault bits (paused/error/
				// offline/paper-out/blocked/intervention) nahi.
				if stale.Status&0x00000010 != 0 &&
					stale.Status&0x00000663 == 0 &&
					!core.ReapableStuckJob(stale, time.Now()) {
					// Purana job asal mein chhap raha hai:
					// naya submit duplicate banayega. Uncertain
					// do — agent baaki documents chhap lega,
					// ye hold ke baad retry hoga. Ek chhoot
					// v1.3.6: purana job printed saboot ke saath
					// umar-hadd paar atka ho (passport "1 of 0
					// pages") to woh chhap nahi raha — neeche
					// cancel hokar raasta saaf hoga, warna
					// owner ka Print again bhi hamesha yahin
					// atakta rahega.
					return &core.PrintError{
						Msg:          "the previous print job for this document is still printing — please check the printer for copies",
						PagesPrinted: int(stale.PagesPrinted), PagesKnown: true,
						TotalPages: int(stale.TotalPages), Uncertain: true,
					}
				}
				cancelled, _ := cancelOwnSpoolJob(printer, stale.ID, docName)
				if !cancelled {
					// Cancel nahi hua aur job ab bhi hai to
					// naya submit mat karo (flush duplicate).
					if q2, _, _, f2 := w.printerState(printer); f2 {
						if jobs2, ok2 := jobInfos(printer, q2); ok2 &&
							len(core.StaleOwnJobs(jobs2, docName)) > 0 {
							return &core.PrintError{
								Msg:          "the previous print job for this document is still in the Windows print queue and could not be cancelled — please clear the print queue, then the order will print",
								PagesPrinted: int(stale.PagesPrinted), PagesKnown: true,
								TotalPages: int(stale.TotalPages), Uncertain: true,
							}
						}
					}
				}
			}
		}
	}
	before := w.spoolSnapshot(printer)
	submitStart := time.Now()
	// Submit ke DAURAAN watcher: tez print mein job SumatraPDF
	// ke wapas aane se pehle hi chhap kar queue se nikal sakta
	// hai — pehchan baad mein shuru ho to woh kabhi dikhega hi
	// nahi aur safal print uncertain ban jayega.
	watch := w.startSpoolWatch(printer, before, docName, submitStart)
	restoreDevMode, submitErr := w.submitPDFHeld(file, printer, s, 5*time.Minute)
	// Forced DEVMODE monitor khatm hone tak rahega (v1.3.7).
	defer restoreDevMode()
	tracker := watch.finish()
	if submitErr != nil {
		err := submitErr
		timeout := errors.Is(err, errSubmitTimeout)
		wait := 2 * time.Second
		if timeout {
			wait = 5 * time.Second
		}
		mine, cancelled := w.cleanupSubmitted(printer, before, docName, submitStart, wait)
		switch {
		case mine != nil && cancelled:
			// Apna job cancel ho gaya, kuch print nahi hua:
			// agent printer ready hote hi dobara bhej sakta hai.
			// Cancel safal + 0 page hi kaafi nahi: PRINTING dekha gaya
			// ho ya job queue mein der raha ho toh sheet nikal
			// chuki ho sakti hai (Canon pagesPrinted 0 par atka)
			// — uncertain, dobara submit kabhi nahi.
			retrySafe := mine.PagesPrinted == 0 && !tracker.SawAnyPrinting &&
				tracker.LastSeen.Sub(tracker.FirstSeen) < 4*time.Second
			return &core.PrintError{Msg: err.Error(), PagesPrinted: int(mine.PagesPrinted), PagesKnown: true, TotalPages: int(mine.TotalPages), RetrySafe: retrySafe, Uncertain: !retrySafe}
		case mine != nil:
			return &core.PrintError{Msg: err.Error() + "; the print job could not be cancelled and may still print", PagesPrinted: int(mine.PagesPrinted), PagesKnown: true, TotalPages: int(mine.TotalPages), Uncertain: true}
		case timeout:
			// Job dikha hi nahi: chhap chuka ho sakta hai ya der
			// se queue mein aa sakta hai — uncertain, owner check.
			return &core.PrintError{Msg: err.Error() + "; printing could not be confirmed", Uncertain: true}
		default:
			// Submit fail aur job 2s mein dikha nahi: der se
			// queue mein aakar flush ho sakta hai — RetrySafe
			// bolkar dobara submit duplicate banega. Sirf
			// engine-missing pakka pre-submit fail hai.
			if strings.Contains(err.Error(), "print engine missing") {
				return &core.PrintError{Msg: err.Error(), PagesKnown: true}
			}
			return &core.PrintError{Msg: err.Error() + "; printing could not be confirmed", Uncertain: true}
		}
	}
	// Apna job pehchano: watcher submit ke dauraan dekh chuka
	// ho to wahi pehchan hai (job chhap kar nikal bhi chuka ho
	// to monitor loop tracker ke saboot se faisla karega).
	// Warna naam-match wala naya job 500ms poll, 10s tak.
	var mine *core.SpoolJob
	if tracker.Seen {
		mine = &core.SpoolJob{ID: tracker.JobID,
			PagesPrinted: uint32(tracker.MaxPages),
			TotalPages:   uint32(tracker.TotalPages)}
	}
	identifyDeadline := time.Now().Add(10 * time.Second)
	for mine == nil {
		if ctx.Err() != nil {
			job, cancelled := w.cleanupSubmitted(printer, before, docName, submitStart, 3*time.Second)
			pages, known := 0, job != nil
			if job != nil {
				pages = int(job.PagesPrinted)
			}
			return &core.PrintError{Msg: "printing was stopped", PagesPrinted: pages, PagesKnown: known, Uncertain: !cancelled}
		}
		mine = w.findOwnJob(printer, before, docName, submitStart)
		if mine == nil {
			if time.Now().After(identifyDeadline) {
				break
			}
			time.Sleep(500 * time.Millisecond)
		} else {
			tracker.Observe(mine, time.Now())
		}
	}
	if mine == nil {
		// Naam-match wala job kabhi dikha hi nahi. Print ho gaya
		// hoga ye bolna jhooth hai — saboot nahi hai. Dusre ke
		// job ko cancel bhi nahi karenge. Uncertain: owner check.
		// Printer fault/offline dikhna print-na-hone ka saboot
		// NAHI hai: Canon sheet nikalne ke baad bhi kuch pal
		// offline/error flicker karta hai, aur job naam-match
		// miss hone par asal print ho chuka ho sakta hai.
		// Isliye NotPrinted kabhi nahi — sirf Uncertain, owner
		// check karega, agent khud dobara queue mein nahi
		// bhejega (2026-12-24: 1 sheet ke 5 print).
		msg := "the print job could not be found in the Windows print queue, so printing could not be confirmed"
		fault := ""
		if _, status, attrs, found := w.printerState(printer); found {
			fault = printerFault(status, attrs)
			if fault != "" {
				msg += " (" + fault + ")"
			}
		}
		return &core.PrintError{Msg: msg, Uncertain: true, JobGone: fault == ""}
	}
	myID := mine.ID
	const (
		jobPaused           = 0x00000001
		jobError            = 0x00000002
		jobSpooling         = 0x00000008
		jobPrinting         = 0x00000010
		jobOffline          = 0x00000020
		jobPaperOut         = 0x00000040
		jobPrinted          = 0x00000080
		jobDeleted          = 0x00000100
		jobBlockedDevQ      = 0x00000200
		jobUserIntervention = 0x00000400
		jobComplete         = 0x00001000
		jobRendering        = 0x00004000
		jobFaultBits        = jobPaused | jobError | jobOffline | jobPaperOut | jobUserIntervention | jobBlockedDevQ
	)
	expected := core.ExpectedPrintedPages(s)
	deadline := time.Now().Add(20 * time.Minute)
	lastProgress := time.Now() // queue mein bina progress atka
	// Tracker watcher se aaya hai: submit ke dauraan dekha
	// PRINTING/pages/PRINTED-bit saboot yahin se jaari rahega.
	maxPages := uint32(tracker.MaxPages)
	totalPages := uint32(tracker.TotalPages)
	// Cumulative ghadi (v1.3.6): pages-atka aur naram-fault
	// dono ghadiyan sirf pagesPrinted badhne par reset hoti
	// hain. Pehle saaf-PRINTING transition aur fault flicker
	// dono ghadi reset kar dete the, isliye Canon Error-bit
	// flicker wala atka job ("1 of 0 pages" PRINTING) kabhi
	// pakda hi nahi gaya aur Busy hamesha chipka raha.
	clock := core.NewSpoolProgressClock(tracker.MaxPages)
	faultSince := time.Time{}
	// sawAnyPrinting: PRINTING bit kabhi dikha kya (fault ke
	// saath bhi). Job gayab ho aur ye kabhi na dikha ho,
	// pagesPrinted bhi 0 ho, to print shuru hi nahi hua tha
	// (NotPrinted — Ready par khud dobara bhejo). PRINTING
	// dikha ho to sheet nikal chuki ho sakti hai, dobara
	// submit duplicate banega — woh uncertain hi rahega.
	sawAnyPrinting := tracker.SawAnyPrinting

	// failWithCancel apna job cancel karke fail deta hai. Cancel
	// na ho paye to uncertain (job baad mein chhap sakta hai);
	// pages chhap chuke hon to bhi uncertain (partial copies).
	failWithCancel := func(reason string) error {
		cancelled, found := cancelOwnSpoolJob(printer, myID, docName)
		if found && !cancelled {
			// Cancel fail (Canon error job par aam hai):
			// job reaper list mein jayega taaki heartbeat
			// scan use baad mein saaf kare, warna woh
			// hamesha queue/Busy chipka rahega (v1.3.7).
			w.queueReap(printer, myID, docName)
		}
		// Cancel pakka + PRINTING kabhi nahi + 0 page = print
		// shuru hi nahi hua (NotPrinted): agent printer Ready
		// hote hi dobara bhejega, order fail nahi hoga. Warna
		// uncertain hold. Pehle ye aam fail banta tha aur
		// submit ke baad offline jaane par dusra document
		// queue se cancel hokar gayab ho jata tha (2026-12-23
		// 13:59) — 90s wait sirf submit se pehle gate par tha.
		uncertain, notPrinted := core.CancelledSpoolJobOutcomeFor(cancelled, int(maxPages), sawAnyPrinting, tracker.LastSeen.Sub(tracker.FirstSeen))
		return &core.PrintError{
			Msg: reason, PagesPrinted: int(maxPages), PagesKnown: true,
			TotalPages: int(totalPages), Uncertain: uncertain, NotPrinted: notPrinted,
		}
	}

	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			// Revoked/disconnect: apna spool job cancel, turant wapas.
			return failWithCancel("printing was stopped")
		}
		queue, status, attrs, found := w.printerState(printer)
		if !found {
			return &core.PrintError{
				Msg:          "printer disappeared during printing — please check the printer connection",
				PagesPrinted: int(maxPages), PagesKnown: true, TotalPages: int(totalPages),
				Uncertain:  sawAnyPrinting || maxPages > 0,
				NotPrinted: !sawAnyPrinting && maxPages == 0,
			}
		}
		var cur *core.SpoolJob
		aheadProgressing := false
		if jobs, ok := jobInfos(printer, queue); ok {
			// Aage wala job (pehla document) asal mein chhap
			// raha hai to peeche khade apne job ke stuck/fault
			// timer nahi chalenge — queue aage badh rahi hai.
			aheadProgressing = core.QueueAheadProgressing(jobs, myID)
			for i := range jobs {
				if jobs[i].ID == myID && core.NormalizeSpoolDocument(jobs[i].Document) == core.NormalizeSpoolDocument(docName) {
					cp := jobs[i]
					cur = &cp
					break
				}
			}
		} else {
			// EnumJobs fail: haalat pata nahi, gayab mana nahi
			// jayega — agle poll par phir dekhenge.
			time.Sleep(time.Second)
			continue
		}
		if cur == nil {
			// Apna job queue se gaya. Done sirf printed saboot
			// par: PRINTED bit / pages kul tak, ya kaafi der
			// saaf/progressing PRINTING dekha aur bina fault
			// gayab (Canon pagesPrinted 0 par atka rehta hai
			// aur PRINTING+Error mein chhapta hai — dono
			// muddatein tracker mein hain).
			tracker.Observe(nil, time.Now())
			fault := printerFault(status, attrs)
			if core.VanishedJobPrintedEvidence(tracker.Evidence(expected, fault, time.Now())) {
				return nil
			}
			// Saboot poora hai, sirf is pal ka printer fault
			// (sheet ke baad ka offline/error flicker) rok
			// raha hai: fault saaf hone ka chhota intezaar
			// karo, usi pal uncertain mat bolo. Job wapas
			// dikh jaye to monitoring jaari; fault grace
			// bhar rahe to uncertain hi hoga.
			if fault != "" &&
				core.VanishedJobPrintedEvidence(tracker.Evidence(expected, "", time.Now())) {
				graceEnd := time.Now().Add(core.VanishedFaultGrace)
				reappeared := false
				for time.Now().Before(graceEnd) {
					if ctx.Err() != nil {
						return failWithCancel("printing was stopped")
					}
					select {
					case <-ctx.Done():
					case <-time.After(time.Second):
					}
					q2, st2, at2, found2 := w.printerState(printer)
					if !found2 {
						continue
					}
					if jobs2, ok2 := jobInfos(printer, q2); ok2 {
						for _, j := range jobs2 {
							if j.ID == myID &&
								core.NormalizeSpoolDocument(j.Document) == core.NormalizeSpoolDocument(docName) {
								reappeared = true
							}
						}
					}
					if reappeared {
						break
					}
					if printerFault(st2, at2) == "" {
						return nil // flicker saaf, saboot poora — chhap gaya
					}
				}
				if reappeared {
					continue
				}
			}
			msg := "the print job left the Windows print queue without proof that it printed"
			if fault != "" {
				msg += " (" + fault + ")"
			}
			// PRINTING kabhi dikha hi nahi aur ek bhi page
			// nahi chhapa: printer offline hone par driver
			// ne khada job hataya hai. Failed nahi — agent
			// Ready hote hi ye document khud dobara bhejega.
			return &core.PrintError{Msg: msg, PagesPrinted: int(maxPages), PagesKnown: true, TotalPages: int(totalPages), Uncertain: true, JobGone: fault == "", NotPrinted: core.VanishedNotPrinted(sawAnyPrinting, int(maxPages), tracker.LastSeen.Sub(tracker.FirstSeen))}
		}
		now := time.Now()
		tracker.Observe(cur, now)
		sawAnyPrinting = tracker.SawAnyPrinting
		pagesIncreased := cur.PagesPrinted > maxPages
		if pagesIncreased {
			maxPages = cur.PagesPrinted
		}
		if cur.TotalPages > 0 {
			totalPages = cur.TotalPages
		}
		if cur.Status&(jobPrinted|jobComplete) != 0 {
			return nil // printed saboot mil gaya
		}
		if cur.Status&jobDeleted != 0 {
			return &core.PrintError{
				Msg:          "the print job was cancelled in the Windows print queue",
				PagesPrinted: int(maxPages), PagesKnown: true, TotalPages: int(totalPages),
				// PRINTING dekha gaya ho to sheet nikal chuki
				// ho sakti hai (Canon pagesPrinted 0 par atka
				// rehta hai) — uncertain, aam fail nahi.
				Uncertain: maxPages > 0 || sawAnyPrinting,
			}
		}
		if cur.Status&jobPrinting != 0 {
			sawAnyPrinting = true
		}
		// Progressing mein naram fault (Error/UserIntervention/
		// BlockedDevQ) rukawat nahi: Canon print hote hue bhi
		// Error bit lagata hai, aur use atka maan kar agent
		// apna chhapta job cancel kar deta tha (dusra document
		// gayab, 2026-12-23). Sakht fault par hi rukega.
		progressing := core.SpoolJobProgressing(cur.Status)
		clock.Observe(cur.Status, int(cur.PagesPrinted), now)
		if pagesIncreased {
			lastProgress = now
			faultSince = time.Time{}
		} else if progressing {
			lastProgress = now
		}
		// In-queue printed-proof clear (v1.3.6 passport case):
		// sheet chhap gayi, pages saboot poora hai, par job
		// queue mein PRINTING atka hai aur printer hamesha
		// Busy hai. Apna job ID+naam verify karke cancel karo,
		// queue se gaya confirm karke done do. Cancel fail ho
		// tab bhi saboot pakka hai isliye done hi hoga aur job
		// reaper list mein jayega — dobara submit kabhi nahi,
		// duplicate guard jyon ka tyon. Saboot na ho to ye
		// raasta band hai, purana uncertain/owner-check chalega.
		// Paper-out proof-clear ko nahi rokega (v1.3.7):
		// aakhri sheet ke baad tray khali / Canon ka chipka
		// paper-out bit aam hai. Sirf paused/offline/jam
		// asal rukawat hain.
		proofFault := ""
		if cur.Status&(jobPaused|jobOffline) != 0 ||
			status&0x00000008 != 0 || // paper jam
			status&0x00000080 != 0 || status&0x00001000 != 0 ||
			status&0x00800000 != 0 || attrs&0x00000400 != 0 ||
			status&0x00000001 != 0 { // paused
			proofFault = "job fault"
		} else if cur.Status&jobPaperOut != 0 || status&0x00000010 != 0 {
			proofFault = "paper_out"
		}
		if core.InQueueProofClear(int(maxPages), expected,
			tracker.ProgressingPrintingFor(now), clock.PagesStaticFor(now),
			proofFault, cur.Status&jobPrinting != 0) {
			cancelled, found := cancelOwnSpoolJob(printer, myID, docName)
			gone := !found || (cancelled &&
				w.confirmJobGone(printer, myID, docName, 5*time.Second))
			if !gone {
				w.queueReap(printer, myID, docName)
			}
			w.logf("print proof complete (%d/%d pages) but job %d stuck PRINTING in queue on %q — cleared=%v (cancelled %v, found %v), reporting done without reprint",
				maxPages, expected, myID, printer, gone, cancelled, found)
			return nil
		}
		// PRINTING kisi bhi roop mein (saaf ya naram fault ke
		// saath) hadd bhar pages static: job asal mein atka
		// hai. Ghadi cumulative hai — flicker use reset nahi
		// kar sakta. Saboot wala case upar done ho chuka;
		// yahan saboot nahi hai isliye cancel karke uncertain/
		// owner-check, dobara submit khud kabhi nahi.
		if clock.NoProgressDue(cur.Status&jobPrinting != 0, expected, now) {
			return failWithCancel("the printer stopped making progress while printing — please check the printer display, paper tray and ink, fix it, then the order will print")
		}
		// Progressing + naram fault (Canon Error bit) hamesha
		// ke liye nahi: pagesPrinted bina badhe hadd
		// (core.SpoolSoftFaultLimit, page-count ke hisaab se)
		// paar ho jaye to job asal mein atka hai — cancel
		// karke wajah do, 20-minute deadline tak na latko.
		// Ghadi cumulative hai: beech ka saaf pal use reset
		// nahi karta, sirf pages badhna karta hai.
		softFault := cur.Status&(jobError|jobUserIntervention|jobBlockedDevQ) != 0
		if progressing && softFault && clock.SoftFaultDue(expected, now) {
			return failWithCancel("printer is showing an error — please check the printer display, paper tray and ink, fix it, then the order will print")
		}
		// Aage wala job chhap raha hai aur apna job uske
		// peeche khada hai: stuck timer reset rakho, queue
		// aage badh rahi hai, apni baari aayegi.
		if aheadProgressing && !progressing {
			lastProgress = time.Now()
		}
		// Fault wajah: pehle job-level, phir printer-level.
		reason := ""
		switch {
		case cur.Status&jobPaperOut != 0 || status&0x00000010 != 0:
			reason = "paper has finished — please add paper, then the order will print"
		case status&0x00000008 != 0:
			reason = "paper is jammed — please remove the stuck paper, then the order will print"
		case cur.Status&jobOffline != 0 || status&0x00000080 != 0 || status&0x00001000 != 0 || attrs&0x00000400 != 0:
			reason = "printer went offline — please switch it on and check its cable/Wi-Fi"
		case cur.Status&jobPaused != 0 || status&0x00000001 != 0:
			reason = "printer is paused in Windows — please resume it in Windows printer settings"
		case cur.Status&(jobError|jobUserIntervention|jobBlockedDevQ) != 0 || status&0x00000002 != 0:
			reason = "printer is showing an error — please check the printer display, paper tray and ink, fix it, then the order will print"
		}
		// Aage wala job chhap raha ho aur apne job par sakht
		// fault (paused/offline/paper-out) na ho to fault
		// timer bhi nahi chalega: printer-tail ki Error
		// haalat par peeche khada dusra document cancel nahi
		// hoga, woh pehle ke baad khud chhapega.
		aheadWait := aheadProgressing && !progressing &&
			cur.Status&(jobPaused|jobOffline|jobPaperOut) == 0
		if reason != "" && !progressing && !aheadWait {
			if faultSince.IsZero() {
				faultSince = time.Now()
			} else if core.SpoolFaultCancelDue(time.Since(faultSince)) {
				// Fault poori grace (30s) sustained raha: tab
				// apna job cancel karke wajah ke saath fail.
				// Pehle 6s tha — pehle document ke baad Canon
				// status flicker par dusra document queue se
				// cancel ho jata tha, print kabhi nahi hota tha.
				return failWithCancel(reason)
			}
		} else {
			// Progressing hai ya fault saaf hai: timer reset
			// lazmi hai. Pehle progressing ke dauraan purana
			// faultSince pada rehta tha, aur fault dobara
			// dikhte hi bina grace apna job cancel ho jata tha.
			faultSince = time.Time{}
		}
		// Job queue mein khada hai, na print ho raha, na fault
		// saaf hai (purane atke jobs ke peeche): 90s bina
		// progress = atka hua, wajah ke saath fail karo taaki
		// order dusre printer par ja sake, chup-chaap na atke.
		if !progressing && !aheadProgressing && time.Since(lastProgress) >= 90*time.Second {
			return failWithCancel("the print job is stuck in the Windows print queue — please open the print queue, cancel the stuck jobs, then the order will print")
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
	return failWithCancel("printing timed out — please check the printer")
}

// confirmJobGone cancel ke baad queue se job (ID+naam) gaya
// confirm karta hai, wait tak poll karke. EnumJobs fail ho to
// confirm nahi mana jayega — caller job reaper list mein
// dalega, done phir bhi saboot par hi hoga.
func (w *Windows) confirmJobGone(printer string, jobID uint32, docName string, wait time.Duration) bool {
	deadline := time.Now().Add(wait)
	for {
		queue, _, _, _ := w.printerState(printer)
		if jobs, ok := jobInfos(printer, queue); ok {
			found := false
			for _, j := range jobs {
				if j.ID == jobID &&
					core.NormalizeSpoolDocument(j.Document) == core.NormalizeSpoolDocument(docName) {
					found = true
					break
				}
			}
			if !found {
				return true
			}
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// printerFault printer-level status/attribute bits se owner wali
// wajah. attrs mein WORK_OFFLINE (0x400) disconnect printer ka
// asal ishara hai — Status aksar 0 rehta hai.
func printerFault(status, attrs uint32) string {
	switch {
	case status&0x00000010 != 0:
		return "paper has finished — please add paper"
	case status&0x00000008 != 0:
		return "paper is jammed — please remove the stuck paper"
	case status&0x00000080 != 0 || status&0x00001000 != 0 || status&0x00800000 != 0 || attrs&0x00000400 != 0:
		return "printer is offline — please switch it on and check its cable/Wi-Fi"
	case status&0x00000001 != 0:
		return "printer is paused in Windows — please resume it"
	case status&0x00000002 != 0:
		return "printer is showing an error — please check the printer display"
	}
	return ""
}

// ---- DPAPI token storage ----
type dataBlob struct {
	cbData uint32
	pbData *byte
}

func dpapi(data []byte, protect bool) ([]byte, error) {
	in := dataBlob{cbData: uint32(len(data))}
	if len(data) > 0 {
		in.pbData = &data[0]
	}
	var out dataBlob
	proc := procCryptUnprotect
	if protect {
		proc = procCryptProtect
	}
	r, _, err := proc.Call(
		uintptr(unsafe.Pointer(&in)), 0, 0, 0, 0, 0,
		uintptr(unsafe.Pointer(&out)))
	if r == 0 {
		return nil, fmt.Errorf("DPAPI: %v", err)
	}
	defer procLocalFree.Call(uintptr(unsafe.Pointer(out.pbData)))
	res := make([]byte, out.cbData)
	copy(res, unsafe.Slice(out.pbData, out.cbData))
	return res, nil
}

func (w *Windows) tokenPath() string { return filepath.Join(w.DataDir, "token.bin") }

func (w *Windows) SaveToken(token string) error {
	enc, err := dpapi([]byte(token), true)
	if err != nil {
		return err
	}
	// Atomic tmp+rename: bijli/crash beech write mein jaye to purana
	// token sahi rehta hai, aadha token kabhi asal naam par nahi.
	tmp := w.tokenPath() + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(enc); err != nil {
		f.Close()
		_ = os.Remove(tmp)
		return err
	}
	_ = f.Sync()
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, w.tokenPath()); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func (w *Windows) LoadToken() (string, error) {
	enc, err := os.ReadFile(w.tokenPath())
	if err != nil {
		return "", err
	}
	dec, err := dpapi(enc, false)
	return string(dec), err
}

func (w *Windows) DeleteToken() error {
	err := os.Remove(w.tokenPath())
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

func (w *Windows) RunUpdate(setupPath string) error {
	cmd := exec.Command(setupPath, "/silent", "/update")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	return cmd.Start()
}

// ---- Registry helpers (autostart / uninstall entry) ----
const hkcu = uintptr(0x80000001)

func RegSetString(subkey, name, value string) error {
	var h uintptr
	var disp uint32
	r, _, err := procRegCreateKeyEx.Call(hkcu,
		uintptr(unsafe.Pointer(utf16(subkey))), 0, 0, 0,
		0x0002|0x0004, 0, uintptr(unsafe.Pointer(&h)),
		uintptr(unsafe.Pointer(&disp))) // KEY_SET_VALUE|KEY_CREATE_SUB_KEY
	if r != 0 {
		return fmt.Errorf("registry open: %v", err)
	}
	defer procRegCloseKey.Call(h)
	v, _ := syscall.UTF16FromString(value)
	r, _, err = procRegSetValueEx.Call(h,
		uintptr(unsafe.Pointer(utf16(name))), 0, 1, // REG_SZ
		uintptr(unsafe.Pointer(&v[0])), uintptr(len(v)*2))
	if r != 0 {
		return fmt.Errorf("registry set: %v", err)
	}
	return nil
}

// RegGetString registry ki string value padhta hai (installer
// DisplayVersion downgrade check ke liye). Na mile to "".
func RegGetString(subkey, name string) string {
	procRegOpenKeyEx := advapi32.NewProc("RegOpenKeyExW")
	procRegQueryValueEx := advapi32.NewProc("RegQueryValueExW")
	var h uintptr
	r, _, _ := procRegOpenKeyEx.Call(hkcu,
		uintptr(unsafe.Pointer(utf16(subkey))), 0, 0x0001, // KEY_QUERY_VALUE
		uintptr(unsafe.Pointer(&h)))
	if r != 0 {
		return ""
	}
	defer procRegCloseKey.Call(h)
	var typ, size uint32
	r, _, _ = procRegQueryValueEx.Call(h,
		uintptr(unsafe.Pointer(utf16(name))), 0,
		uintptr(unsafe.Pointer(&typ)), 0, uintptr(unsafe.Pointer(&size)))
	if r != 0 || size == 0 || size > 8192 {
		return ""
	}
	buf := make([]uint16, size/2+1)
	r, _, _ = procRegQueryValueEx.Call(h,
		uintptr(unsafe.Pointer(utf16(name))), 0,
		uintptr(unsafe.Pointer(&typ)),
		uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)))
	if r != 0 {
		return ""
	}
	return syscall.UTF16ToString(buf)
}

func RegDeleteValue(subkey, name string) {
	var h uintptr
	var disp uint32
	r, _, _ := procRegCreateKeyEx.Call(hkcu,
		uintptr(unsafe.Pointer(utf16(subkey))), 0, 0, 0,
		0x0002, 0, uintptr(unsafe.Pointer(&h)), uintptr(unsafe.Pointer(&disp)))
	if r != 0 {
		return
	}
	defer procRegCloseKey.Call(h)
	procRegDeleteValue.Call(h, uintptr(unsafe.Pointer(utf16(name))))
}

const runKey = `Software\Microsoft\Windows\CurrentVersion\Run`

// EnsureAutostart Windows start par agent khud chalu ho.
func EnsureAutostart(exePath string) {
	_ = RegSetString(runKey, "EaseMyPrintsPrintAgent", `"`+exePath+`" /tray`)
}

func RemoveAutostart() { RegDeleteValue(runKey, "EaseMyPrintsPrintAgent") }

// SingleInstance: doosra agent pehle se chal raha ho to false.
func SingleInstance(name string) bool {
	_, _, err := procCreateMutex.Call(0, 1, uintptr(unsafe.Pointer(utf16(name))))
	return err != syscall.Errno(183) // ERROR_ALREADY_EXISTS
}
