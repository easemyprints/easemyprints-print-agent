#!/usr/bin/env bash
# EaseMyPrints Print Agent — Windows installer build (Linux se cross-compile)
set -euo pipefail
cd "$(dirname "$0")/.."
export GOPATH="$PWD/.build/gopath" GOCACHE="$PWD/.build/gocache" GOTMPDIR="$PWD/.build/tmp"
mkdir -p .build/tmp dist
if [ ! -x .build/go/bin/go ]; then
  echo "Go toolchain download ho raha hai…"
  curl -sL -o .build/go.tgz https://go.dev/dl/go1.23.4.linux-amd64.tar.gz
  tar xzf .build/go.tgz -C .build && rm .build/go.tgz
fi
GO=.build/go/bin/go
echo "== manifest resources (.syso) =="
# app.manifest (supportedOS + asInvoker) dono exe mein embed hota hai —
# iske bina Windows Program Compatibility Assistant popup dikhata hai.
# Generator sirf Go stdlib hai, koi tool download nahi hota.
AGENT_VERSION="$(sed -n 's/^[[:space:]]*Version[[:space:]]*=[[:space:]]*"\([0-9][0-9.]*\)".*/\1/p' internal/core/contract.go | head -n 1)"
if [ -z "$AGENT_VERSION" ]; then
  echo "ERROR: contract.go se Version nahi mila — build ruka." >&2
  exit 1
fi
# Version-info + icon har exe mein: bina pehchan ke antivirus
# unsigned exe ko threat samajhta hai (Avast/360, 2026-12-28).
$GO run scripts/make_rsrc.go cmd/agent/app.manifest cmd/installer/payload/icon.ico "$AGENT_VERSION" "EaseMyPrints Print Agent" "EaseMyPrintsPrintAgent" "EaseMyPrintsPrintAgent.exe" cmd/agent/rsrc_windows_amd64.syso
$GO run scripts/make_rsrc.go cmd/installer/app.manifest cmd/installer/payload/icon.ico "$AGENT_VERSION" "EaseMyPrints Print Agent Setup" "EaseMyPrintsPrintAgentSetup" "EaseMyPrints-Print-Agent-Setup.exe" cmd/installer/rsrc_windows_amd64.syso
echo "== tests =="
$GO test ./internal/...
echo "== windows vet =="
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 $GO vet ./cmd/... ./internal/...
echo "== agent exe =="
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 $GO build -trimpath \
  -ldflags "-s -w -H windowsgui" \
  -o cmd/installer/payload/EaseMyPrintsPrintAgent.exe ./cmd/agent
echo "== installer exe =="
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 $GO build -trimpath \
  -ldflags "-s -w -H windowsgui" \
  -o dist/EaseMyPrints-PrintAgent-Setup.exe ./cmd/installer
ls -la dist/
sha256sum dist/EaseMyPrints-PrintAgent-Setup.exe
echo "== prod sync (installer + latest version, single source) =="
# Dashboard/server ka latest version number haath se kabhi nahi
# badalna: asal version sirf internal/core/contract.go ke Version
# mein hai. Yahi script installer ko prod public/agent/ mein aur
# wahi version easemyprints-prod/lib/agent-version.js mein likhti
# hai — server warning + dashboard label dono wahi file padhte
# hain, isliye release par number atakta nahi (2026-12-23 bug:
# agent v1.1.7 deploy, dashboard par "v1.1.6" atka raha).
PROD_DIR="$(cd .. && pwd)/easemyprints-prod"
if [ -d "$PROD_DIR/lib" ] && [ -d "$PROD_DIR/public/agent" ]; then
  cp dist/EaseMyPrints-PrintAgent-Setup.exe \
    "$PROD_DIR/public/agent/EaseMyPrints-Print-Agent-Setup.exe"
  AGENT_SHA256="$(sha256sum "$PROD_DIR/public/agent/EaseMyPrints-Print-Agent-Setup.exe" | awk '{print $1}')"
  cat > "$PROD_DIR/lib/agent-version.js" <<EOF
/* EaseMyPrints Print Agent — latest version, EK hi jagah (single
 * source of truth). Server (lib/print-agent.js: update warning ka
 * faisla + Computers card ka latestAgentVersion) aur owner dashboard
 * (app/_emp/owner/assets-data.ts se re-export: Download/Update label)
 * dono yahi se padhte hain — kahin aur version number haath se
 * NAHI likhna.
 *
 * Naya agent release: print-agent/internal/core/contract.go mein
 * Version badlo, phir print-agent/scripts/build.sh chalao — woh
 * installer banakar is file ko aur public/agent/ ke installer ko
 * khud sync kar deta hai. Haath se badalna pade toh sirf yahi file,
 * aur woh bhi asal deployed installer ke version ke barabar.
 * (2026-12-23 bug: agent v1.1.7 deploy ho gaya, par server +
 * dashboard mein alag-alag hardcoded "1.1.6" atka reh gaya.) */
export const LATEST_AGENT_VERSION = '$AGENT_VERSION';
export const LATEST_AGENT_SHA256 = '$AGENT_SHA256';
export const AGENT_INSTALLER_PATH = '/agent/EaseMyPrints-Print-Agent-Setup.exe';
EOF
  echo "prod sync ho gaya: installer + lib/agent-version.js = v$AGENT_VERSION"
  sha256sum "$PROD_DIR/public/agent/EaseMyPrints-Print-Agent-Setup.exe"
else
  echo "WARNING: $PROD_DIR nahi mila — prod sync skip. Deploy se pehle installer + lib/agent-version.js haath se sync karo." >&2
fi
