# Print Agent ↔ Server contract

Worker 1 ka asal contract: `easemyprints-prod/docs/print-agent-api.md`
(wahi sach hai). Code mein ek hi jagah: `internal/core/contract.go`.

Base: `POST https://dashboard.easemyprints.in/api/agent`, JSON body,
`action` field. Pair ke alawa har action par header
`Authorization: Bearer <agentToken>`. Jawab `{ok:true,...}` ya
`{ok:false,error,code?}`. **401 `code:"revoked"`** = dashboard se
computer remove (pakka row gayab) → agent token mita kar pairing
screen par wajah ke saath wapas. DB gadbad par server **503
`code:"auth_unavailable"`** deta hai aur token khali/chhota ho to
401 `code:"invalid_token"` — in dono par agent token rakhta hai,
paired rehta hai, retry karta hai; token sirf `revoked` par mitta hai.

## Actions (agent use karta hai)

### pair
Req: `{action:"pair", code:"XXXX-XXXX", name, os, agentVersion, printers:[...]}`
Res: `{ok, agentToken, computerId, shopName, heartbeatSeconds:2, pollSeconds:2, apiVersion:1}`
Galat/expired code 400, plan limit full 403, zyada galat koshish 429.

### heartbeat — har 2s (print ke beech bhi, alag goroutine)
Req: `{action:"heartbeat", printers?:[...], paused, os, agentVersion, currentJob?:{orderId,claimId}}`
`name` kabhi nahi jata (dashboard rename overwrite na ho).
`paused` computer-level haalat hai — server use store karta hai,
dashboard Computers card par Paused pill dikhta hai aur
no-printer alert ki wajah mein paused sabse pehle aata hai.
Scan fail ho aur cache khali
ho to `printers` field hi nahi jata (server purani list rakhta
hai, khali list se overwrite nahi karta); safal scan ki khali
list `[]` jati hai aur wahi maani jati hai (nextJob par bhi).
Heartbeat fixed-period ticker par hai, timeout 8s.
Res: `{ok, serverTime, heartbeatSeconds, pollSeconds, jobsWaiting, leaseUntil, paused, cancelledJobs:[{orderId, token, claimId, reason}]}`
`currentJob` se chal rahe job ki lease (120s) renew hoti hai.
`cancelledJobs` mein apna chal raha job aaye to print turant
roko (spool job cancel), local file saaf karo, jobFailed/
jobDone mat bhejo — owner ne order band kar diya hai.
Printer: `{name, kind:"bw|colour|photo|a3|unknown",
paperSizes:["A4","A3","4x6",...] (canonical naam hi jate hain),
isDefault, status:"ready|busy|offline|paper_out|paper_jam|error|unknown",
currentOrderToken, queueCount, paperStatus:"ok|low|out|unknown",
paperLevelPercent, alertMessage, capabilities:{color,duplex,photo}}`
Paused ho to ready printers `paused:true` + "Printing paused on this
computer" jate hain (status Ready hi — Busy sirf asal printing
par) taaki server is computer ko suitable na samjhe.
Printer status rule (v1.1.4): offline -> `offline` (queue kuch
bhi ho); `busy` sirf jab job-level EnumJobs asal printing dikhaye
(JOB_STATUS_PRINTING bina paused/error/offline ke); online +
atke/queued jobs -> `ready` + `queueCount` alag; Windows-paused
printer -> `ready` + alertMessage "Printer paused in Windows".

### nextJob — har 2s jab free + paused na ho
Req: `{action:"nextJob", printers:[...]}`
Res: `{ok, job|null, waiting, retryAfterSeconds:2}`
Job: `{orderId, token, claimId, leaseUntil, sheets, docsDone:[index],
documents:[{index, fileName, fileType, fileSize, downloadUrl (signed
10 min), settings:{paperSize, paperType, colorMode:"bw|color",
sides:"single|double", copies, pages, orientation, passportCopies,
kind, category}, printer:{name,kind} (server-chosen — agent wahi
printer use kare), printed}]}`. `printed:true` dobara kabhi nahi.

### jobProgress — har document chhapne ke baad
Req: `{action:"jobProgress", orderId, claimId, docIndex, state:"printed"}`
Res: `{ok, docsDone, leaseUntil}` · **409** (orderStatus
ready/rejected/completed ya not_claimed) = job turant roko, local
file delete karo.

### jobDone
Req: `{action:"jobDone", orderId, claimId, printerName?}`
Res: `{ok, orderStatus:"ready"}` (dobara bhejne par `alreadyDone:true`)
**409 `code:"docs_incomplete"` + `missingDocs`** = order band
nahi, sirf kuch document ka progress server journal tak nahi
gaya: local journal ke printed documenton ka `jobProgress`
sync karke `jobDone` dobara bhejo — dobara print kabhi nahi,
job closed bhi mat maano.

### refreshDownloadUrl
Req: `{action:"refreshDownloadUrl", orderId, claimId, docIndex}`
Res: `{ok, docIndex, downloadUrl, expiresInSeconds, leaseUntil}`
Download fail ho to `jobFailed` se pehle ek baar naya signed
link lekar dobara download karo; 409 mile to job band hai.

### jobFailed / releaseJob
`{action:"jobFailed", orderId, claimId, reason, pagesPrinted?}` —
claim chhootta hai, docsDone bacha rehta hai, owner alert.
`pagesPrinted` spooler ka asal count hai (partial copies warning).
Print ka pakka saboot na mile (job queue se bina PRINTED bit /
poore pages ke gayab, submit timeout, partial) to document
**uncertain**: owner-check wajah ke saath jobFailed + 5 minute
hold, turant dobara print kabhi nahi.
`{action:"disconnect"}` — owner ne agent se disconnect kiya;
best-effort khabar, local disconnect jawab par nahi rukta.
Server claimed job 5-minute owner-check hold par rakhta hai
(duplicate print na ho), phir computer row delete kar deta hai
— ghost computer plan limit nahi bharega.
Revoked/disconnect milte hi chal raha print rukta hai aur apna
spool job cancel hota hai. `releaseJob` wahi bina
alert (pause/stop/cooldown par). Fail ke baad agent us order ko
45s cooldown mein rakhta hai: turant reclaim mile to bina alert
release kar deta hai (loop/alert-spam nahi; dusra computer le
sakta hai), phir retry.

### status
Req: `{action:"status"}` → `{ok, computerId, computerName, shopName,
apiVersion, heartbeatSeconds, pollSeconds}` (agent start par ek baar)

## Agent ke niyam (duplicate-print protection)
- Ek samay ek job; documents index order mein; server-assigned
  printer; exact settings, SumatraPDF `noscale` (actual size).
- Local journal (`journal.json`) per-order `docsDone` rakhta hai:
  print hote hi pehle journal, phir jobProgress — progress fail ho
  jaye to bhi woh document dobara nahi chhapega.
- Print se pehle journal mein `currentDoc`; crash/restart par woh
  document **uncertain**: pehle `jobFailed` se owner alert ("check
  the printer for partial copies"), 5 minute hold (claim chhodte
  raho), phir bhi order waiting ho to resume print.
- Download fail → pehle `refreshDownloadUrl` se naya link lekar
  ek baar retry, phir bhi fail toh `jobFailed` reason ke saath.
  Printer fail → `jobFailed`; khud tight loop retry nahi
  (cooldown upar).
- Local PDF print/409/done ke baad delete; order data kahin aur nahi.
- Pause: naya claim nahi; chal raha job current document ke baad
  `releaseJob`.

## Auto-update
Agent roz ek baar `agentUpdateCheck` try karta hai; server jawab:
`{ok, latestVersion, updateAvailable, downloadUrl (Setup.exe https), sha256}`
(hash khali/galat ho toh server downloadUrl khali deta hai).
Endpoint/network fail par agent chup-chaap aage badhta hai
(crash/print-band kabhi nahi).
— sha256 lazmi hai (khali/galat = refuse), download host sirf
`dashboard.easemyprints.in` (allowlist), aur update sirf idle
par lagta hai (current job/claim na ho, download-install ke
dauraan naya claim roka rehta hai).
