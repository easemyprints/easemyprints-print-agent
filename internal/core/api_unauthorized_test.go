package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// 2026-12-23 pairing-lost bug: sirf 401 + code:"revoked" token
// mitaye. Baaki har 401 (doosra code, bina code, non-JSON body —
// deploy window/proxy) par agent paired rahe, token bache, retry ho.

// authModeServer har action par mode ke hisaab se jawab deta hai.
type authModeServer struct {
	mu   sync.Mutex
	mode string // ok | revoked | other-code | no-code | non-json
	srv  *httptest.Server
}

func newAuthModeServer(t *testing.T) *authModeServer {
	t.Helper()
	m := &authModeServer{mode: "ok"}
	m.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		m.mu.Lock()
		mode := m.mode
		m.mu.Unlock()
		enc := json.NewEncoder(w)
		switch mode {
		case "revoked":
			w.WriteHeader(http.StatusUnauthorized)
			_ = enc.Encode(map[string]any{"ok": false, "error": "This computer is not connected", "code": "revoked"})
		case "other-code":
			w.WriteHeader(http.StatusUnauthorized)
			_ = enc.Encode(map[string]any{"ok": false, "error": "Unauthorized", "code": "deploying"})
		case "no-code":
			w.WriteHeader(http.StatusUnauthorized)
			_ = enc.Encode(map[string]any{"ok": false, "error": "Unauthorized"})
		case "non-json":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte("<html>proxy error</html>"))
		default: // ok
			switch b["action"] {
			case ActionStatus:
				_ = enc.Encode(map[string]any{"ok": true, "computerId": "comp-1",
					"computerName": "Counter PC", "shopName": "Mock Shop",
					"apiVersion": 1, "heartbeatSeconds": 2, "pollSeconds": 2})
			case ActionNextJob:
				_ = enc.Encode(map[string]any{"ok": true, "job": nil, "waiting": 0, "retryAfterSeconds": 2})
			default: // heartbeat wagera
				_ = enc.Encode(map[string]any{"ok": true, "serverTime": "2026-12-23T00:00:00Z",
					"heartbeatSeconds": 2, "pollSeconds": 2, "jobsWaiting": 0})
			}
		}
	}))
	t.Cleanup(m.srv.Close)
	return m
}

func (m *authModeServer) set(mode string) {
	m.mu.Lock()
	m.mode = mode
	m.mu.Unlock()
}

func TestOnlyRevokedCode401IsErrRevoked(t *testing.T) {
	m := newAuthModeServer(t)
	api := NewAPI(m.srv.URL)
	for _, tc := range []struct {
		mode        string
		wantRevoked bool
	}{
		{"revoked", true},
		{"other-code", false},
		{"no-code", false},
		{"non-json", false},
	} {
		m.set(tc.mode)
		_, err := api.Status("tok-1")
		if err == nil {
			t.Fatalf("%s: error aana chahiye tha", tc.mode)
		}
		if got := errors.Is(err, ErrRevoked); got != tc.wantRevoked {
			t.Fatalf("%s: ErrRevoked=%v, want %v (err=%v)", tc.mode, got, tc.wantRevoked, err)
		}
		if !tc.wantRevoked && !IsUnauthorized(err) {
			t.Fatalf("%s: IsUnauthorized hona chahiye (err=%v)", tc.mode, err)
		}
	}
	// 200 par koi error nahi (regression).
	m.set("ok")
	if _, err := api.Status("tok-1"); err != nil {
		t.Fatalf("ok mode: %v", err)
	}
}

func TestTransient401KeepsPairingAndTokenRevokedDeletes(t *testing.T) {
	m := newAuthModeServer(t)
	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := store.Config()
	cfg.ShopName = "Mock Shop"
	cfg.ComputerName = "Counter PC"
	cfg.ComputerID = "comp-1"
	store.SaveConfig(cfg)
	plat := &fakePlatform{token: "tok-1"}
	agent := NewAgent(store, plat, log.New(io.Discard, "", 0))
	agent.API.Base = m.srv.URL // test seam: config server_base pin hai
	if !agent.Snapshot().Paired {
		t.Fatal("saved token se paired hona chahiye")
	}

	// Har arzi 401 par: heartbeat + poll + status-check teeno ke
	// baad bhi paired, token wahi, wajah status mein.
	for _, mode := range []string{"other-code", "no-code", "non-json"} {
		m.set(mode)
		agent.heartbeat()
		agent.refreshStatus()
		if _, err := agent.cycle(); !IsUnauthorized(err) || errors.Is(err, ErrRevoked) {
			t.Fatalf("%s: cycle err=%v, unauthorized (not revoked) hona chahiye", mode, err)
		}
		st := agent.Snapshot()
		if !st.Paired || plat.token != "tok-1" || agent.getToken() != "tok-1" {
			t.Fatalf("%s: pairing/token bacha rehna chahiye (paired=%v)", mode, st.Paired)
		}
		if st.Connected || !strings.Contains(st.LastError, "still paired") {
			t.Fatalf("%s: status reconnecting + still-paired wajah chahiye, got connected=%v lastError=%q",
				mode, st.Connected, st.LastError)
		}
	}

	// Server theek hote hi khud reconnect, wajah saaf, bina re-pair.
	m.set("ok")
	agent.heartbeat()
	if st := agent.Snapshot(); !st.Paired || !st.Connected || st.LastError != "" || plat.token != "tok-1" {
		t.Fatalf("recovery: %+v token-kept=%v", st, plat.token == "tok-1")
	}

	// Asli revoke (401 + code:"revoked"): tabhi token mitta hai.
	m.set("revoked")
	agent.heartbeat()
	st := agent.Snapshot()
	if st.Paired || plat.token != "" || agent.getToken() != "" {
		t.Fatalf("revoked par token mitna chahiye (paired=%v)", st.Paired)
	}
	if !strings.Contains(st.LastError, "removed from the dashboard") {
		t.Fatalf("revoked wajah status mein chahiye, got %q", st.LastError)
	}
}

// loadErrPlatform LoadToken par di gayi galti deta hai; token andar
// maujood rehta hai taaki DeleteToken na chalne ki jaanch ho sake.
type loadErrPlatform struct {
	fakePlatform
	loadErr error
}

func (p *loadErrPlatform) LoadToken() (string, error) { return "", p.loadErr }

func TestTokenLoadFailureSurfacedInStatusNotSilent(t *testing.T) {
	newStore := func(t *testing.T, paired bool) *Store {
		t.Helper()
		store, err := OpenStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if paired {
			cfg := store.Config()
			cfg.ShopName = "Mock Shop"
			cfg.ComputerName = "Counter PC"
			cfg.ComputerID = "comp-1"
			store.SaveConfig(cfg)
		}
		return store
	}

	// DPAPI jaisi load galti: wajah status mein, token file ko
	// haath nahi (andar ka token waisa ka waisa).
	plat := &loadErrPlatform{loadErr: errors.New("DPAPI: access denied")}
	plat.token = "tok-1"
	agent := NewAgent(newStore(t, true), plat, log.New(io.Discard, "", 0))
	st := agent.Snapshot()
	if st.Paired || !strings.Contains(st.LastError, "could not be read") {
		t.Fatalf("load fail par wajah chahiye, got paired=%v lastError=%q", st.Paired, st.LastError)
	}
	if plat.token != "tok-1" {
		t.Fatal("load fail par token delete nahi hona chahiye")
	}

	// Purani pairing config mein hai par token file gayab: wajah ke
	// saath pairing screen (Basit wala haal chup-chaap nahi).
	plat = &loadErrPlatform{loadErr: fmt.Errorf("open token: %w", fs.ErrNotExist)}
	agent = NewAgent(newStore(t, true), plat, log.New(io.Discard, "", 0))
	if st = agent.Snapshot(); st.Paired || !strings.Contains(st.LastError, "not found") {
		t.Fatalf("token gayab + purani config: wajah chahiye, got %+v", st)
	}

	// Fresh install (na config pairing, na token): koi error nahi.
	plat = &loadErrPlatform{loadErr: fmt.Errorf("open token: %w", fs.ErrNotExist)}
	agent = NewAgent(newStore(t, false), plat, log.New(io.Discard, "", 0))
	if st = agent.Snapshot(); st.Paired || st.LastError != "" {
		t.Fatalf("fresh install par error nahi hona chahiye, got %+v", st)
	}
}
