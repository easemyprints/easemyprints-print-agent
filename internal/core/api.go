package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// Har network call par sakht timeout: slow/dead network par koi
// goroutine minuteon latki na rahe (heartbeat 2s ka hai).
func httpTransport() *http.Transport {
	return &http.Transport{
		DialContext:           (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: 10 * time.Second,
		ExpectContinueTimeout: 2 * time.Second,
		MaxIdleConnsPerHost:   2,
		IdleConnTimeout:       60 * time.Second,
	}
}

// ErrRevoked: server ne 401 code:"revoked" diya — computer dashboard
// se remove ho gaya. Token mitao, pairing screen par wapas.
var ErrRevoked = errors.New("computer removed from dashboard")

// APIError server ki {ok:false,error,code?,orderStatus?} galti.
type APIError struct {
	Status      int
	Code        string
	Message     string
	OrderStatus string
	// DocsIncomplete (409 code:"docs_incomplete") par server
	// batata hai kaunse document ka progress journal mein nahi
	// hai — agent unka jobProgress sync karke jobDone dobara
	// bhejta hai, dobara print kabhi nahi.
	MissingDocs []int
	DocsDone    []int
}

func (e *APIError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprintf("server error %d", e.Status)
}

// IsConflict: 409 — job roko (order band ho gaya ya claim kisi aur
// ke paas chala gaya). Local file delete karo, dobara mat chhapo.
func IsConflict(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Status == http.StatusConflict
}

// IsDocsIncomplete: jobDone par 409 code:"docs_incomplete" —
// order band NAHI hua hai, sirf kuch document ka jobProgress
// server journal tak nahi gaya. Job closed mat maano: progress
// sync karke jobDone dobara bhejo.
func IsDocsIncomplete(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Status == http.StatusConflict &&
		ae.Code == "docs_incomplete"
}

// IsUnauthorized: 401 bina code:"revoked" ke. Ye pairing khatm
// NAHI hai — deploy window / server ki arzi galti ho sakti hai.
// Token rakho, paired raho, retry karo. Sirf ErrRevoked (401 +
// code:"revoked") par token mitta hai.
func IsUnauthorized(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Status == http.StatusUnauthorized
}

type API struct {
	Base   string
	Client *http.Client
}

func NewAPI(base string) *API {
	if base == "" {
		base = ServerBase
	}
	return &API{Base: strings.TrimRight(base, "/"), Client: &http.Client{Timeout: 20 * time.Second, Transport: httpTransport()}}
}

// post ek action call karta hai. token ho to Authorization: Bearer.
// Sirf 401 + code:"revoked" -> ErrRevoked (token mitane wala ekmatra
// jawab). Baaki har galti — doosra/bina code wala 401 samet —
// *APIError hai: token bacha rehta hai, agent retry karta hai.
func (a *API) post(token string, payload map[string]any, out any) error {
	return a.postContext(context.Background(), token, payload, out)
}

func (a *API) postContext(ctx context.Context, token string, payload map[string]any, out any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.Base+APIPath, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "EaseMyPrints-PrintAgent/"+Version)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := a.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	var probe struct {
		OK          bool   `json:"ok"`
		Error       string `json:"error"`
		Code        string `json:"code"`
		OrderStatus string `json:"orderStatus"`
		MissingDocs []int  `json:"missingDocs"`
		DocsDone    []int  `json:"docsDone"`
	}
	_ = json.Unmarshal(data, &probe)
	if resp.StatusCode == http.StatusUnauthorized && probe.Code == "revoked" {
		// Contract ka ekmatra token-mitane wala jawab. Bina code ya
		// doosre code wala 401 (deploy window, proxy, server galti)
		// neeche APIError banta hai — pairing kabhi arzi 401 se
		// nahi tootegi (2026-12-23 v1.1.6 pairing-lost bug).
		return ErrRevoked
	}
	if resp.StatusCode != http.StatusOK || probe.Error != "" || !probe.OK {
		msg := probe.Error
		if msg == "" {
			msg = fmt.Sprintf("server error %d", resp.StatusCode)
		}
		return &APIError{Status: resp.StatusCode, Code: probe.Code, Message: msg,
			OrderStatus: probe.OrderStatus, MissingDocs: probe.MissingDocs,
			DocsDone: probe.DocsDone}
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("bad server reply: %w", err)
		}
	}
	return nil
}

type PairResult struct {
	OK               bool   `json:"ok"`
	AgentToken       string `json:"agentToken"`
	ComputerID       string `json:"computerId"`
	ShopName         string `json:"shopName"`
	HeartbeatSeconds int    `json:"heartbeatSeconds"`
	PollSeconds      int    `json:"pollSeconds"`
	APIVersion       int    `json:"apiVersion"`
}

func (a *API) Pair(code, computerName, osName string, printers []Printer) (*PairResult, error) {
	if printers == nil {
		printers = []Printer{}
	}
	var r PairResult
	err := a.post("", map[string]any{
		"action": ActionPair, "code": code, "name": computerName,
		"os": osName, "agentVersion": Version, "printers": printers,
	}, &r)
	if err != nil {
		return nil, err
	}
	if r.AgentToken == "" {
		return nil, errors.New("server did not return a token")
	}
	return &r, nil
}

// CurrentJob heartbeat mein lease renew ke liye.
type CurrentJob struct {
	OrderID string `json:"orderId"`
	ClaimID string `json:"claimId"`
}

// CancelledJob heartbeat jawab ka cancel signal hai: owner ne
// order manually complete/reject/remove kiya. Chal raha print
// turant roko (spool cancel), local file saaf karo, jobFailed/
// jobDone mat bhejo — server order reroute bhi nahi karega.
type CancelledJob struct {
	OrderID string `json:"orderId"`
	Token   string `json:"token"`
	ClaimID string `json:"claimId"`
	Reason  string `json:"reason"`
}

type HeartbeatResult struct {
	OK               bool           `json:"ok"`
	ServerTime       string         `json:"serverTime"`
	HeartbeatSeconds int            `json:"heartbeatSeconds"`
	PollSeconds      int            `json:"pollSeconds"`
	JobsWaiting      int            `json:"jobsWaiting"`
	LeaseUntil       string         `json:"leaseUntil"`
	CancelledJobs    []CancelledJob `json:"cancelledJobs"`
	Paused           *bool          `json:"paused"`
}

// Heartbeat: name KABHI nahi jata — dashboard se rename kiya naam
// agent ke purane local naam se overwrite ho jata tha. paused
// computer-level haalat hai. printers nil ho to field hi nahi
// jata (scan fail: server purani list rakhe, khali list se
// printers gayab na hon); safal scan ki khali list [] hi jati hai.
// Timeout 8s: heartbeat atka rahe to dashboard status jhoota
// taaza lagta hai aur lease renew rukta hai.
func (a *API) Heartbeat(token string, printers []Printer, osName string, paused bool, current *CurrentJob) (*HeartbeatResult, error) {
	payload := map[string]any{
		"action": ActionHeartbeat, "paused": paused,
		"os": osName, "agentVersion": Version,
	}
	if printers != nil {
		payload["printers"] = printers
	}
	if current != nil && current.OrderID != "" && current.ClaimID != "" {
		payload["currentJob"] = current
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	var r HeartbeatResult
	if err := a.postContext(ctx, token, payload, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// Disconnect server ko batata hai ke owner ne is computer ko
// agent se disconnect kiya. Best-effort: chhota timeout, caller
// galti ko nazarandaz karta hai — local disconnect kabhi iske
// jawab par nahi rukta.
func (a *API) Disconnect(token string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return a.postContext(ctx, token, map[string]any{"action": ActionDisconnect}, nil)
}

type NextJobResult struct {
	OK                bool `json:"ok"`
	Job               *Job `json:"job"`
	Waiting           int  `json:"waiting"`
	RetryAfterSeconds int  `json:"retryAfterSeconds"`
}

// Har action agentVersion le jaata hai (2026-12-23: naya install
// karne ke baad bhi dashboard par "older version" atka raha —
// version sirf heartbeat se jaata tha aur woh raasta fail ho toh
// dashboard kabhi taaza nahi hota tha). Server har authenticated
// action par version store karta hai, isliye naya agent pehli
// poll/heartbeat par hi dashboard ka banner hata deta hai.
func (a *API) NextJob(token string, printers []Printer) (*NextJobResult, error) {
	payload := map[string]any{"action": ActionNextJob, "agentVersion": Version}
	if printers != nil { // nil = scan fail, purani list server par rahe
		payload["printers"] = printers
	}
	var r NextJobResult
	if err := a.post(token, payload, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

type ProgressResult struct {
	OK         bool   `json:"ok"`
	DocsDone   []int  `json:"docsDone"`
	LeaseUntil string `json:"leaseUntil"`
}

func (a *API) JobProgress(token, orderID, claimID string, docIndex int) (*ProgressResult, error) {
	return a.JobProgressDoc(token, orderID, claimID, JobDocument{Index: docIndex})
}

// JobProgressDoc chunk document ka progress chunkId/docIndexes
// ke saath bhejta hai: ek spool job poora chhapa, server chunk
// ke saare document ek saath done karega.
func (a *API) JobProgressDoc(token, orderID, claimID string, doc JobDocument) (*ProgressResult, error) {
	var r ProgressResult
	payload := map[string]any{
		"action": ActionJobProgress, "agentVersion": Version, "orderId": orderID, "claimId": claimID,
		"docIndex": doc.Index, "state": "printed",
	}
	if doc.ChunkID != "" {
		payload["chunkId"] = doc.ChunkID
		payload["docIndexes"] = doc.DocIndexes
	}
	err := a.post(token, payload, &r)
	if err != nil {
		return nil, err
	}
	return &r, nil
}

type JobDoneResult struct {
	OK          bool   `json:"ok"`
	OrderStatus string `json:"orderStatus"`
	AlreadyDone bool   `json:"alreadyDone"`
}

func (a *API) JobDone(token, orderID, claimID, printerName string) (*JobDoneResult, error) {
	payload := map[string]any{
		"action": ActionJobDone, "agentVersion": Version, "orderId": orderID, "claimId": claimID,
	}
	if printerName != "" {
		payload["printerName"] = printerName
	}
	var r JobDoneResult
	if err := a.post(token, payload, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// JobFailed: pagesPrinted spooler ka asal count ho to saath jata
// hai (nil = pata nahi) taaki server owner ko partial copies ki
// warning de sake.
func (a *API) JobFailed(token, orderID, claimID, reason string, pagesPrinted *int, docIndex int, uncertain bool) error {
	payload := map[string]any{
		"action": ActionJobFailed, "agentVersion": Version, "orderId": orderID, "claimId": claimID,
		"reason": reason, "uncertain": uncertain,
	}
	if pagesPrinted != nil {
		payload["pagesPrinted"] = *pagesPrinted
	}
	if docIndex >= 0 {
		payload["docIndex"] = docIndex
	}
	return a.post(token, payload, nil)
}

func (a *API) ReleaseJob(token, orderID, claimID string) error {
	return a.post(token, map[string]any{
		"action": ActionReleaseJob, "agentVersion": Version, "orderId": orderID, "claimId": claimID,
	}, nil)
}

type RefreshDownloadResult struct {
	OK               bool   `json:"ok"`
	DocIndex         int    `json:"docIndex"`
	DownloadURL      string `json:"downloadUrl"`
	ExpiresInSeconds int    `json:"expiresInSeconds"`
	LeaseUntil       string `json:"leaseUntil"`
}

// RefreshDownloadURL download fail par naya signed link lata hai
// (purana 10-minute link expire ho gaya ho sakta hai). 409 mile
// toh job band/claim gaya — print roko, dobara mat chhapo.
func (a *API) RefreshDownloadURL(token, orderID, claimID string, docIndex int) (*RefreshDownloadResult, error) {
	return a.RefreshDownloadDoc(token, orderID, claimID, JobDocument{Index: docIndex})
}

func (a *API) RefreshDownloadDoc(token, orderID, claimID string, doc JobDocument) (*RefreshDownloadResult, error) {
	var r RefreshDownloadResult
	payload := map[string]any{
		"action": ActionRefreshDownloadURL, "agentVersion": Version, "orderId": orderID,
		"claimId": claimID, "docIndex": doc.Index,
	}
	if doc.ChunkID != "" {
		payload["chunkId"] = doc.ChunkID
		payload["docIndexes"] = doc.DocIndexes
	}
	err := a.post(token, payload, &r)
	if err != nil {
		return nil, err
	}
	if r.DownloadURL == "" {
		return nil, errors.New("server did not return a download link")
	}
	return &r, nil
}

type StatusResult struct {
	OK               bool   `json:"ok"`
	ComputerID       string `json:"computerId"`
	ComputerName     string `json:"computerName"`
	ShopName         string `json:"shopName"`
	APIVersion       int    `json:"apiVersion"`
	HeartbeatSeconds int    `json:"heartbeatSeconds"`
	PollSeconds      int    `json:"pollSeconds"`
}

func (a *API) Status(token string) (*StatusResult, error) {
	var r StatusResult
	if err := a.post(token, map[string]any{"action": ActionStatus, "agentVersion": Version}, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// UpdateInfo — agent roz ek baar try karta hai aur error par
// chup-chaap aage badhta hai (crash/print-band kabhi nahi).
type UpdateInfo struct {
	OK            bool   `json:"ok"`
	LatestVersion string `json:"latestVersion"`
	DownloadURL   string `json:"downloadUrl"`
	SHA256        string `json:"sha256"`
	// Purane naam (server kabhi woh bheje to bhi chal jaye)
	LatestVersionOld string `json:"latest_version"`
	DownloadURLOld   string `json:"download_url"`
}

func (a *API) UpdateCheck(token string) (*UpdateInfo, error) {
	var r UpdateInfo
	err := a.post(token, map[string]any{
		"action": ActionUpdateCheck, "version": Version, "agentVersion": Version,
	}, &r)
	if err != nil {
		return nil, err
	}
	if r.LatestVersion == "" {
		r.LatestVersion = r.LatestVersionOld
	}
	if r.DownloadURL == "" {
		r.DownloadURL = r.DownloadURLOld
	}
	return &r, nil
}

const maxDownloadBytes = 200 << 20 // 200 MB safety cap

// DownloadFile secure link se file lata hai. Sirf https (localhost test
// ke liye http allowed). sha256 diya ho to verify karta hai.
func DownloadFile(rawURL, dest, wantSHA string) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return err
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1")) {
		return fmt.Errorf("refusing non-https download: %s", u.Scheme)
	}
	client := &http.Client{Timeout: 5 * time.Minute, Transport: httpTransport()}
	resp, err := client.Get(rawURL)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download failed: HTTP %d", resp.StatusCode)
	}
	tmp := dest + ".part"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, maxDownloadBytes+1))
	f.Close()
	if err != nil {
		os.Remove(tmp)
		return err
	}
	if n > maxDownloadBytes {
		os.Remove(tmp)
		return errors.New("file too large")
	}
	if wantSHA != "" && !strings.EqualFold(hex.EncodeToString(h.Sum(nil)), wantSHA) {
		os.Remove(tmp)
		return errors.New("file checksum mismatch")
	}
	return os.Rename(tmp, dest)
}

// NormalizePairingCode owner ke type kiye code ko XXXX-XXXX banata hai.
func NormalizePairingCode(s string) string {
	var b []rune
	for _, r := range strings.ToUpper(strings.TrimSpace(s)) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b = append(b, r)
		}
	}
	if len(b) == 8 {
		return string(b[:4]) + "-" + string(b[4:])
	}
	return string(b)
}

// VersionNewer: latest > current hai kya (1.2.3 compare).
func VersionNewer(latest, current string) bool {
	parse := func(v string) [3]int {
		var out [3]int
		parts := strings.Split(strings.TrimPrefix(v, "v"), ".")
		for i := 0; i < 3 && i < len(parts); i++ {
			fmt.Sscanf(parts[i], "%d", &out[i])
		}
		return out
	}
	l, c := parse(latest), parse(current)
	for i := 0; i < 3; i++ {
		if l[i] != c[i] {
			return l[i] > c[i]
		}
	}
	return false
}
