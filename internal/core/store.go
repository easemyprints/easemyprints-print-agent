package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Config agent ki local setting (token yahan NAHI — wo DPAPI mein hai).
type Config struct {
	ServerBase       string `json:"server_base"`
	ShopName         string `json:"shop_name"`
	ComputerName     string `json:"computer_name"`
	ComputerID       string `json:"computer_id"`
	Paused           bool   `json:"paused"`
	HeartbeatSeconds int    `json:"heartbeat_seconds"`
	PollSeconds      int    `json:"poll_seconds"`
}

// JobRecord journal entry — duplicate print rokne ki guarantee.
// Ek record ek order ka; DocsDone woh documents hain jo is computer
// par chhap chuke hain (server ko progress gaya ho ya na gaya ho —
// dobara kabhi nahi chhapenge). CurrentDoc woh document hai jo
// abhi chhap raha hai (print se pehle likha jata hai; crash ho to
// restart par uncertain). States: claimed -> printing -> done |
// waiting (fail/release) | uncertain | closed (owner ne band kiya)
type JobRecord struct {
	JobID      string   `json:"job_id"` // = orderId
	OrderID    string   `json:"order_id"`
	OrderToken string   `json:"order_token"`
	ClaimID    string   `json:"claim_id"`
	State      string   `json:"state"`
	Printer    string   `json:"printer"`
	File       string   `json:"file"`
	Files      []string `json:"files"`
	DocsDone   []int    `json:"docs_done"`
	// DocHashes chhap chuke document ki asal pehchan hai
	// (index -> file ka SHA-256). Sirf index par bharosa
	// khatarnak hai: claim retry par documents ka order/index
	// badal jaye to chhapa document dobara chhapta hai aur
	// dusra skip ho jata hai (duplicate + gayab, 2026-12-23).
	// Resume par har document ka hash isse milakar hi skip
	// hota hai — chhapa document kabhi dobara nahi.
	DocHashes map[int]string `json:"doc_hashes,omitempty"`
	// Submissions har document kitni baar spooler ko bheja gaya
	// (claim/reclaim/restart ke paar). Hadd paar ho toh woh
	// document khud dobara kabhi submit nahi hoga — owner-check
	// (Basit 2026-12-25: 5 sheets ke badle continuous print).
	Submissions  map[int]int `json:"submissions,omitempty"`
	CurrentDoc   int         `json:"current_doc"`   // -1 = koi nahi
	UncertainDoc int         `json:"uncertain_doc"` // -1 = koi nahi
	UncertainAt  string      `json:"uncertain_at"`
	// UncertainHash uncertain document ki pehchan (index badal
	// jaye tab bhi owner-check hold usi document par lage).
	UncertainHash string `json:"uncertain_hash,omitempty"`
	UpdatedAt     string `json:"updated_at"`
}

// Store config + journal ko disk par rakhta hai (atomic write).
type Store struct {
	Dir string
	// ConfigLoadError: config/journal file thi par padhi nahi gayi
	// (kharab JSON). Aisi haalat mein Paused surakshit true rehta
	// hai aur wajah UI LastError mein dikhti hai — kharab config
	// par agent chup-chaap order claim nahi karega.
	ConfigLoadError string
	mu              sync.Mutex
	// Disk write mu ke bahar (writeMu se serialized): slow disk par
	// Config()/Snapshot padhne wale — UI samet — atke nahi.
	writeMu sync.Mutex
	cfg     Config
	jobs    map[string]*JobRecord
	// printerFaults ghost-driver fault yaad hai (lower-case
	// printer naam -> aakhri fault kab). Disk par isliye: agent
	// restart / naya version install hote hi yaad mit jati thi,
	// queue saaf ghost Ready-clean + Windows default bankar
	// pehla order phir apne upar le leta tha (2026-12-23 do-doc
	// order: ek print nikla, dusra ghost par ja kar Error/cancel,
	// queue khali). Yaad restart ke paar zinda rahegi.
	printerFaults map[string]time.Time
}

func OpenStore(dir string) (*Store, error) {
	if err := os.MkdirAll(filepath.Join(dir, "jobs"), 0o700); err != nil {
		return nil, err
	}
	s := &Store{Dir: dir, jobs: map[string]*JobRecord{},
		printerFaults: map[string]time.Time{}}
	s.cfg = Config{ServerBase: ServerBase, HeartbeatSeconds: 2, PollSeconds: 2}
	if data, err := os.ReadFile(filepath.Join(dir, "config.json")); err == nil {
		var cfg Config
		if jerr := json.Unmarshal(data, &cfg); jerr != nil {
			// Kharab config: aadhi-padhhi setting par bharosa nahi.
			// Paused surakshit true, wajah LastError mein jayegi.
			s.cfg.Paused = true
			s.ConfigLoadError = "Saved settings on this computer could not be read, so printing is paused for safety. Check the Print Agent settings, then press Resume printing."
		} else {
			s.cfg = cfg
			// server_base PIN hai: config file mein kuch bhi likha
			// ho, agent sirf asal dashboard se baat karega. Koi
			// config badal kar token/order kisi aur server ko
			// nahi bhej sakta.
			s.cfg.ServerBase = ServerBase
			if s.cfg.HeartbeatSeconds <= 0 {
				s.cfg.HeartbeatSeconds = 2
			}
			if s.cfg.PollSeconds <= 0 {
				s.cfg.PollSeconds = 2
			}
		}
	} else if !os.IsNotExist(err) {
		s.cfg.Paused = true
		s.ConfigLoadError = "Saved settings on this computer could not be read, so printing is paused for safety. Check the Print Agent settings, then press Resume printing."
	}
	// Printer fault yaad: kharab/gayab file par khali yaad se
	// aage badho — ye sirf ghost se hifazat hai, iske liye
	// printing pause karna sahi nahi (journal/config se alag).
	if data, err := os.ReadFile(filepath.Join(dir, "printer-faults.json")); err == nil {
		var raw map[string]string
		if jerr := json.Unmarshal(data, &raw); jerr == nil {
			for name, at := range raw {
				if t, perr := time.Parse(time.RFC3339, at); perr == nil && name != "" {
					s.printerFaults[name] = t
				}
			}
		}
	}
	if data, err := os.ReadFile(filepath.Join(dir, "journal.json")); err == nil {
		if jerr := json.Unmarshal(data, &s.jobs); jerr != nil {
			// Journal kharab = duplicate-print suraksha gayab.
			// Paused rakho, owner wajah dekh kar resume kare.
			s.jobs = map[string]*JobRecord{}
			s.cfg.Paused = true
			if s.ConfigLoadError == "" {
				s.ConfigLoadError = "Saved print history on this computer could not be read, so printing is paused for safety. Check the printer for any copies, then press Resume printing."
			}
		}
	}
	return s, nil
}

func (s *Store) writeJSON(name string, v any) error {
	data, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(s.Dir, name+".tmp")
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(s.Dir, name))
}

func (s *Store) Config() Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg
}

func (s *Store) SaveConfig(cfg Config) {
	cfg.ServerBase = ServerBase // pin: file mein bhi hamesha asal server
	s.mu.Lock()
	s.cfg = cfg
	s.mu.Unlock()
	s.writeMu.Lock()
	_ = s.writeJSON("config.json", cfg)
	s.writeMu.Unlock()
}

func (s *Store) Job(jobID string) *JobRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, ok := s.jobs[jobID]; ok {
		cp := *r
		return &cp
	}
	return nil
}

// SetJob journal disk par likhta hai aur galti wapas deta hai:
// journal hi duplicate-print suraksha hai, disk write fail
// chup-chaap nigalna matlab restart par chhapa document dobara.
func (s *Store) SetJob(r JobRecord) error {
	s.mu.Lock()
	r.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	cp := r
	s.jobs[r.JobID] = &cp
	// Journal chhota rakho: done/failed purane 500 se zyada hon to saaf.
	if len(s.jobs) > 1000 {
		for id, j := range s.jobs {
			if len(s.jobs) <= 500 {
				break
			}
			if j.State == "done" || j.State == "failed" || j.State == "closed" || j.State == "waiting" {
				delete(s.jobs, id)
			}
		}
	}
	snapshot := make(map[string]*JobRecord, len(s.jobs))
	for id, j := range s.jobs {
		jc := *j
		snapshot[id] = &jc
	}
	s.mu.Unlock()
	// Journal disk par sync likha jata hai (duplicate-print suraksha),
	// par store lock pakde bina.
	s.writeMu.Lock()
	err := s.writeJSON("journal.json", snapshot)
	s.writeMu.Unlock()
	return err
}

// PrinterFaults disk se padhi ghost-fault yaad ki copy deta hai.
func (s *Store) PrinterFaults() map[string]time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]time.Time, len(s.printerFaults))
	for k, v := range s.printerFaults {
		out[k] = v
	}
	return out
}

// SavePrinterFaults fault yaad disk par atomic likhta hai
// (restart/install ke paar ghost peeche rahe).
func (s *Store) SavePrinterFaults(faults map[string]time.Time) {
	cp := make(map[string]time.Time, len(faults))
	raw := make(map[string]string, len(faults))
	for k, v := range faults {
		cp[k] = v
		raw[k] = v.UTC().Format(time.RFC3339)
	}
	s.mu.Lock()
	s.printerFaults = cp
	s.mu.Unlock()
	s.writeMu.Lock()
	_ = s.writeJSON("printer-faults.json", raw)
	s.writeMu.Unlock()
}

// PendingJobs restart ke baad adhure jobs (printing/uncertain).
func (s *Store) PendingJobs() []JobRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []JobRecord
	for _, j := range s.jobs {
		if j.State == "printing" || j.State == "uncertain" || j.State == "downloaded" {
			out = append(out, *j)
		}
	}
	return out
}
