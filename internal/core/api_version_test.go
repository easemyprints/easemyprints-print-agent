package core

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Har authenticated action agentVersion le jaata hai (2026-12-23:
// naya install karne ke baad bhi dashboard par "older version"
// atka raha — version sirf heartbeat se jaata tha). Server har
// action par version store karta hai, isliye naya agent pehli
// poll par hi dashboard ka banner hata deta hai.
func TestEveryActionCarriesAgentVersion(t *testing.T) {
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		bodies = append(bodies, b)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"job":null,"waiting":0,"retryAfterSeconds":2,"docsDone":[],"orderStatus":"ready","downloadUrl":"https://x/y","expiresInSeconds":600}`))
	}))
	defer srv.Close()
	api := NewAPI(srv.URL)

	if _, err := api.NextJob("tok", []Printer{}); err != nil {
		t.Fatalf("NextJob: %v", err)
	}
	if _, err := api.Status("tok"); err != nil {
		t.Fatalf("Status: %v", err)
	}
	if _, err := api.Heartbeat("tok", []Printer{}, "Windows", false, nil); err != nil {
		t.Fatalf("Heartbeat: %v", err)
	}
	if _, err := api.JobProgress("tok", "o1", "c1", 0); err != nil {
		t.Fatalf("JobProgress: %v", err)
	}
	if _, err := api.JobDone("tok", "o1", "c1", "Printer"); err != nil {
		t.Fatalf("JobDone: %v", err)
	}
	if err := api.JobFailed("tok", "o1", "c1", "reason", nil, 0, true); err != nil {
		t.Fatalf("JobFailed: %v", err)
	}
	if err := api.ReleaseJob("tok", "o1", "c1"); err != nil {
		t.Fatalf("ReleaseJob: %v", err)
	}
	if _, err := api.RefreshDownloadURL("tok", "o1", "c1", 0); err != nil {
		t.Fatalf("RefreshDownloadURL: %v", err)
	}

	if len(bodies) != 8 {
		t.Fatalf("expected 8 requests, got %d", len(bodies))
	}
	for _, b := range bodies {
		if b["agentVersion"] != Version {
			t.Errorf("action %v: agentVersion = %v, want %v", b["action"], b["agentVersion"], Version)
		}
	}
}
