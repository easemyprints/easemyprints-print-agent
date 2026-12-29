# Code signing policy

Free code signing provided by SignPath.io, certificate by SignPath
Foundation.

## Roles

- **Committers / reviewers:** Basit Rafiq (EaseMyPrints maintainer).
  Contributions from non-committers are reviewed by the maintainer before
  merging.
- **Approvers:** Basit Rafiq (approval notifications:
  cartoonmeone@gmail.com). Each release signing request must be
  manually approved by an approver in SignPath before the signed binary
  is published.

## What is signed

Only the EaseMyPrints Print Agent executables built from this repository
by the GitHub Actions workflow `.github/workflows/build.yml` running on
GitHub-hosted runners:

1. `EaseMyPrintsPrintAgent.exe` (the agent), and
2. `EaseMyPrints-Print-Agent-Setup.exe` (the installer, which embeds the
   signed agent).

The installer also contains an unmodified upstream SumatraPDF binary
(GPLv3, license included in the installer). That upstream binary is not
signed with this project's certificate.

## Security practices

- Multi-factor authentication is enabled for the maintainer's GitHub and
  SignPath accounts.
- The SignPath API token used by CI belongs to a dedicated submitter
  user and is stored only as a GitHub Actions secret.
- No credentials, tokens, or private keys are stored in this repository.
  The agent's runtime token is issued by the server at pairing time and
  stored on the owner's computer encrypted with Windows DPAPI.

## Privacy

The EaseMyPrints Print Agent only transfers data to the EaseMyPrints
server (`https://dashboard.easemyprints.in`) as required for its
function: pairing, printer status, job claim/progress, and downloading
its own business's print-ready PDFs over HTTPS. It does not collect
analytics or personal files, and print files are deleted after printing.
