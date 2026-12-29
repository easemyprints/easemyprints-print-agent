//go:build windows

package main

import (
	"bytes"
	_ "embed"
	"fmt"
	"image"
	_ "image/png"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"easemyprints/printagent/internal/core"
	"easemyprints/printagent/internal/platform"
)

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	gdi32    = syscall.NewLazyDLL("gdi32.dll")
	shell32  = syscall.NewLazyDLL("shell32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")
	msimg32  = syscall.NewLazyDLL("msimg32.dll")

	procRegisterClassEx  = user32.NewProc("RegisterClassExW")
	procCreateWindowEx   = user32.NewProc("CreateWindowExW")
	procDefWindowProc    = user32.NewProc("DefWindowProcW")
	procGetMessage       = user32.NewProc("GetMessageW")
	procTranslateMessage = user32.NewProc("TranslateMessage")
	procDispatchMessage  = user32.NewProc("DispatchMessageW")
	procShowWindow       = user32.NewProc("ShowWindow")
	procSetWindowText    = user32.NewProc("SetWindowTextW")
	procGetWindowText    = user32.NewProc("GetWindowTextW")
	procSendMessage      = user32.NewProc("SendMessageW")
	procSetTimer         = user32.NewProc("SetTimer")
	procDestroyWindow    = user32.NewProc("DestroyWindow")
	procPostMessage      = user32.NewProc("PostMessageW")
	procPostQuitMessage  = user32.NewProc("PostQuitMessage")
	procLoadImage        = user32.NewProc("LoadImageW")
	procLoadCursor       = user32.NewProc("LoadCursorW")
	procCreatePopupMenu  = user32.NewProc("CreatePopupMenu")
	procAppendMenu       = user32.NewProc("AppendMenuW")
	procTrackPopupMenu   = user32.NewProc("TrackPopupMenu")
	procDestroyMenu      = user32.NewProc("DestroyMenu")
	procGetCursorPos     = user32.NewProc("GetCursorPos")
	procSetForeground    = user32.NewProc("SetForegroundWindow")
	procMessageBox       = user32.NewProc("MessageBoxW")
	procSetProcessDPI    = user32.NewProc("SetProcessDPIAware")
	procBeginPaint       = user32.NewProc("BeginPaint")
	procEndPaint         = user32.NewProc("EndPaint")
	procFillRect         = user32.NewProc("FillRect")
	procSetBkMode        = gdi32.NewProc("SetBkMode")
	procSetTextColor     = gdi32.NewProc("SetTextColor")
	procCreateFont       = gdi32.NewProc("CreateFontW")
	procCreateSolidBrush = gdi32.NewProc("CreateSolidBrush")
	procSelectObject     = gdi32.NewProc("SelectObject")
	procTextOut          = gdi32.NewProc("TextOutW")
	procShellNotifyIcon  = shell32.NewProc("Shell_NotifyIconW")
	procGetModuleHandle  = kernel32.NewProc("GetModuleHandleW")
	procEnableWindow     = user32.NewProc("EnableWindow")
	procInvalidateRect   = user32.NewProc("InvalidateRect")
	procSetFocus         = user32.NewProc("SetFocus")
	procIsWindowVisible  = user32.NewProc("IsWindowVisible")
	procGetSystemMetrics = user32.NewProc("GetSystemMetrics")
	procIsDialogMessage  = user32.NewProc("IsDialogMessageW")
	procCreatePen        = gdi32.NewProc("CreatePen")
	procGetStockObject   = gdi32.NewProc("GetStockObject")
	procRectangle        = gdi32.NewProc("Rectangle")
	procRoundRect        = gdi32.NewProc("RoundRect")
	procEllipse          = gdi32.NewProc("Ellipse")
	procSetBkColor       = gdi32.NewProc("SetBkColor")
	procCreateCompatDC   = gdi32.NewProc("CreateCompatibleDC")
	procCreateDIBSection = gdi32.NewProc("CreateDIBSection")
	procDrawText         = user32.NewProc("DrawTextW")
	procDrawFocusRect    = user32.NewProc("DrawFocusRect")
	procAlphaBlend       = msimg32.NewProc("AlphaBlend")
)

const (
	wmDestroy        = 0x0002
	wmPaint          = 0x000F
	wmClose          = 0x0010
	wmCtlColorStatic = 0x0138
	wmCtlColorEdit   = 0x0133
	wmDrawItem       = 0x002B
	dmSetDefID       = 0x0401 // Enter wala default button
	bsOwnerDraw      = 0x000B
	ssCenter         = 0x0001
	wmCommand        = 0x0111
	enSetFocus       = 0x0100 // EDIT focus mila (WM_COMMAND high word)
	enKillFocus      = 0x0200 // EDIT focus gaya
	emSetCueBanner   = 0x1501 // EDIT placeholder text
	wmTimer          = 0x0113
	wmApp            = 0x8000
	wmTray           = wmApp + 1
	wmRefresh        = wmApp + 2
	wmPairDone       = wmApp + 3
	wmTestDone       = wmApp + 4
	wmLButtonDbl     = 0x0203
	wmRButtonUp      = 0x0205

	wsOverlapped   = 0x00CF0000
	wsVisible      = 0x10000000
	wsChild        = 0x40000000
	wsBorder       = 0x00800000
	wsTabStop      = 0x00010000
	esUppercase    = 0x0008
	esCenter       = 0x0001
	esAutoHScroll  = 0x0080
	wsExClientEdge = 0x00000200 // EDIT ka dhansa hua (sunken) kinara — bina iske khali field safed par safed
	bsPushButton   = 0x0000
	ssLeft         = 0x0000
	swShow         = 5
	swHide         = 0
	cwUseDefault   = ^uintptr(0x7FFFFFFF) // -2147483648 as uintptr bits below
)

func u16(s string) *uint16  { p, _ := syscall.UTF16PtrFromString(s); return p }
func uptr(s string) uintptr { return uintptr(unsafe.Pointer(u16(s))) }

type wndClassEx struct {
	cbSize        uint32
	style         uint32
	lpfnWndProc   uintptr
	cbClsExtra    int32
	cbWndExtra    int32
	hInstance     uintptr
	hIcon         uintptr
	hCursor       uintptr
	hbrBackground uintptr
	lpszMenuName  *uint16
	lpszClassName *uint16
	hIconSm       uintptr
}

type msg struct {
	hwnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	ptX     int32
	ptY     int32
}

type rect struct{ left, top, right, bottom int32 }

type paintStruct struct {
	hdc         uintptr
	fErase      int32
	rcPaint     rect
	fRestore    int32
	fIncUpdate  int32
	rgbReserved [32]byte
}

type notifyIconData struct {
	cbSize           uint32
	hWnd             uintptr
	uID              uint32
	uFlags           uint32
	uCallbackMessage uint32
	hIcon            uintptr
	szTip            [128]uint16
	dwState          uint32
	dwStateMask      uint32
	szInfo           [256]uint16
	uTimeout         uint32
	szInfoTitle      [64]uint16
	dwInfoFlags      uint32
	guidItem         [16]byte
	hBalloonIcon     uintptr
}

const (
	idConnect    = 101
	idPause      = 102
	idTest       = 103
	idDisconnect = 104
	idCode       = 105
	idName       = 106
	idMenuOpen   = 201
	idMenuPause  = 202
	idMenuTest   = 203
	idMenuExit   = 204
)

var (
	agent      *core.Agent
	hwndMain   uintptr
	hIcon      uintptr
	exiting    bool
	controls   = map[string]uintptr{}
	fontNormal uintptr
	fontBold   uintptr
	fontTitle  uintptr
	brushWhite uintptr
	brushTeal  uintptr // ek baar banta hai — har paint par naya brush GDI leak tha
	// Pairing code field ki pehchan: mota border + halka peela
	// background, taaki box saaf dikhe aur Computer name se alag
	// lage. Sab ek baar bante hain, paint mein sirf select hote
	// hain — koi repaint loop/animation nahi (low-end halka).
	penTeal     uintptr // #03A6A6, 3px — aam haalat
	penOrange   uintptr // #F27F1B, 3px — focus par
	brushCodeBg uintptr // halka peela (#FCD864 ka tint)
	brushNull   uintptr // stock NULL_BRUSH — border ke andar bhara nahi jata
	// Premium design ke cached GDI object — sab ek baar bante
	// hain, paint mein sirf select hote hain (leak/loop nahi).
	headerBrushes  []uintptr // teal gradient ki pattiyaan
	brushCard      uintptr   // status card ka halka teal tint
	penCard        uintptr   // card kinara
	brushGreen     uintptr
	brushYellow    uintptr // #FCD864 accent rekha
	brushOrangeBtn uintptr // Connect (deep orange #F2600C)
	brushOrangeDk  uintptr // Connect daba hua
	brushGrayBtn   uintptr // Connect disabled
	penTealThin    uintptr
	penOrangeThin  uintptr
	penWhite       uintptr
	fontSmall      uintptr
	footerCtrl     uintptr
	logoDC         uintptr // locked logo ka mark, ek baar decode
	logoOK         bool

	// Sirf UI thread chhuta hai:
	lastRefreshSig string
	connecting     bool
	testRunning    bool
	codeFocused    bool
	pairedUI       bool // paint ko pata ho border dikhana hai ya nahi
	connectedUI    bool
	pausedUI       bool
	prevPairedUI   bool // SetFocus sirf paired->unpaired transition par

	// Background goroutine -> UI thread result (MessageBox/SetWindowText
	// background thread se kabhi nahi — wahi modal deadlock /
	// "Not Responding" ki ek wajah thi).
	resultMu    sync.Mutex
	pairErr     error
	testErr     error
	testPrinter string // test print kis printer par gaya (success message)
)

func makeFont(height int32, bold bool) uintptr {
	weight := int32(400)
	if bold {
		weight = 700
	}
	r, _, _ := procCreateFont.Call(
		uintptr(height), 0, 0, 0, uintptr(weight), 0, 0, 0,
		1, 0, 0, 5, 0, uptr("Segoe UI"))
	return r
}

func createControl(class, text string, style uintptr, x, y, w, h int32, id uintptr) uintptr {
	return createControlEx(0, class, text, style, x, y, w, h, id)
}

// createControlEx: EDIT fields ko WS_EX_CLIENTEDGE milta hai —
// bina iske khali field safed par safed dikhta hi nahi tha.
// STATIC/BUTTON par exStyle 0 hi rehta hai.
func createControlEx(exStyle uintptr, class, text string, style uintptr, x, y, w, h int32, id uintptr) uintptr {
	r, _, _ := procCreateWindowEx.Call(exStyle, uptr(class), uptr(text),
		wsChild|wsVisible|style, uintptr(x), uintptr(y), uintptr(w), uintptr(h),
		hwndMain, id, 0, 0)
	if fontNormal != 0 {
		procSendMessage.Call(r, 0x0030, fontNormal, 1) // WM_SETFONT
	}
	return r
}

// focusCodeIfUnpaired cursor pairing code mein rakhta hai — SIRF
// transition par bulaya jata hai (window khulna, disconnect ke
// baad pairing screen, error popup band hona). Timer/refresh par
// kabhi nahi, warna Computer name type karte waqt focus chhinega.
func focusCodeIfUnpaired() {
	if pairedUI || controls["code"] == 0 {
		return
	}
	if v, _, _ := procIsWindowVisible.Call(hwndMain); v == 0 {
		return // tray mein chhupa ho to dusri app ka focus mat chheeno
	}
	procSetFocus.Call(controls["code"])
}

func setText(h uintptr, s string) {
	if h != 0 {
		procSetWindowText.Call(h, uptr(s))
	}
}

func getText(h uintptr) string {
	buf := make([]uint16, 256)
	procGetWindowText.Call(h, uintptr(unsafe.Pointer(&buf[0])), 256)
	return syscall.UTF16ToString(buf)
}

func show(h uintptr, visible bool) {
	if visible {
		procShowWindow.Call(h, swShow)
	} else {
		procShowWindow.Call(h, swHide)
	}
}

// Pairing code EDIT (24,330,392x42) ke chaaron taraf mota border.
// Pen 3px rect ki rekha par centered hota hai, isliye rect field
// se ~3px bahar rakha hai — border aur field ke beech halki safed
// saans rehti hai, box ekdum saaf padta hai.
var codeBorderRect = rect{21, 327, 419, 375}

// invalidateCodeBorder sirf border wali patti dobara paint karata
// hai (focus badalne / pair-unpair par). Poori window repaint nahi.
func invalidateCodeBorder() {
	r := rect{18, 324, 422, 378} // pen ki poori chaudaai samet
	procInvalidateRect.Call(hwndMain, uintptr(unsafe.Pointer(&r)), 1)
}

// refreshUI har second timer se aata hai, par asal kaam (ShowWindow,
// SetWindowText, tray Shell_NotifyIcon — teeno sync Win32/Explorer
// call) sirf tab hota hai jab kuch badla ho. Pehle ye har second
// bina shart chalta tha: repaint ki baadh + Explorer slow ho to UI
// thread wahi atka rehta tha.
func refreshUI() {
	st := agent.Snapshot()
	paired := st.Paired
	var statusText string
	if !paired {
		statusText = "Not connected yet.\nOpen the owner dashboard → Computers,\ngenerate a pairing code and enter it here."
		if st.LastError != "" {
			statusText += "\n\n" + st.LastError
		}
	} else {
		conn := "Connected"
		if !st.Connected {
			conn = "Reconnecting…"
		}
		if st.Paused {
			conn += " · Paused"
		}
		var b strings.Builder
		fmt.Fprintf(&b, "%s\n%s · %s\n", st.ShopName, conn, st.ComputerName)
		if st.CurrentOrder != "" {
			fmt.Fprintf(&b, "Printing order %s…\n", st.CurrentOrder)
		}
		if len(st.Printers) == 0 {
			b.WriteString("\nNo printer found on this computer.")
		} else {
			b.WriteString("\nPrinters:\n")
			for _, p := range st.Printers {
				fmt.Fprintf(&b, "● %s — %s\n", p.Name, printerLabel(p))
			}
		}
		if st.LastError != "" {
			fmt.Fprintf(&b, "\n%s", st.LastError)
		}
		statusText = b.String()
	}
	sig := fmt.Sprintf("%v|%v|%v|%s", paired, st.Connected, st.Paused, statusText)
	if sig == lastRefreshSig {
		return // kuch nahi badla — UI thread ko bilkul mat chhedo
	}
	lastRefreshSig = sig
	wasPaired := prevPairedUI
	prevPairedUI = paired
	pairedUI = paired
	connectedUI = st.Connected
	pausedUI = st.Paused
	invalidateCodeBorder() // border sirf unpaired par dikhta hai
	// Status card (parent paint) + uske upar ka text, dono dobara
	// banein — sirf badlav par, warna purana text ghost banta.
	card := rect{22, 102, 418, 294}
	procInvalidateRect.Call(hwndMain, uintptr(unsafe.Pointer(&card)), 1)
	procInvalidateRect.Call(controls["status"], 0, 1)
	// Enter wala default button haalat ke hisaab se.
	defID := uintptr(idTest)
	if !paired {
		defID = idConnect
	}
	procSendMessage.Call(hwndMain, dmSetDefID, defID, 0)
	if wasPaired && !paired {
		focusCodeIfUnpaired() // disconnect/revoke ke baad pairing screen
	}
	show(controls["pairLabel"], !paired)
	show(controls["code"], !paired)
	show(controls["nameLabel"], !paired)
	show(controls["name"], !paired)
	show(controls["connect"], !paired)
	show(controls["pause"], paired)
	show(controls["test"], paired)
	show(controls["disconnect"], paired)
	setText(controls["status"], statusText)
	if st.Paused {
		setText(controls["pause"], "Resume printing")
	} else {
		setText(controls["pause"], "Pause printing")
	}
	updateTrayTip(st)
}

func printerLabel(p core.Printer) string {
	var label string
	switch p.Status {
	case "ready":
		label = "Ready"
		if p.Paused {
			label = "Ready (paused in Windows)"
		}
	case "busy":
		label = "Busy"
	case "offline":
		label = "Offline"
	case "paper_out":
		label = "Paper finished"
	case "paper_jam":
		label = "Paper jam"
	case "error":
		label = "Error"
	default:
		label = p.Status
	}
	// Queue mein error/atka job ho to label Error hi hoga, Ready
	// kabhi nahi (ghost driver pehchana jaye; Classify status
	// Error deta hai, ye hifazati doosri parat hai).
	if p.QueueError && p.Status == "ready" {
		label = "Error"
	}
	// Queue alag se dikhe — aam queued jobs par status Ready/
	// Offline hi rehta hai, Busy sirf asal printing par.
	if p.QueueCount > 0 {
		label += fmt.Sprintf(" · %d in queue", p.QueueCount)
	}
	// Fault wale printer ka port bhi dikhao taaki owner ghost
	// driver ko asal printer se alag pehchan sake.
	if p.Status != "ready" && p.Port != "" {
		label += " · port " + p.Port
	}
	return label
}

func updateTrayTip(st core.Status) {
	tip := "EaseMyPrints Print Agent"
	if st.Paired {
		if st.Connected {
			tip += " — Connected"
		} else {
			tip += " — Reconnecting"
		}
		if st.Paused {
			tip += " (Paused)"
		}
	}
	var nid notifyIconData
	nid.cbSize = uint32(unsafe.Sizeof(nid))
	nid.hWnd = hwndMain
	nid.uID = 1
	nid.uFlags = 0x00000004 // NIF_TIP
	copy(nid.szTip[:], syscall.StringToUTF16(tip))
	procShellNotifyIcon.Call(1, uintptr(unsafe.Pointer(&nid))) // NIM_MODIFY
}

func addTray() {
	var nid notifyIconData
	nid.cbSize = uint32(unsafe.Sizeof(nid))
	nid.hWnd = hwndMain
	nid.uID = 1
	nid.uFlags = 0x00000001 | 0x00000002 | 0x00000004 // MESSAGE|ICON|TIP
	nid.uCallbackMessage = wmTray
	nid.hIcon = hIcon
	copy(nid.szTip[:], syscall.StringToUTF16("EaseMyPrints Print Agent"))
	procShellNotifyIcon.Call(0, uintptr(unsafe.Pointer(&nid))) // NIM_ADD
}

func removeTray() {
	var nid notifyIconData
	nid.cbSize = uint32(unsafe.Sizeof(nid))
	nid.hWnd = hwndMain
	nid.uID = 1
	procShellNotifyIcon.Call(2, uintptr(unsafe.Pointer(&nid))) // NIM_DELETE
}

func trayMenu() {
	menu, _, _ := procCreatePopupMenu.Call()
	procAppendMenu.Call(menu, 0, idMenuOpen, uptr("Open Print Agent"))
	pauseLabel := "Pause printing"
	if agent.Snapshot().Paused {
		pauseLabel = "Resume printing"
	}
	procAppendMenu.Call(menu, 0, idMenuPause, uptr(pauseLabel))
	testLabel := "Test print"
	if testRunning {
		testLabel = "Test print (sending…)"
	}
	procAppendMenu.Call(menu, 0, idMenuTest, uptr(testLabel))
	procAppendMenu.Call(menu, 0x00000800, 0, 0) // separator
	procAppendMenu.Call(menu, 0, idMenuExit, uptr("Exit"))
	var pt struct{ x, y int32 }
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	procSetForeground.Call(hwndMain)
	procTrackPopupMenu.Call(menu, 0x0002, uintptr(pt.x), uintptr(pt.y), 0, hwndMain, 0)
	procDestroyMenu.Call(menu)
}

func messageBox(text, title string, flags uintptr) uintptr {
	r, _, _ := procMessageBox.Call(hwndMain, uptr(text), uptr(title), flags)
	return r
}

// doConnect UI thread se chalta hai; asal pairing background mein,
// result PostMessage se wapas UI thread par. Button disabled rehta
// hai taaki double-click se kai pairing/spooler call ek saath na
// chalein (purane version mein har click ek nayi goroutine thi).
func doConnect() {
	if connecting {
		return
	}
	connecting = true
	code := getText(controls["code"])
	name := strings.TrimSpace(getText(controls["name"]))
	setText(controls["connect"], "Connecting…")
	procEnableWindow.Call(controls["connect"], 0)
	go func() {
		err := agent.Pair(code, name)
		resultMu.Lock()
		pairErr = err
		resultMu.Unlock()
		procPostMessage.Call(hwndMain, wmPairDone, 0, 0)
	}()
}

// doTestPrint har click ka turant jawab deta hai: button
// "Sending…" + disabled (owner-draw mein disabled haalat bhi
// dikhti hai), kaam khatm par success/fail dono ka saaf message.
// v1.1.2 mein success par khamoshi thi aur busy printer par job
// atke queue ke peeche jaakar 20 minute tak koi jawab nahi aata
// tha — click par "kuch nahi hota" wahi tha.
func doTestPrint() {
	if testRunning {
		messageBox("A test print is already being sent — please wait a moment.", "EaseMyPrints Print Agent", 0x40)
		return
	}
	testRunning = true
	setText(controls["test"], "Sending…")
	procEnableWindow.Call(controls["test"], 0)
	procInvalidateRect.Call(controls["test"], 0, 1)
	go func() {
		printer, err := agent.TestPrint()
		resultMu.Lock()
		testPrinter = printer
		testErr = err
		resultMu.Unlock()
		procPostMessage.Call(hwndMain, wmTestDone, 0, 0)
	}()
}

// Locked logo (Basit ka lock kiya hua, payload wala hi file).
// Header mein sirf upar wala printer mark dikhta hai, neeche ka
// chhota text nahi — isliye crop karke ek baar decode hota hai.
//
//go:embed logo.png
var logoPNG []byte

const logoMarkSize = 144 // logo.png mein mark ka crop (56,34)-(200,178)

type bitmapInfoHeader struct {
	biSize          uint32
	biWidth         int32
	biHeight        int32
	biPlanes        uint16
	biBitCount      uint16
	biCompression   uint32
	biSizeImage     uint32
	biXPelsPerMeter int32
	biYPelsPerMeter int32
	biClrUsed       uint32
	biClrImportant  uint32
}

// loadLogo ek baar chalta hai; fail ho to header bina logo ke
// banta hai (agent kabhi is wajah se rukta nahi).
func loadLogo() {
	img, _, err := image.Decode(bytes.NewReader(logoPNG))
	if err != nil {
		return
	}
	dc, _, _ := procCreateCompatDC.Call(0)
	if dc == 0 {
		return
	}
	hdr := bitmapInfoHeader{
		biSize: 40, biWidth: logoMarkSize, biHeight: -logoMarkSize,
		biPlanes: 1, biBitCount: 32,
	}
	var bits unsafe.Pointer
	bmp, _, _ := procCreateDIBSection.Call(dc,
		uintptr(unsafe.Pointer(&hdr)), 0,
		uintptr(unsafe.Pointer(&bits)), 0, 0)
	if bmp == 0 || bits == nil {
		return
	}
	px := unsafe.Slice((*byte)(bits), logoMarkSize*logoMarkSize*4)
	for y := 0; y < logoMarkSize; y++ {
		for x := 0; x < logoMarkSize; x++ {
			r, g, b, a := img.At(56+x, 34+y).RGBA() // 16-bit premultiplied
			i := (y*logoMarkSize + x) * 4
			px[i] = byte(b >> 8)
			px[i+1] = byte(g >> 8)
			px[i+2] = byte(r >> 8)
			px[i+3] = byte(a >> 8)
		}
	}
	procSelectObject.Call(dc, bmp)
	logoDC = dc
	logoOK = true
}

type drawItemStruct struct {
	ctlType    uint32
	ctlID      uint32
	itemID     uint32
	itemAction uint32
	itemState  uint32
	hwndItem   uintptr
	hDC        uintptr
	rcItem     rect
	itemData   uintptr
}

// drawButton premium owner-draw button: gol kinare, palette rang.
// Sirf button repaint par chalta hai — halka, koi loop nahi.
func drawButton(lParam unsafe.Pointer) {
	di := (*drawItemStruct)(lParam)
	const (
		odsSelected = 0x0001
		odsDisabled = 0x0002
		odsFocus    = 0x0010
	)
	r := di.rcItem
	var fill, pen, textColor uintptr
	font := fontBold
	switch di.ctlID {
	case idConnect: // deep orange, safed text — sabse ubhra
		fill, pen, textColor = brushOrangeBtn, penOrangeThin, 0x00FFFFFF
		if di.itemState&odsSelected != 0 {
			fill = brushOrangeDk
		}
		if di.itemState&odsDisabled != 0 {
			fill, textColor = brushGrayBtn, 0x00F0F0F0
		}
	case idDisconnect: // safed, orange kinara/text
		fill, pen, textColor = brushWhite, penOrangeThin, 0x000C60F2 // #F2600C BGR
		if di.itemState&odsSelected != 0 {
			fill = brushCodeBg
		}
		if di.itemState&odsDisabled != 0 {
			fill, textColor = brushCard, 0x009A9A9A
		}
	default: // Pause/Test: safed, teal kinara/text
		fill, pen, textColor = brushWhite, penTealThin, 0x006B6B02
		if di.itemState&odsSelected != 0 {
			fill = brushCard
		}
		if di.itemState&odsDisabled != 0 {
			// Disabled haalat DIKHNI chahiye (maslan test print
			// "Sending…" ke dauraan) — pehle button bilkul waisa
			// hi dikhta tha, click bekaar laga karta tha.
			fill, textColor = brushCard, 0x009A9A9A
		}
	}
	procSelectObject.Call(di.hDC, pen)
	procSelectObject.Call(di.hDC, fill)
	procRoundRect.Call(di.hDC, uintptr(r.left), uintptr(r.top),
		uintptr(r.right), uintptr(r.bottom), 12, 12)
	procSetBkMode.Call(di.hDC, 1)
	procSetTextColor.Call(di.hDC, textColor)
	procSelectObject.Call(di.hDC, font)
	text := getText(di.hwndItem)
	procDrawText.Call(di.hDC, uptr(text), uintptr(len([]rune(text))),
		uintptr(unsafe.Pointer(&r)), 0x0001|0x0004|0x0020) // CENTER|VCENTER|SINGLELINE
	if di.itemState&odsFocus != 0 {
		fr := rect{r.left + 4, r.top + 4, r.right - 4, r.bottom - 4}
		procDrawFocusRect.Call(di.hDC, uintptr(unsafe.Pointer(&fr)))
	}
}

func wndProc(hwnd uintptr, message uint32, wParam uintptr, lParam unsafe.Pointer) uintptr {
	lParamU := uintptr(lParam)
	switch message {
	case wmPaint:
		var ps paintStruct
		hdc, _, _ := procBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
		// Premium header: cached brushes se teal gradient (static
		// drawing, sirf asal paint par — koi loop/animation nahi).
		for i, br := range headerBrushes {
			r := rect{int32(i * 16), 0, int32(i*16 + 16), 86}
			procFillRect.Call(hdc, uintptr(unsafe.Pointer(&r)), br)
		}
		// Palette accent rekha: peeli + deep orange.
		rY := rect{0, 86, 440, 89}
		procFillRect.Call(hdc, uintptr(unsafe.Pointer(&rY)), brushYellow)
		rO := rect{0, 89, 440, 92}
		procFillRect.Call(hdc, uintptr(unsafe.Pointer(&rO)), brushOrangeBtn)
		titleX := uintptr(24)
		if logoOK {
			// Locked logo ka printer mark safed gol tile par —
			// teal header par bhi ekdum saaf dikhta hai.
			procSelectObject.Call(hdc, penWhite)
			procSelectObject.Call(hdc, brushWhite)
			procRoundRect.Call(hdc, 20, 12, 84, 76, 14, 14)
			procAlphaBlend.Call(hdc, 24, 16, 56, 56,
				logoDC, 0, 0, logoMarkSize, logoMarkSize, 0x01FF0000)
			titleX = 98
		}
		procSetBkMode.Call(hdc, 1) // transparent
		procSetTextColor.Call(hdc, 0x00FFFFFF)
		procSelectObject.Call(hdc, fontTitle)
		title := "EaseMyPrints"
		procTextOut.Call(hdc, titleX, 16, uptr(title), uintptr(len(title)))
		procSelectObject.Call(hdc, fontNormal)
		procSetTextColor.Call(hdc, 0x00F2F2D9) // halka teal-safed, saaf contrast
		sub := "Print Agent  ·  v" + core.Version
		procTextOut.Call(hdc, titleX, 52, uptr(sub), uintptr(len(sub)))
		// Status card: halka teal tint, gol kinare, baayein haalat
		// ki patti (hara=connected, orange=paused/reconnecting,
		// teal=pairing baaki). Text iske upar STATIC se aata hai.
		procSelectObject.Call(hdc, penCard)
		procSelectObject.Call(hdc, brushCard)
		procRoundRect.Call(hdc, 24, 104, 416, 292, 14, 14)
		accent := brushTeal
		if pairedUI {
			if connectedUI && !pausedUI {
				accent = brushGreen
			} else {
				accent = brushOrangeBtn
			}
		}
		rA := rect{24, 118, 29, 278}
		procFillRect.Call(hdc, uintptr(unsafe.Pointer(&rA)), accent)
		if pairedUI {
			// Connected haalat ka hara/orange gola card ke upar-daayein.
			dot := brushGreen
			if !connectedUI || pausedUI {
				dot = brushOrangeBtn
			}
			procSelectObject.Call(hdc, penWhite)
			procSelectObject.Call(hdc, dot)
			procEllipse.Call(hdc, 384, 116, 400, 132)
		}
		if !pairedUI {
			// Pairing code ka mota border: teal, focus par orange.
			// Static drawing hai — sirf asal paint par banta hai.
			pen := penTeal
			if codeFocused {
				pen = penOrange
			}
			procSelectObject.Call(hdc, pen)
			procSelectObject.Call(hdc, brushNull)
			procRectangle.Call(hdc,
				uintptr(codeBorderRect.left), uintptr(codeBorderRect.top),
				uintptr(codeBorderRect.right), uintptr(codeBorderRect.bottom))
		}
		procEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
		return 0
	case wmCtlColorStatic:
		procSetBkMode.Call(wParam, 1) // transparent — peeche ka card/page dikhe
		switch lParamU {
		case controls["status"]:
			procSetTextColor.Call(wParam, 0x002E2E2E)
			return brushNull // card parent paint se banta hai
		case controls["pairLabel"]:
			procSetTextColor.Call(wParam, 0x006B6B02) // gehra teal
		case footerCtrl:
			procSetTextColor.Call(wParam, 0x00757575) // halka gray
		default:
			procSetTextColor.Call(wParam, 0x00404040)
		}
		return brushWhite
	case wmDrawItem:
		drawButton(lParam)
		return 1
	case wmCtlColorEdit:
		if lParamU == controls["code"] {
			// Halka peela background — safed page par field ki
			// jagah turant dikhti hai, naam wala field safed rehta hai.
			procSetBkColor.Call(wParam, 0x00D8F6FF) // #FFF6D8 BGR
			procSetTextColor.Call(wParam, 0x00222222)
			return brushCodeBg
		}
		return brushWhite
	case wmRefresh:
		refreshUI()
		return 0
	case wmPairDone:
		connecting = false
		procEnableWindow.Call(controls["connect"], 1)
		setText(controls["connect"], "Connect")
		resultMu.Lock()
		err := pairErr
		resultMu.Unlock()
		lastRefreshSig = "" // haalat badli hai, refresh pakka ho
		refreshUI()
		if err != nil {
			messageBox(err.Error(), "EaseMyPrints Print Agent", 0x10)
			focusCodeIfUnpaired() // error popup band — cursor wapas code mein
		} else {
			messageBox("Connected to "+agent.Snapshot().ShopName+".\nThis computer will now print approved orders automatically.", "EaseMyPrints Print Agent", 0x40)
		}
		return 0
	case wmTestDone:
		testRunning = false
		setText(controls["test"], "Test print")
		procEnableWindow.Call(controls["test"], 1)
		procInvalidateRect.Call(controls["test"], 0, 1)
		resultMu.Lock()
		err := testErr
		printer := testPrinter
		resultMu.Unlock()
		if err != nil {
			// Core ka error poora saaf message hai (wajah + kya
			// karna hai) — jyon ka tyon dikhao.
			messageBox(err.Error(), "EaseMyPrints Print Agent", 0x10)
		} else {
			messageBox("Test print sent to "+printer+".\nThe test page should come out in a few seconds. If it does not, check that the printer is on and has paper.", "EaseMyPrints Print Agent", 0x40)
		}
		return 0
	case wmTimer:
		refreshUI()
		return 0
	case wmTray:
		switch uint32(lParamU) {
		case wmLButtonDbl:
			procShowWindow.Call(hwndMain, swShow)
			procSetForeground.Call(hwndMain)
			focusCodeIfUnpaired()
		case wmRButtonUp:
			trayMenu()
		}
		return 0
	case wmCommand:
		// Pairing field ka focus: border teal <-> orange. Sirf
		// border patti repaint hoti hai, koi loop nahi.
		if wParam&0xFFFF == idCode {
			switch wParam >> 16 {
			case enSetFocus:
				codeFocused = true
				invalidateCodeBorder()
				return 0
			case enKillFocus:
				codeFocused = false
				invalidateCodeBorder()
				return 0
			}
		}
		switch wParam & 0xFFFF {
		case idConnect:
			if !pairedUI { // Enter/default-button paired haalat mein kabhi pair na kare
				doConnect()
			}
		case idPause, idMenuPause:
			// Disk write UI thread par nahi.
			target := !agent.Snapshot().Paused
			go func() {
				agent.SetPaused(target)
				procPostMessage.Call(hwndMain, wmRefresh, 0, 0)
			}()
		case idTest, idMenuTest:
			doTestPrint()
		case idDisconnect:
			if messageBox("Disconnect this computer from the business?\nYou can pair again with a new code.", "EaseMyPrints Print Agent", 0x24) == 6 { // IDYES
				go func() { // token file/DPAPI UI thread par nahi
					agent.Disconnect()
					procPostMessage.Call(hwndMain, wmRefresh, 0, 0)
				}()
			}
		case idMenuOpen:
			procShowWindow.Call(hwndMain, swShow)
			procSetForeground.Call(hwndMain)
			focusCodeIfUnpaired()
		case idMenuExit:
			exiting = true
			procDestroyWindow.Call(hwndMain)
		}
		return 0
	case wmClose:
		// Band karne par tray mein chala jata hai, print band nahi hota.
		procShowWindow.Call(hwnd, swHide)
		return 0
	case wmDestroy:
		removeTray()
		procPostQuitMessage.Call(0)
		return 0
	}
	r, _, _ := procDefWindowProc.Call(hwnd, uintptr(message), wParam, lParamU)
	return r
}

func main() {
	// SABSE PEHLE: UI goroutine ko ek hi OS thread par bandho.
	// Bina iske Go scheduler main goroutine ko dusre thread par
	// bhej sakta hai, GetMessageW us window ke message nahi uthata
	// jise dusre thread ne banaya tha — window "Not Responding".
	runtime.LockOSThread()
	// Low-end/purane laptop ke liye: agent ka kaam halka hai,
	// 2 core se zyada thread-churn ki zaroorat nahi.
	if runtime.NumCPU() > 2 {
		runtime.GOMAXPROCS(2)
	}
	procSetProcessDPI.Call()
	if !platform.SingleInstance("EaseMyPrintsPrintAgent") {
		procMessageBox.Call(0, uptr("EaseMyPrints Print Agent is already running.\nCheck the icon near the clock (system tray)."), uptr("EaseMyPrints Print Agent"), 0x40)
		return
	}
	plat, err := platform.New()
	if err != nil {
		procMessageBox.Call(0, uptr("Could not start: "+err.Error()), uptr("EaseMyPrints Print Agent"), 0x10)
		return
	}
	exe, _ := os.Executable()

	// Log file bina hadd na badhe (purani disk bharna = system slow).
	logPath := filepath.Join(plat.DataDir, "agent.log")
	if fi, err := os.Stat(logPath); err == nil && fi.Size() > 2<<20 {
		_ = os.Truncate(logPath, 0)
	}
	logFile, _ := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	logger := log.New(logFile, "", log.LstdFlags)
	plat.Log = logger // platform ke DEVMODE/reaper faisle bhi isi log mein
	store, err := core.OpenStore(plat.DataDir)
	if err != nil {
		logger.Fatalf("store: %v", err)
	}
	agent = core.NewAgent(store, plat, logger)
	defer agent.Stop()

	// Icon: installer ke saath aayi icon.ico
	iconPath := filepath.Join(plat.ExeDir, "icon.ico")
	h, _, _ := procLoadImage.Call(0, uptr(iconPath), 1, 32, 32, 0x00000010) // IMAGE_ICON, LR_LOADFROMFILE
	hIcon = h

	hInst, _, _ := procGetModuleHandle.Call(0)
	cursor, _, _ := procLoadCursor.Call(0, 32512) // IDC_ARROW
	brushWhite, _, _ = procCreateSolidBrush.Call(0x00FFFFFF)
	brushTeal, _, _ = procCreateSolidBrush.Call(0x00A6A603) // #03A6A6 BGR, ek baar
	penTeal, _, _ = procCreatePen.Call(0, 3, 0x00A6A603)    // PS_SOLID 3px teal
	penOrange, _, _ = procCreatePen.Call(0, 3, 0x001B7FF2)  // #F27F1B BGR
	brushCodeBg, _, _ = procCreateSolidBrush.Call(0x00D8F6FF)
	brushNull, _, _ = procGetStockObject.Call(5) // NULL_BRUSH
	// Premium palette ke cached brush/pen (ek baar, leak nahi).
	brushYellow, _, _ = procCreateSolidBrush.Call(0x0064D8FC)    // #FCD864 BGR
	brushCard, _, _ = procCreateSolidBrush.Call(0x00F7F7E8)      // halka teal tint
	brushGreen, _, _ = procCreateSolidBrush.Call(0x005AAE2E)     // connected hara
	brushOrangeBtn, _, _ = procCreateSolidBrush.Call(0x000C60F2) // #F2600C BGR
	brushOrangeDk, _, _ = procCreateSolidBrush.Call(0x00084EC4)  // daba hua gehra
	brushGrayBtn, _, _ = procCreateSolidBrush.Call(0x00B8B8B8)
	penCard, _, _ = procCreatePen.Call(0, 1, 0x00E3E3C4)
	penTealThin, _, _ = procCreatePen.Call(0, 2, 0x00A6A603)
	penOrangeThin, _, _ = procCreatePen.Call(0, 2, 0x000C60F2)
	penWhite, _, _ = procCreatePen.Call(0, 1, 0x00FFFFFF)
	// Header gradient: teal #03A6A6 se gehre teal tak, 28 patti.
	for i := 0; i < 28; i++ {
		r := 3 + (2-3)*i/27
		g := 166 + (94-166)*i/27
		b := 166 + (110-166)*i/27
		br, _, _ := procCreateSolidBrush.Call(uintptr(b<<16 | g<<8 | r))
		headerBrushes = append(headerBrushes, br)
	}
	loadLogo()
	fontNormal = makeFont(-15, false)
	fontBold = makeFont(-15, true)
	fontTitle = makeFont(-26, true)
	fontSmall = makeFont(-13, false)

	className := "EaseMyPrintsPrintAgentWnd"
	wc := wndClassEx{
		cbSize:        uint32(unsafe.Sizeof(wndClassEx{})),
		lpfnWndProc:   syscall.NewCallback(wndProc),
		hInstance:     hInst,
		hIcon:         hIcon,
		hCursor:       cursor,
		hbrBackground: brushWhite,
		lpszClassName: u16(className),
		hIconSm:       hIcon,
	}
	procRegisterClassEx.Call(uintptr(unsafe.Pointer(&wc)))

	const style = wsOverlapped &^ 0x00010000 &^ 0x00040000 // no maximize, no resize
	// Window ka bahari size client area (440x568) + title bar/frame
	// se banta hai. Pehle kul 560 tha, client ~527 bachta tha aur
	// bottom wala text kat jata tha. Metrics DPI ke hisaab se
	// badalte hain (125%/150% par caption bada), isliye hisaab
	// system se poochh kar — content kabhi nahi katega, aur kul
	// unchaai ~600px 1366x768 screen par bhi aaram se aati hai.
	captionH, _, _ := procGetSystemMetrics.Call(4) // SM_CYCAPTION
	frameX, _, _ := procGetSystemMetrics.Call(7)   // SM_CXFIXEDFRAME
	frameY, _, _ := procGetSystemMetrics.Call(8)   // SM_CYFIXEDFRAME
	if captionH == 0 {
		captionH, frameX, frameY = 30, 3, 3
	}
	winW := 440 + 2*int(frameX)
	winH := 568 + int(captionH) + 2*int(frameY)
	hwnd, _, _ := procCreateWindowEx.Call(0, uptr(className),
		uptr("EaseMyPrints Print Agent"), style,
		uintptr(0x80000000), uintptr(0x80000000),
		uintptr(winW), uintptr(winH), 0, 0, hInst, 0)
	hwndMain = hwnd

	controls["status"] = createControl("STATIC", "", ssLeft, 42, 112, 330, 172, 0)
	controls["pairLabel"] = createControl("STATIC", "Pairing code (from dashboard → Computers):", ssLeft, 24, 300, 392, 22, 0)
	procSendMessage.Call(controls["pairLabel"], 0x0030, fontBold, 1) // naam wale label se zyada ubhra
	controls["code"] = createControlEx(wsExClientEdge, "EDIT", "", wsTabStop|esUppercase|esCenter|esAutoHScroll, 24, 330, 392, 42, idCode)
	procSendMessage.Call(controls["code"], 0x0030, fontTitle, 1)
	// Placeholder: khali field mein halka XXXX-XXXX dikhta hai
	// (focus par bhi, type shuru karte hi gayab) — yahi jagah hai.
	procSendMessage.Call(controls["code"], emSetCueBanner, 1, uptr("XXXX-XXXX"))
	controls["nameLabel"] = createControl("STATIC", "Computer name:", ssLeft, 24, 384, 392, 22, 0)
	host, _ := os.Hostname()
	controls["name"] = createControlEx(wsExClientEdge, "EDIT", host, wsTabStop|esAutoHScroll, 24, 408, 392, 32, idName)
	controls["connect"] = createControl("BUTTON", "Connect", bsOwnerDraw|wsTabStop, 24, 452, 392, 44, idConnect)
	controls["pause"] = createControl("BUTTON", "Pause printing", bsOwnerDraw|wsTabStop, 24, 306, 190, 44, idPause)
	controls["test"] = createControl("BUTTON", "Test print", bsOwnerDraw|wsTabStop, 226, 306, 190, 44, idTest)
	controls["disconnect"] = createControl("BUTTON", "Disconnect this computer", bsOwnerDraw|wsTabStop, 24, 362, 392, 40, idDisconnect)
	// Bottom text: beech mein, chhota gray, poori jagah (506+44=550,
	// client 568 — neeche 18px saans, kabhi nahi katega).
	footerCtrl = createControl("STATIC", "Closing this window keeps printing in the background (tray icon near the clock).", ssCenter, 24, 506, 392, 44, 0)
	procSendMessage.Call(footerCtrl, 0x0030, fontSmall, 1)

	addTray()
	// Low-end: timer 2s, aur refresh sirf badlav par asal kaam karta hai.
	procSetTimer.Call(hwndMain, 1, 2000, 0)
	refreshUI()

	startHidden := false
	for _, a := range os.Args[1:] {
		if a == "/tray" {
			startHidden = true
		}
	}
	if !startHidden || !agent.Snapshot().Paired {
		procShowWindow.Call(hwndMain, swShow)
		focusCodeIfUnpaired() // window khulte hi cursor pairing code mein
	}
	// Window dikhne ke BAAD background kaam shuru: registry autostart
	// aur agent loop window khulne ko kabhi na rokein.
	go platform.EnsureAutostart(exe)
	go agent.Run()

	var m msg
	for {
		r, _, _ := procGetMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			break
		}
		// Tab se field badalna + Enter se Connect/Test (default
		// button). Halka hai, sirf key message par chalta hai.
		if d, _, _ := procIsDialogMessage.Call(hwndMain, uintptr(unsafe.Pointer(&m))); d != 0 {
			continue
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
	}
}
