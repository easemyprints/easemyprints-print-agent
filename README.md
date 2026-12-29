# EaseMyPrints Print Agent (Windows)

The EaseMyPrints Print Agent runs on a business owner's Windows computer.
It pairs with the owner's EaseMyPrints dashboard using a one-time pairing
code, auto-detects the computer's printers, downloads print-ready PDFs for
approved orders over HTTPS, prints them on the correct printer with exact
settings, reports completion to the server, and deletes the local file.

EaseMyPrints is an automated QR-based printing system for businesses:
customers scan a business QR code, upload documents, pay, and collect their
prints without queueing at the counter. Product page:
https://easemyprints.in

## Install (for business owners)

1. Download `EaseMyPrints-Print-Agent-Setup.exe` from your EaseMyPrints
   owner dashboard (Computers section) and double-click it.
   No Python and no administrator password are required.
2. In the dashboard, open **Computers** and generate a pairing code
   (XXXX-XXXX, valid 10 minutes). Enter it in the Print Agent window.
3. Done. The agent runs in the system tray and starts with Windows.
   Closing the window does not stop printing. Right-click the tray icon
   for Open / Pause / Test print / Exit.

Requirement: Windows 10/11, 64-bit.

## What it does

- Pairing with a single-use XXXX-XXXX code; the secret agent token is
  stored encrypted with Windows DPAPI
  (`%LOCALAPPDATA%\EaseMyPrints\PrintAgent\token.bin`). No token or
  credential is contained in this source code or in the binaries.
- Auto-detects real printers (virtual PDF/XPS/Fax printers are filtered
  out) with colour / black-and-white / photo / A3 capability and
  Ready/Busy/Offline status, reported to the dashboard by heartbeat.
- Prints only jobs belonging to its own paired business (enforced by the
  server token). Jobs are claimed in server FIFO order; the server picks
  the printer for each document.
- Print-ready PDFs are downloaded over HTTPS from signed links and
  printed with the SumatraPDF engine at exact paper size, colour mode and
  copy count. The local PDF is deleted immediately after printing.
- An order/document is never printed twice: a local journal records
  per-document progress, and an interrupted order resumes only after an
  owner alert and a hold period — never a silent reprint.
- Auto-reconnects with backoff if the internet drops.
- If the computer is removed from the dashboard, the server revokes the
  token and the agent returns to the pairing screen.
- Pause/Resume and Test print from the window and the tray.

## Privacy

The agent only communicates with the EaseMyPrints server
(`https://dashboard.easemyprints.in`) using its paired business token:
pairing, printer status heartbeat, job claim, print progress/completion,
and downloading the print-ready PDFs of its own business's approved
orders. It does not collect analytics, does not read personal files, and
deletes each print file after printing. See the EaseMyPrints privacy
policy at https://easemyprints.in.

## Build from source

Go standard library only — no external dependencies. The Windows
installer is built by GitHub Actions on a GitHub-hosted runner
(`.github/workflows/build.yml`): tests, `go vet`, agent executable, then
the installer with the agent embedded. On Linux you can cross-compile
with `bash scripts/build.sh`.

The installer bundles an unmodified SumatraPDF 3.5.2 binary (GPLv3) as
the PDF print engine; its license ships in the installer
(`cmd/installer/payload/LICENSE-SumatraPDF.txt`) and its source is at
https://www.sumatrapdfreader.org.

## Code signing policy

Free code signing provided by SignPath.io, certificate by SignPath
Foundation.

- Committers and reviewers: Basit Rafiq (EaseMyPrints maintainer).
- Approvers: Basit Rafiq (approval notifications:
  cartoonmeone@gmail.com). Every release signing request is manually
  approved by the approver before a signed binary is published.
- Only binaries built from this repository by the GitHub Actions workflow
  in `.github/workflows/build.yml` on GitHub-hosted runners are submitted
  for signing.
- Multi-factor authentication is enabled on the maintainer's GitHub and
  SignPath accounts.
- Full policy: [CODE_SIGNING_POLICY.md](CODE_SIGNING_POLICY.md)

## License

MIT — see [LICENSE](LICENSE). The bundled SumatraPDF binary is GPLv3 and
is not covered by the MIT license.
