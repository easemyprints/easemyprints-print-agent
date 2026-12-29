//go:build windows

// EaseMyPrints Print Agent Setup — ek click install, admin nahi chahiye,
// Python nahi chahiye. /silent = auto-update ke liye. /uninstall = hatana.
package main

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"easemyprints/printagent/internal/core"
	"easemyprints/printagent/internal/platform"
)

//go:embed payload/EaseMyPrintsPrintAgent.exe
var agentExe []byte

//go:embed payload/SumatraPDF.exe
var sumatraExe []byte

//go:embed payload/icon.ico
var iconIco []byte

//go:embed payload/LICENSE-SumatraPDF.txt
var sumatraLicense []byte

var (
	user32     = syscall.NewLazyDLL("user32.dll")
	ole32      = syscall.NewLazyDLL("ole32.dll")
	advapi32   = syscall.NewLazyDLL("advapi32.dll")
	kernel32   = syscall.NewLazyDLL("kernel32.dll")
	procMsgBox = user32.NewProc("MessageBoxW")
)

// errCancelled: user ne khud mana kiya — error popup nahi dikhana.
var errCancelled = errors.New("cancelled")

func u16(s string) *uint16 { p, _ := syscall.UTF16PtrFromString(s); return p }

func msgBox(text, title string, flags uintptr) uintptr {
	r, _, _ := procMsgBox.Call(0, uintptr(unsafe.Pointer(u16(text))),
		uintptr(unsafe.Pointer(u16(title))), flags)
	return r
}

func installDir() string {
	local := os.Getenv("LOCALAPPDATA")
	if local == "" {
		home, _ := os.UserHomeDir()
		local = filepath.Join(home, "AppData", "Local")
	}
	return filepath.Join(local, "EaseMyPrints", "PrintAgent")
}

// agentRunning: agent process abhi bhi zinda hai ya nahi.
// tasklist ka output check hota hai — exit code dono haalat mein 0
// aata hai, isliye sirf naam ki maujoodgi hi saboot hai.
// Doosra return "pakka pata chala" hai: tasklist fail/timeout ho
// (slow low-end PC, dusra session) toh haalat NAHI pata — pehle
// yehi galti "band hai" maan li jaati thi, purana process chalta
// rehta tha, naya exe SingleInstance par band ho jata tha aur
// dashboard par purana version atka rehta tha (2026-12-23).
func agentRunning() (running bool, known bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "tasklist", "/FI",
		"IMAGENAME eq EaseMyPrintsPrintAgent.exe", "/NH")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out, err := cmd.Output()
	if err != nil {
		return false, false
	}
	return strings.Contains(string(out), "EaseMyPrintsPrintAgent.exe"), true
}

// killAgent purane agent ko band karke VERIFY karta hai ke woh asal
// mein band hua. Pehle result check hi nahi hota tha: purana process
// band na ho (elevated/dusra session) toh naya exe SingleInstance
// par "already running" bol kar band ho jata tha aur purana process
// purana version heartbeat karta rehta tha — dashboard par naya
// install karne ke baad bhi "old version" message atka rehta tha
// (2026-12-23 Basit ka test). Ab band na ho — ya band hona pakka
// pata hi na chale — toh saaf error, chup install nahi. Sirf
// "pakka band hai" hi aage badhne deta hai.
func killAgent() bool {
	for attempt := 0; attempt < 4; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		cmd := exec.CommandContext(ctx, "taskkill", "/IM", "EaseMyPrintsPrintAgent.exe", "/F")
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		_ = cmd.Run()
		cancel()
		time.Sleep(600 * time.Millisecond)
		if running, known := agentRunning(); known && !running {
			return true
		}
	}
	running, known := agentRunning()
	return known && !running
}

// startAgentVerified naya agent chalu karke VERIFY karta hai ke
// process asal mein zinda raha. killAgent pehle hi purane ko
// pakka band kar chuka hai, isliye ab jo process dikhega woh naya
// hi hoga. Pehle Start() ke baad bina check "updated" bol diya
// jaata tha — naya exe turant band ho jaye (SingleInstance purana
// process, crash) toh bhi success message aata tha aur dashboard
// par purana version atka rehta tha. Ek dobara koshish, phir saaf
// error — jhootha success kabhi nahi.
func startAgentVerified(agentPath, dir string, silent bool) error {
	for attempt := 0; attempt < 2; attempt++ {
		var cmd *exec.Cmd
		if silent {
			cmd = exec.Command(agentPath, "/tray")
		} else {
			cmd = exec.Command(agentPath)
		}
		cmd.Dir = dir
		if err := cmd.Start(); err != nil {
			return err
		}
		// Process turant band hua ho toh pakdo; slow PC par
		// window der se khule tab bhi process tasklist mein
		// turant dikhta hai, isliye 2s kaafi hai.
		for waited := 0; waited < 4; waited++ {
			time.Sleep(500 * time.Millisecond)
			if running, known := agentRunning(); known && running {
				return nil
			}
		}
	}
	return fmt.Errorf("the new Print Agent could not start on this computer, so the update is NOT complete.\n\nPlease close the old agent from the system tray (near the clock, right-click the EaseMyPrints icon and choose Exit), then run this setup again")
}

// protectedNames agent ka apna data hai — installer inhe kabhi
// nahi chhuta. token.bin DPAPI-encrypted hai aur sirf usi Windows
// user ke liye khulta hai; config/journal bhi waisi hi rehti hain
// jaisi update se pehle thi. Galti se bhi koi code path in par
// likhne jaye to yahin ruk jayega.
var protectedNames = map[string]bool{
	"token.bin":    true,
	"config.json":  true,
	"journal.json": true,
	"agent.log":    true,
}

func writeFileRetry(path string, data []byte) error {
	if protectedNames[strings.ToLower(filepath.Base(path))] {
		return fmt.Errorf("refusing to overwrite %s", filepath.Base(path))
	}
	var lastErr error
	for i := 0; i < 10; i++ {
		if err := writeFileAtomic(path, data); err == nil {
			return nil
		} else {
			lastErr = err
		}
		time.Sleep(500 * time.Millisecond)
	}
	return lastErr
}

// writeFileAtomic pehle ".new" file poori likhta hai, phir rename
// karke jagah par rakhta hai — aadhi likhi file kabhi asal naam par
// nahi aati (bijli jaye ya write beech mein ruke, purani file sahi
// rehti hai). Target chal raha/locked ho to Windows overwrite nahi
// karne deta par rename karne deta hai, isliye purani file ".old"
// mein side karke nayi rakhi jati hai; kuch bhi fail ho to purani
// file wapas apni jagah.
func writeFileAtomic(path string, data []byte) error {
	tmp := path + ".new"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		_ = os.Remove(tmp)
		return err
	}
	_ = f.Sync()
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err == nil {
		_ = os.Remove(path + ".old")
		return nil
	}
	old := path + ".old"
	_ = os.Remove(old)
	if err := os.Rename(path, old); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Rename(old, path) // purani file wapas
		_ = os.Remove(tmp)
		return err
	}
	_ = os.Remove(old) // chal rahi ho to reh jayegi, agli install saaf karegi
	return nil
}

// protectedFile update se pehle ki haalat hai. data sirf memory mein
// rehta hai (token DPAPI-encrypted blob hai, khula token kabhi
// nahi) taaki install ke baad file gayab/badli mile to waisi ki
// waisi wapas rakhi ja sake.
type protectedFile struct {
	path    string
	existed bool
	data    []byte // nil = bahut badi/padhi nahi gayi, sirf maujoodgi check hogi
}

func snapshotProtected(dir string) []protectedFile {
	var out []protectedFile
	for _, name := range []string{"token.bin", "config.json", "journal.json"} {
		p := filepath.Join(dir, name)
		pf := protectedFile{path: p}
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			pf.existed = true
			if fi.Size() <= 4<<20 {
				if data, err := os.ReadFile(p); err == nil {
					pf.data = data
				}
			}
		}
		out = append(out, pf)
	}
	return out
}

// verifyProtected install ke baad pakka karta hai ke pehle se
// maujood token/config/journal ab bhi waisi hi hain. Gayab ya
// badli mili to memory wali copy se wapas rakhta hai; wapas bhi na
// rakhi ja sake to saaf error — agent pairing screen ke saath
// chup-chaap nahi khulta.
func verifyProtected(files []protectedFile) error {
	for _, pf := range files {
		if !pf.existed {
			continue
		}
		now, err := os.ReadFile(pf.path)
		if err == nil && (pf.data == nil || bytes.Equal(now, pf.data)) {
			continue
		}
		if pf.data == nil {
			return fmt.Errorf("%s could not be kept safe during the update. Please contact EaseMyPrints support before pairing again", filepath.Base(pf.path))
		}
		tmp := pf.path + ".restore"
		if werr := os.WriteFile(tmp, pf.data, 0o600); werr == nil {
			if rerr := os.Rename(tmp, pf.path); rerr != nil {
				_ = os.Remove(tmp)
				_ = os.WriteFile(pf.path, pf.data, 0o600)
			}
		} else {
			_ = os.WriteFile(pf.path, pf.data, 0o600)
		}
		now, err = os.ReadFile(pf.path)
		if err != nil || !bytes.Equal(now, pf.data) {
			return fmt.Errorf("%s could not be kept safe during the update. Please contact EaseMyPrints support before pairing again", filepath.Base(pf.path))
		}
	}
	return nil
}

// isElevated batata hai ke setup admin adhikaar se chal raha hai
// (Run as administrator / dusre admin account ke credentials).
func isElevated() bool {
	procOpenToken := advapi32.NewProc("OpenProcessToken")
	procGetInfo := advapi32.NewProc("GetTokenInformation")
	procClose := kernel32.NewProc("CloseHandle")
	procCurrent := kernel32.NewProc("GetCurrentProcess")
	self, _, _ := procCurrent.Call()
	var token uintptr
	r, _, _ := procOpenToken.Call(self, 0x0008, uintptr(unsafe.Pointer(&token))) // TOKEN_QUERY
	if r == 0 {
		return false
	}
	defer procClose.Call(token)
	var elevated uint32
	var returned uint32
	r, _, _ = procGetInfo.Call(token, 20, // TokenElevation
		uintptr(unsafe.Pointer(&elevated)), 4, uintptr(unsafe.Pointer(&returned)))
	return r != 0 && elevated != 0
}

// otherProfileHasToken dekhta hai ke kisi dusre Windows account ke
// profile mein pehle se connected agent hai. Sirf file ki maujoodgi
// dekhi jati hai, token kabhi padha nahi jata. Ye wohi haalat hai
// jisme setup dusre account se chalane par naya khali profile banta
// hai aur agent pairing screen kholta hai, jabke asal connection
// purane account mein pada rehta hai (DPAPI token dusre user ke
// liye khulta bhi nahi).
func otherProfileHasToken(dir string) bool {
	drive := os.Getenv("SystemDrive")
	if drive == "" {
		drive = "C:"
	}
	usersDir := filepath.Join(drive+`\`, "Users")
	entries, err := os.ReadDir(usersDir)
	if err != nil {
		return false
	}
	own := filepath.Join(dir, "token.bin")
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		switch strings.ToLower(e.Name()) {
		case "public", "default", "default user", "all users":
			continue
		}
		candidate := filepath.Join(usersDir, e.Name(), "AppData", "Local",
			"EaseMyPrints", "PrintAgent", "token.bin")
		if strings.EqualFold(candidate, own) {
			continue
		}
		if _, err := os.Stat(candidate); err == nil {
			return true
		}
	}
	return false
}

// restartAgent install fail hone par purane agent ko phir chalu
// karne ki koshish hai — update fail ho to computer bina agent ke
// chup-chaap band nahi rehna chahiye, order print hote rahein.
func restartAgent(dir string, silent bool) {
	agentPath := filepath.Join(dir, "EaseMyPrintsPrintAgent.exe")
	if _, err := os.Stat(agentPath); err != nil {
		return
	}
	var cmd *exec.Cmd
	if silent {
		cmd = exec.Command(agentPath, "/tray")
	} else {
		cmd = exec.Command(agentPath)
	}
	cmd.Dir = dir
	_ = cmd.Start()
}

func install(silent bool) error {
	killed := false
	err := installInternal(silent, &killed)
	if err != nil && killed && !errors.Is(err, errCancelled) {
		// Purana agent band ho chuka tha aur install fail hua:
		// use phir chalu karo taaki printing band na rahe.
		restartAgent(installDir(), silent)
	}
	return err
}

func installInternal(silent bool, killed *bool) error {
	dir := installDir()
	// Is account mein token nahi, par dusre Windows account mein
	// connected agent hai: setup galat account se chal raha hai
	// (aksar Run as administrator / dusre admin ke credentials).
	// Wahan install karne se asal connection purane profile mein
	// atka reh jayega aur agent pairing screen kholega — pehle
	// saaf batao, chup-chaap orphan mat banao. Downloads mein
	// "(1)" wala duplicate setup bhi yahin aata hai: naam se koi
	// farq nahi, install hamesha isi ek folder mein hota hai.
	if _, err := os.Stat(filepath.Join(dir, "token.bin")); err != nil && otherProfileHasToken(dir) {
		if isElevated() {
			return fmt.Errorf("Print Agent is already connected under a different Windows account on this computer.\n\nPlease run this setup normally — without \"Run as administrator\" — signed in to the same Windows account that was connected before, so the existing connection is kept")
		}
		if !silent {
			if msgBox("Print Agent is already connected under a different Windows account on this computer.\n\nInstalling now will set it up separately for this account and will need a new pairing code. The existing connection stays with the other account.\n\nContinue?",
				"EaseMyPrints Print Agent", 0x24) != 6 {
				return errCancelled
			}
		}
	}
	// Downgrade roko: isse naya version pehle se laga ho to purana
	// Setup use peeche nahi le jayega (purane bug wapas aa sakte
	// hain, pairing/print toot sakta hai). Check killAgent se
	// PEHLE hai — mana karne par chalta agent band nahi hota.
	if installed := platform.RegGetString(
		`Software\Microsoft\Windows\CurrentVersion\Uninstall\EaseMyPrintsPrintAgent`,
		"DisplayVersion"); installed != "" && core.VersionNewer(installed, core.Version) {
		if _, err := os.Stat(filepath.Join(dir, "EaseMyPrintsPrintAgent.exe")); err == nil {
			return fmt.Errorf("A newer version (v%s) of EaseMyPrints Print Agent is already installed on this computer.\n\nThis setup (v%s) will not replace it. Please use the latest setup from your owner dashboard.", installed, core.Version)
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, "jobs"), 0o700); err != nil {
		return err
	}
	if !killAgent() {
		return fmt.Errorf("The old Print Agent is still running and could not be closed, so the new version was NOT installed.\n\nPlease close the old agent from the system tray (near the clock, right-click the EaseMyPrints icon and choose Exit), then run this setup again.")
	}
	*killed = true
	// Agent rukne ke baad token/config/journal ki haalat note karo;
	// install ke baad verifyProtected pakka karega ke ye waisi hi
	// hain. Installer in files ko likhta hi nahi (protectedNames).
	protected := snapshotProtected(dir)
	hadToken := false
	for _, pf := range protected {
		if pf.existed && filepath.Base(pf.path) == "token.bin" {
			hadToken = true
		}
	}
	files := map[string][]byte{
		"EaseMyPrintsPrintAgent.exe": agentExe,
		"SumatraPDF.exe":             sumatraExe,
		"icon.ico":                   iconIco,
		"LICENSE-SumatraPDF.txt":     sumatraLicense,
	}
	for name, data := range files {
		// Pichli install ki bachi ".old"/".new" saaf karo (chal
		// rahi ho to fail hoga, koi baat nahi).
		_ = os.Remove(filepath.Join(dir, name+".old"))
		_ = os.Remove(filepath.Join(dir, name+".new"))
		if err := writeFileRetry(filepath.Join(dir, name), data); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	// Uninstaller = yehi Setup apne naam se
	if self, err := os.Executable(); err == nil {
		if data, err := os.ReadFile(self); err == nil {
			_ = writeFileRetry(filepath.Join(dir, "Uninstall.exe"), data)
		}
	}
	// Agent chalu karne se pehle pakka karo ke connection safe hai.
	if err := verifyProtected(protected); err != nil {
		return err
	}
	agentPath := filepath.Join(dir, "EaseMyPrintsPrintAgent.exe")
	platform.EnsureAutostart(agentPath)
	// Windows Settings > Apps mein entry
	uninstallKey := `Software\Microsoft\Windows\CurrentVersion\Uninstall\EaseMyPrintsPrintAgent`
	_ = platform.RegSetString(uninstallKey, "DisplayName", "EaseMyPrints Print Agent")
	_ = platform.RegSetString(uninstallKey, "DisplayVersion", core.Version)
	_ = platform.RegSetString(uninstallKey, "Publisher", "EaseMyPrints")
	_ = platform.RegSetString(uninstallKey, "InstallLocation", dir)
	_ = platform.RegSetString(uninstallKey, "DisplayIcon", filepath.Join(dir, "icon.ico"))
	_ = platform.RegSetString(uninstallKey, "UninstallString", `"`+filepath.Join(dir, "Uninstall.exe")+`" /uninstall`)
	_ = platform.RegSetString(uninstallKey, "QuietUninstallString", `"`+filepath.Join(dir, "Uninstall.exe")+`" /uninstall /silent`)
	// Shortcuts (Desktop + Start Menu) — fail ho to bhi install theek hai
	home, _ := os.UserHomeDir()
	appData := os.Getenv("APPDATA")
	createShortcut(filepath.Join(home, "Desktop", "EaseMyPrints Print Agent.lnk"), agentPath, dir, filepath.Join(dir, "icon.ico"))
	if appData != "" {
		startMenu := filepath.Join(appData, "Microsoft", "Windows", "Start Menu", "Programs")
		_ = os.MkdirAll(startMenu, 0o755)
		createShortcut(filepath.Join(startMenu, "EaseMyPrints Print Agent.lnk"), agentPath, dir, filepath.Join(dir, "icon.ico"))
	}
	// Agent chalu karo (pairing window khulegi agar paired nahi hai).
	// Silent (auto-update) par /tray: window achanak saamne nahi
	// khulegi; paired na ho to agent khud window dikhata hai.
	// Chalu hona verify hoga — tabhi neeche success message jayega.
	if err := startAgentVerified(agentPath, dir, silent); err != nil {
		return err
	}
	if !silent {
		if hadToken {
			msgBox("EaseMyPrints Print Agent updated.\n\nYour existing connection was kept — no pairing code is needed.\n\nIt will start automatically with Windows and keep printing in the background.",
				"EaseMyPrints Print Agent", 0x40)
		} else {
			msgBox("EaseMyPrints Print Agent installed.\n\nEnter the pairing code from your owner dashboard (Computers section) in the Print Agent window to connect this computer.\n\nIt will start automatically with Windows and keep printing in the background.",
				"EaseMyPrints Print Agent", 0x40)
		}
	}
	return nil
}

func uninstall(silent bool) error {
	if !silent {
		if msgBox("Remove EaseMyPrints Print Agent from this computer?\nThis computer will stop printing orders.", "EaseMyPrints Print Agent", 0x24) != 6 {
			return nil
		}
	}
	dir := installDir()
	killAgent()
	platform.RemoveAutostart()
	home, _ := os.UserHomeDir()
	appData := os.Getenv("APPDATA")
	_ = os.Remove(filepath.Join(home, "Desktop", "EaseMyPrints Print Agent.lnk"))
	if appData != "" {
		_ = os.Remove(filepath.Join(appData, "Microsoft", "Windows", "Start Menu", "Programs", "EaseMyPrints Print Agent.lnk"))
	}
	// Registry uninstall entry
	deleteRegKey(`Software\Microsoft\Windows\CurrentVersion\Uninstall\EaseMyPrintsPrintAgent`)
	// Files + data (token samet) mitao; khud ki file aakhir mein
	self, _ := os.Executable()
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		if strings.EqualFold(p, self) {
			continue
		}
		_ = os.RemoveAll(p)
	}
	// Apni file + folder background mein mitao
	cmd := exec.Command("cmd", "/C", fmt.Sprintf(`timeout /t 2 /nobreak >nul & del /f /q "%s" & rmdir "%s"`, self, dir))
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	_ = cmd.Start()
	if !silent {
		msgBox("EaseMyPrints Print Agent removed.", "EaseMyPrints Print Agent", 0x40)
	}
	return nil
}

func deleteRegKey(subkey string) {
	advapi32 := syscall.NewLazyDLL("advapi32.dll")
	proc := advapi32.NewProc("RegDeleteKeyW")
	proc.Call(uintptr(0x80000001), uintptr(unsafe.Pointer(u16(subkey))))
}

// ---- .lnk shortcut via IShellLink COM ----
type guid struct {
	d1 uint32
	d2 uint16
	d3 uint16
	d4 [8]byte
}

func createShortcut(linkPath, target, workDir, iconPath string) {
	procCoInit := ole32.NewProc("CoInitializeEx")
	procCoCreate := ole32.NewProc("CoCreateInstance")
	procCoInit.Call(0, 2) // COINIT_APARTMENTTHREADED
	clsid := guid{0x00021401, 0x0000, 0x0000, [8]byte{0xC0, 0, 0, 0, 0, 0, 0, 0x46}}
	iidShellLink := guid{0x000214F9, 0x0000, 0x0000, [8]byte{0xC0, 0, 0, 0, 0, 0, 0, 0x46}}
	iidPersistFile := guid{0x0000010B, 0x0000, 0x0000, [8]byte{0xC0, 0, 0, 0, 0, 0, 0, 0x46}}
	var link unsafe.Pointer
	r, _, _ := procCoCreate.Call(
		uintptr(unsafe.Pointer(&clsid)), 0, 1, // CLSCTX_INPROC_SERVER
		uintptr(unsafe.Pointer(&iidShellLink)), uintptr(unsafe.Pointer(&link)))
	if r != 0 || link == nil {
		return
	}
	vtable := *(*unsafe.Pointer)(link)
	call := func(idx int, args ...uintptr) uintptr {
		fn := *(*uintptr)(unsafe.Add(vtable, uintptr(idx)*unsafe.Sizeof(uintptr(0))))
		all := append([]uintptr{uintptr(link)}, args...)
		ret, _, _ := syscall.SyscallN(fn, all...)
		return ret
	}
	// IShellLinkW vtable: 0 QI,1 AddRef,2 Release,3 GetPath,4 GetIDList,
	// 5 SetIDList,6 GetDescription,7 SetDescription,8 GetWorkingDirectory,
	// 9 SetWorkingDirectory,10 GetArguments,11 SetArguments,12 GetHotkey,
	// 13 SetHotkey,14 GetShowCmd,15 SetShowCmd,16 GetIconLocation,
	// 17 SetIconLocation,18 SetRelativePath,19 Resolve,20 SetPath
	call(20, uintptr(unsafe.Pointer(u16(target))))
	call(9, uintptr(unsafe.Pointer(u16(workDir))))
	call(7, uintptr(unsafe.Pointer(u16("EaseMyPrints Print Agent"))))
	call(17, uintptr(unsafe.Pointer(u16(iconPath))), 0)
	var persist unsafe.Pointer
	if call(0, uintptr(unsafe.Pointer(&iidPersistFile)), uintptr(unsafe.Pointer(&persist))) == 0 && persist != nil {
		pvtable := *(*unsafe.Pointer)(persist)
		saveFn := *(*uintptr)(unsafe.Add(pvtable, 6*unsafe.Sizeof(uintptr(0)))) // IPersistFile::Save
		syscall.SyscallN(saveFn, uintptr(persist), uintptr(unsafe.Pointer(u16(linkPath))), 1)
		releaseFn := *(*uintptr)(unsafe.Add(pvtable, 2*unsafe.Sizeof(uintptr(0))))
		syscall.SyscallN(releaseFn, uintptr(persist))
	}
	call(2) // Release
}

func main() {
	silent := false
	doUninstall := false
	for _, a := range os.Args[1:] {
		switch strings.ToLower(a) {
		case "/silent", "/s", "--silent":
			silent = true
		case "/uninstall":
			doUninstall = true
		}
	}
	var err error
	if doUninstall {
		err = uninstall(silent)
	} else {
		err = install(silent)
	}
	if err != nil {
		if errors.Is(err, errCancelled) {
			return // user ne khud mana kiya, kuch install nahi hua
		}
		if !silent {
			msgBox("Something went wrong: "+err.Error()+"\n\nPlease try again, or contact EaseMyPrints support.", "EaseMyPrints Print Agent", 0x10)
		}
		os.Exit(1)
	}
}
