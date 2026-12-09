# Synergy Matters Fax Server

Synergy Matters Fax Server is designed to facilitate fax sending with a robust architecture that comprises a main fax service and an integrated SFTP server (SFTPGo) for managing fax file transfers.

## Architecture Overview

The service ships in two deployment shapes:

- **Linux production (default)** — A Linux systemd unit runs the Go
  binary directly on the host. An SFTPGo container (Docker Compose)
  provides FTP/SFTP access to the same `FTP_ROOT` for downstream
  integrations (folder-monitor printers, file pickup scripts, etc.).
- **Windows standalone** — The same Go binary cross-compiled to
  Windows. Optional: SumatraPDF for direct printer integration
  (`PRINT_ONLY_MODE=true`). No Docker, no SFTPGo — the FTP portion is
  only needed for downstream software integration.

Both shapes share the same HTTP webhook contract (`POST /fax-receive`
+ `POST /fax-notify`) and the same HylaFax-compatible `.sfc` / `.recv`
file handoff. The full env-var matrix lives in the `.env` blocks
under [Installation](#installation) and [Windows Standalone
Deployment](#windows-standalone-deployment).

## Prerequisites

- A Linux system with systemd support.
- [Go](https://golang.org/dl/) (v1.23.2 or later, per `go.mod`) or Docker — only if building the service yourself instead of downloading a release.
- Docker and Docker Compose (for the SFTPGo service).
- Ensure required ports are open:
  - **Main Fax Service: 8080** (configurable via `PORT` in `.env`)
  - SFTPGo Web Interface: 8081
  - FTP: 21
  - Passive Ports: 50000-50100

## Installation

### 1. Clone the Repository
```bash
git clone https://github.com/sagostin/synergymattersfax.git
cd synergymattersfax
```

### 2. Get the Main Fax Service

Download a prebuilt binary, or build it yourself.

#### Option A: Download a Release (no Go required)
For 64-bit x86 Linux, with your deployment directory being
`/home/ubuntu/synergymattersfax`:
```bash
curl -fLO https://github.com/sagostin/synergymattersfax/releases/latest/download/synergymatters_fax_linux_amd64.tar.gz
tar -xzf synergymatters_fax_linux_amd64.tar.gz -C /home/ubuntu/synergymattersfax
```
To update, stop the service, repeat these commands, and start it again. The
archive never contains a `.env`, so your config is kept.

#### Option B: Build on the Host
Ensure Go (v1.23.2 or later, matching `go.mod`) is installed and run:
```bash
go build -o synergymatters_fax .
```
Then move the binary to your deployment directory (e.g., `/home/ubuntu/synergymattersfax`).

#### Option C: Build via Docker
Run the build script:
```bash
sudo ./build.sh
```
Extract the built binary, rename it to `synergymatters_fax`, and place it in `/home/ubuntu/synergymattersfax`.

### 3. Configure Environment Variables

Create a `.env` file in the repository root (or in your deployment directory) with the following content. Adjust the values as needed:
```env
FTP_ROOT=./synergyfax_ftp
USE_FAX_DIR=false                   # true = honor FAX_DIR; false = use /synergyfaxq
FAX_DIR=synergyfaxq                 # Subdirectory under FTP_ROOT; empty = write straight into FTP_ROOT
FAX_NUMBER=TEN_DIGIT_NUMBER_HERE
SEND_WEBHOOK_URL=http://YOUR_FAX_SERVER_URL:8080/fax/send
SEND_WEBHOOK_USERNAME=YOUR_USERNAME_HERE
SEND_WEBHOOK_PASSWORD=YOUR_PASSWORD_HERE
PORT=8080
SUMATRA_PDF_PATH=./SumatraPDF.exe   # Windows-only; ignored on Linux
PRINT_ONLY_MODE=false               # Windows-only; harmless no-op on Linux
FAX_RETENTION_HOURS=24              # 0 disables cleanup; received PDFs accumulate forever otherwise
FAX_CLEANUP_INTERVAL_MINUTES=60     # How often the cleanup sweepers run
STORE_STATUS_FILES=true             # false = write no .jobid / q*.sts / q*.done / q*.fail
OUTBOUND_RETENTION_HOURS=0          # 0 = keep outbound artifacts forever; >0 sweeps .sfc/.cmd/.jobid/q*.sts/q*.done/q*.fail/*.bad
FAX_TIMEZONE=America/Vancouver      # Timezone for .recv timestamps; "Local" uses the server's
```

**Understanding the PORT setting:**
- The server listens on port **8080 by default**.
- To change the port, edit `PORT=8080` in your `.env` file (e.g., `PORT=9090`).
- If you omit the `PORT` line entirely, the server will still default to 8080.

**Understanding the fax directory:** faxes are written to `FTP_ROOT/synergyfaxq/`
unless `USE_FAX_DIR=true` is set, in which case `FAX_DIR` decides the
subdirectory (empty = straight into `FTP_ROOT`). See
[Fax Directory](#fax-directory).

### 4. Install and Start the Systemd Service

Copy the provided systemd service file to `/etc/systemd/system/`:
```bash
sudo cp synergymattersfax.service /etc/systemd/system/
```

Edit the service file (`/etc/systemd/system/synergymattersfax.service`) if necessary to ensure the paths are correct:
- `WorkingDirectory` should point to the directory containing the binary (e.g., `/home/ubuntu/synergymattersfax`).
- `ExecStart` should point to the full path of the `synergymatters_fax` binary.

Reload systemd and start the service:
```bash
sudo systemctl daemon-reload
sudo systemctl enable synergymattersfax
sudo systemctl start synergymattersfax
```

### 5. Start the SFTPGo Service with Docker Compose

The SFTPGo service is managed via Docker Compose. Ensure Docker is installed and running, then execute:
```bash
sudo docker compose up -d
```
This will launch SFTPGo with the following port mappings:
- Web Interface: `http://<SERVER_IP>:8081`
- FTP: Port 21
- Passive Ports: 50000-50100

On first access, configure the SFTPGo admin user and then create additional users as needed. Make sure to set each user’s root directory to `/srv/sftpgo/synergyfax_ftp`.

## Windows Standalone Deployment

On Windows, you can run the fax service without Docker/SFTPGo. The FTP portion is optional and only needed for integration with other software.

### Download a Release (no Go required)

1. Download `synergymatters_fax_windows_amd64.zip` from the
   [latest release](https://github.com/sagostin/synergymattersfax/releases/latest)
   and extract it to your deployment directory (e.g. `C:\FaxService`).
2. Copy `sample.env` to `.env` and edit it (see [Configuration](#configuration)).
3. If you need outbound faxing, create the fax directory inside
   `FTP_ROOT` before starting the service (`synergyfaxq` by default — see
   [Fax Directory](#fax-directory)). If it doesn't exist yet, the outbound
   watcher retries every 30 seconds until it does.

To update, stop the service, extract the new zip over the old files, and
start it again. The zip never contains a `.env`, so your config is kept.

The exe is not code-signed, so Windows SmartScreen may warn the first time
you run it.

### Building for Windows Manually

Cross-compile from Linux/Mac:
```bash
GOOS=windows GOARCH=amd64 go build -o synergymatters_fax.exe .
```

Or build directly on Windows with Go installed:
```bash
go build -o synergymatters_fax.exe .
```

### Configuration

Create a `.env` file in your deployment directory:

```env
FTP_ROOT=C:\FaxStorage
USE_FAX_DIR=false
FAX_DIR=synergyfaxq
FAX_NUMBER=TEN_DIGIT_NUMBER_HERE
SEND_WEBHOOK_URL=http://YOUR_FAX_SERVER_URL:8080/fax/send
SEND_WEBHOOK_USERNAME=YOUR_USERNAME_HERE
SEND_WEBHOOK_PASSWORD=YOUR_PASSWORD_HERE
PORT=8080
SUMATRA_PDF_PATH=C:\Path\To\SumatraPDF.exe
PRINT_ONLY_MODE=false
PRINTER_NAME=Your Printer Name Here
FAX_RETENTION_HOURS=24
FAX_CLEANUP_INTERVAL_MINUTES=60
STORE_STATUS_FILES=true
OUTBOUND_RETENTION_HOURS=0
FAX_TIMEZONE=America/Vancouver
```

**Understanding the PORT setting:**
- The server listens on port **8080 by default**.
- To change the port, edit `PORT=8080` in your `.env` file (e.g., `PORT=9090`).
- If you omit the `PORT` line entirely, the server will still default to 8080.

**Path Simplification:** faxes are written to `FTP_ROOT\synergyfaxq\` by default.
No rebuild is needed to change that — see [Fax Directory](#fax-directory). To save
PDFs directly to `FTP_ROOT` without a subdirectory:

```env
USE_FAX_DIR=true
FAX_DIR=
```

With an empty `FAX_DIR`, faxes are saved to `C:\FaxStorage\{UUID}{timestamp}.pdf`
instead of `C:\FaxStorage\synergyfaxq\{UUID}{timestamp}.pdf`. (Same applies on
Linux.)

### Running as a Windows Service with Servy

[Servy](https://github.com/aelassas/servy) is a modern Windows service
wrapper that bundles a GUI app, a CLI (`servy-cli`), and a PowerShell
module. It is a drop-in alternative to NSSM with better logging, health
checks, and process monitoring.

1. Install Servy (any one of these):
   ```cmd
   winget install servy
   :: or
   choco install -y servy
   :: or
   scoop install servy
   ```
   Or download the latest release from
   <https://github.com/aelassas/servy/releases/latest>.
2. Open the Servy desktop app, **or** use the CLI from an **elevated**
   Command Prompt / PowerShell:
   ```cmd
   servy-cli install ^
     --name="SynergyFax" ^
     --path="C:\FaxService\synergymatters_fax.exe" ^
     --startupDir="C:\FaxService"
   ```
   The startup directory is what becomes the working directory for the
   wrapped process — Servy picks up `.env` from that folder.
3. In the Servy UI (or via `servy-cli set ...`), confirm:
   - **Startup type:** Automatic
   - **Working directory / startup dir:** `C:\FaxService`
   - Environment variables are read from `.env` in the startup
     directory automatically — no extra config needed.
4. Start the service:
   ```cmd
   servy-cli start --name="SynergyFax"
   :: or, from an elevated prompt:
   sc.exe start SynergyFax
   ```

See the [Servy wiki](https://github.com/aelassas/servy/wiki) for full
options (process priority, log rotation, pre/post-launch hooks, etc.).

### Printer Integration

Since printers can be configured to monitor a folder for files to print:

1. Set `FTP_ROOT` to a network share path accessible by both the service and printer
2. Configure your printer to monitor this folder
3. When faxes arrive, they are saved as PDFs directly to this location and are immediately available for printing

Common network share formats:
- `\\SERVERNAME\FaxShare`
- `\\192.168.1.100\FaxShare`

#### `.recv` file format

For each received fax the service writes a HylaFax-compatible `.recv`
file next to the PDF in the fax directory (`FTP_ROOT\synergyfaxq\` by
default — see [Fax Directory](#fax-directory)). The file is plain text,
four lines:

```
MM/DD/YY HH:MM       <- receive time, in FAX_TIMEZONE
ttyS0                <- hardcoded device identifier
{baseName}timestamp  <- PDF base name (without .pdf extension)
caller ID number     <- CIDNum from the inbound webhook payload
```

The timestamp uses `FAX_TIMEZONE`, which defaults to `America/Vancouver`
regardless of the server's own timezone. Set it to an
[IANA timezone name](https://en.wikipedia.org/wiki/List_of_tz_database_time_zones)
such as `America/Toronto`, or to `Local` to use the server's timezone. The
service refuses to start if the value isn't valid.

Downstream tools that already consume HylaFax `.recv` files can pick
this up unchanged. The file is **not** written when
`PRINT_ONLY_MODE=true`.

The fax directory (when it isn't `FTP_ROOT` itself) is auto-created on
first receive via `os.MkdirAll` — if you point an SFTPGo user root at
`FTP_ROOT` you do not need to pre-create it.

### PRINT_ONLY_MODE (Windows Direct Printing)

> ⚠️ **PRINT_ONLY_MODE = receive-only.** When this flag is `true`, the
> background folder watcher that drives outbound faxing (`.sfc` files
> dropped into the fax directory, `FTP_ROOT/synergyfaxq/` by default) is
> **not started**. Faxes can
> still be **received** via `POST /fax-receive`, but **sending** via
> the HylaFax-style `.sfc` handoff will silently no-op — the `.sfc`
> file will sit in the directory forever, nothing will be submitted to
> `SEND_WEBHOOK_URL`, and no error will be logged. If you need
> outbound faxing on Windows, leave this `false` (you can still pair
> it with a printer's folder-monitor against `FTP_ROOT`, or just print
> the PDFs out-of-band).

`PRINT_ONLY_MODE` switches the **Windows** build from the standard
`.recv`-file handoff to a direct-to-printer workflow. By default
(`false`), every received fax writes a `{name}.recv` metadata file
alongside the PDF in `FTP_ROOT` — this is what triggers downstream
fax-receipt integration (status emails, archiving, etc.). When
`PRINT_ONLY_MODE=true`, that `.recv` file is **not** written; instead
the service hands the PDF straight to a Windows printer via SumatraPDF.

> **Note:** even with `PRINT_ONLY_MODE=true`, the PDF is **still
> written to disk first** (the fax directory, `FTP_ROOT/synergyfaxq/` by
> default), and
> SumatraPDF prints it from that path. `FTP_ROOT` must still point at
> a writable directory on the fax server — the service does not have
> a "print-only, no disk" mode. If `FTP_ROOT` is a network share or
> path you wanted to avoid, you'll need to either accept the local
> write or modify `main.go` to print from a buffer instead.
>
> Disk usage is bounded by `FAX_RETENTION_HOURS` — see the
> [Fax Retention / Cleanup](#fax-retention--cleanup) section.

#### When to use it

- You're deploying **Windows standalone** (no SFTPGo, no shared FTP
  folder, no downstream integration that consumes the `.recv` file).
- You want received faxes to print on a local/network printer
  immediately, with no folder-monitor polling delay.
- Your printer is reachable from the fax server by name (e.g.
  `\\PRINTSERVER\Office-Laserjet` or whatever shows up in
  `Printers & Scanners`).

If instead you point `FTP_ROOT` at a network share and let your
printer's folder-monitor pick up the PDFs (see "Printer Integration"
above), leave `PRINT_ONLY_MODE=false` — the `.recv` file is harmless
and the direct-print path is redundant.

#### Required configuration

With `PRINT_ONLY_MODE=true` you also need:

| Variable          | Required | Notes                                                      |
| ----------------- | -------- | ---------------------------------------------------------- |
| `PRINTER_NAME`    | Yes      | Exact Windows printer name (e.g. `HP LaserJet Pro M404`).  |
| `SUMATRA_PDF_PATH`| Yes*     | Path to `SumatraPDF.exe` (defaults to `.\SumatraPDF.exe`). |
| `FTP_ROOT`        | Yes      | Where the PDF is saved before printing.                    |

`*` Strongly recommended to set explicitly — see the SumatraPDF
section below.

The PDF is printed with `-print-settings simplex,fit,monochrome`, so
every fax lands as a single black-and-white page fitted to the print
area, regardless of how the original PDF was authored.

#### Linux behavior

On Linux, `PRINT_ONLY_MODE` is a harmless no-op: the underlying print
helper shells out to `powershell` (Windows-only), the call fails, the
failure is logged, and the service continues. Leave it `false` on
Linux — Linux deployments rely on the `.recv` file flow.

### SumatraPDF (Windows Printing)

The Windows service uses SumatraPDF to silently print received faxes
(`-print-settings simplex,fit,monochrome -print-to "<printer>"`).

#### Quick install (portable)

1. Download the **portable** version from
   <https://www.sumatrapdfreader.org/download-free-pdf-viewer>
   (look for the small "Portable" download — the 64-bit installer is
   not what you want).
2. Extract the zip. Inside you will find `SumatraPDF.exe` (along with
   a handful of supporting DLLs and translation files — keep them all
   together).
3. Either:
   - **Drop it in the service's working directory** (the startup dir you
     set in Servy, e.g. `C:\FaxService`). Then no `SUMATRA_PDF_PATH`
     configuration is needed — the service will find `.\SumatraPDF.exe`
     automatically.
   - **Or** place it anywhere you like (e.g. `C:\Tools\SumatraPDF\`)
     and set `SUMATRA_PDF_PATH` in `.env` to the absolute path of
     `SumatraPDF.exe`.

#### Why this matters under Servy

If `SUMATRA_PDF_PATH` is unset, the service falls back to
`.\SumatraPDF.exe` — resolved relative to the *current working
directory* of the running process. Under Servy that is whatever you set
as `--startupDir` (or the "Working directory" in the GUI), which is
often *not* where you unpacked SumatraPDF. Setting `SUMATRA_PDF_PATH`
to an absolute path — or simply dropping `SumatraPDF.exe` into that
startup directory — avoids silent print failures.

Linux ignores this variable entirely.

### Managing the Service

```cmd
servy-cli start   --name="SynergyFax"    :: Start the service
servy-cli stop    --name="SynergyFax"    :: Stop the service
servy-cli restart --name="SynergyFax"    :: Restart the service
servy-cli status  --name="SynergyFax"    :: Check service status
sc.exe start  SynergyFax                  :: Start (any elevated prompt)
sc.exe stop   SynergyFax                  :: Stop  (any elevated prompt)
sc.exe query  SynergyFax                  :: Status (any elevated prompt)
```

You can also manage the service visually through the **Servy Manager**
app (ships with Servy) — it shows live CPU/RAM graphs, stdout/stderr
preview, and lets you browse rotated log files.

View logs via Windows Event Viewer, the Servy Manager app, or by
configuring stdout/stderr redirection in Servy.

## Fax Directory

The fax directory is the folder, relative to `FTP_ROOT`, where every fax
artifact is written: received PDFs and `.recv` files, outbound `.sfc` / `.pdf`
inputs, and the `.jobid` / `q*.sts` / `q*.done` / `q*.fail` status files. The
outbound watcher and the cleanup sweeper both operate on this same directory.

It defaults to `synergyfaxq` and is controlled by two `.env` variables:

| `USE_FAX_DIR`         | `FAX_DIR`             | Directory used                    |
| --------------------- | --------------------- | --------------------------------- |
| unset / `false` / `0` | (ignored)             | `FTP_ROOT/synergyfaxq` (default)  |
| `true` / `1`          | `outbox` or `/outbox` | `FTP_ROOT/outbox`                 |
| `true` / `1`          | empty / unset         | `FTP_ROOT` (no subdirectory)      |

Notes:

- `USE_FAX_DIR` accepts `true` or `1`; anything else (including unset) keeps
  the default. Leaving both variables out of `.env` preserves the original
  behavior exactly.
- The leading separator on `FAX_DIR` is optional — `outbox` and `/outbox` are
  equivalent. Trailing separators are trimmed.
- A value containing `..` is rejected: the service logs
  `Invalid FAX_DIR ...` and exits at startup rather than writing outside
  `FTP_ROOT`.
- The resolved path is logged at startup as `Resolved fax directory: <path>`.
- A non-empty directory is auto-created on first receive via `os.MkdirAll`, so
  you do not need to pre-create it. The outbound watcher retries every 30
  seconds until the directory exists.

## Outbound Sending (`.sfc` Handoff)

When `PRINT_ONLY_MODE` is `false` (default — the only mode where this
is wired up), the service runs a background watcher over the fax directory
(`FTP_ROOT/synergyfaxq/` by default — see [Fax Directory](#fax-directory)).
It implements a HylaFax-compatible send handoff:

1. A client drops two files into the watched directory:
   - `{jobID}.sfc` — a 2-line text file: line 1 is the destination
     fax number, line 2 is the PDF filename to send.
   - `{pdfFile}.pdf` — the PDF document to fax.
2. The watcher picks the `.sfc` up, writes a `{jobID}.jobid` file
   containing a Hylafax-style numeric job ID, and POSTs the PDF (as
   multipart form data) to `SEND_WEBHOOK_URL` with HTTP Basic Auth
   using `SEND_WEBHOOK_USERNAME` / `SEND_WEBHOOK_PASSWORD`.
   `FAX_NUMBER` is sent as the caller ID.
3. The upstream fax service is expected to call back to
   `POST /fax-notify` with the job's eventual status.
4. On success the service writes `q{jobID}.sts` and `q{jobID}.done`,
   and removes the `.sfc` and `.pdf`. On failure it writes
   `q{jobID}.fail` and removes the input files.

### Failure handling

Every genuine failure records the job and cleans up its inputs, so a failed
submission never leaves an orphaned `.sfc` / `.pdf` behind:

- Any error in `submitFax` (unreadable PDF, malformed request, transport
  error, non-200 response, undecodable JSON, unwritable `.sts`) writes
  `q{jobID}.fail` and removes the `.sfc` and the input `.pdf`.
- A `.sfc` that can't be read, that has fewer than 2 lines, or whose fax
  number / PDF filename is blank, is renamed to `{jobID}.bad` so the watcher
  stops re-processing it on every write. It is kept for debugging and swept
  by `OUTBOUND_RETENTION_HOURS` when that is enabled.
- `POST /fax-notify` for a UUID that isn't in the in-memory job queue
  (unknown job, or a notify that arrives after a restart) writes **no**
  files and logs the UUID. Previously it produced `q.sts` / `q.fail`
  with an empty job ID, which nothing ever cleaned up.

#### PDF not on disk yet

Clients commonly drop the `.sfc` before the `.pdf`. That case is treated as
*not ready*, not as a failure: the service logs
`PDF ... not present yet ...`, writes **no** `.fail`, deletes nothing, and
removes the `.jobid` marker it had just written so the job stays retryable.
It is picked up on the next write of the `.sfc`, or by the startup backlog
scan after a restart. A PDF that exists but can't be read (permissions, for
example) is a genuine failure and does write `.fail`.

### Watcher startup behavior

- If the fax directory doesn't exist at startup, the watcher retries every
  30 seconds instead of giving up permanently.
- Attaching is retried too, and never fatal — a transient `fsnotify` error
  (e.g. a sweeper deleting an entry mid-attach) no longer exits the service.
- Once attached, it scans the directory once for a backlog: `.cmd` files
  are removed, and an `.sfc` is submitted **only** when no sibling
  `{jobID}.jobid` exists. The `.jobid` file is written before the upstream
  POST, so its absence proves the job never reached the fax service and
  resubmitting can't double-send. With `STORE_STATUS_FILES=false` there is
  no `.jobid` marker to test against, so `.sfc` files are left untouched
  and the pending count is logged.
- The backlog scan and the outbound sweeper are serialised, so the sweeper
  can never delete a `.jobid` marker while the scan is deciding whether to
  resubmit.

### Required env vars for outbound

| Variable                | Required | Notes                                             |
| ----------------------- | -------- | ------------------------------------------------- |
| `FTP_ROOT`              | Yes      | Where `.sfc`/`.pdf` files are dropped & status files are written. |
| `USE_FAX_DIR` / `FAX_DIR` | No     | Watched subdirectory under `FTP_ROOT` (default `synergyfaxq`). See [Fax Directory](#fax-directory). |
| `FAX_NUMBER`            | Yes      | Caller-ID sent as `caller_number` on outbound.    |
| `SEND_WEBHOOK_URL`      | Yes      | The upstream fax service endpoint (e.g. `http://provider.example/fax/send`). |
| `SEND_WEBHOOK_USERNAME` | Yes      | HTTP Basic Auth username.                         |
| `SEND_WEBHOOK_PASSWORD` | Yes      | HTTP Basic Auth password.                         |
| `PRINT_ONLY_MODE`       | Yes (must be `false`) | Disables this entire watcher.               |
| `STORE_STATUS_FILES`    | No       | `false` suppresses all status files (see below). Default `true`. |
| `OUTBOUND_RETENTION_HOURS` | No    | Sweeps outbound artifacts. `0` (default) = never. |

### Status file lifecycle

| File                  | When written                                | Content            |
| --------------------- | ------------------------------------------- | ------------------ |
| `{jobID}.jobid`       | After `.sfc` is consumed, before the POST   | Hylafax job ID + `\r` |
| `q{jobID}.sts`        | After upstream POST returns / on notify     | Status code + text |
| `q{jobID}.done`       | On successful completion (notify confirms)  | `\r`               |
| `q{jobID}.fail`       | On any submission failure / failed notify   | `\r`               |
| `{jobID}.bad`         | Malformed / unreadable `.sfc` is quarantined | original content  |

#### `STORE_STATUS_FILES`

Set `STORE_STATUS_FILES=false` to write **none** of `.jobid`, `q*.sts`,
`q*.done`, `q*.fail`. Downstream pollers of those files then get nothing —
only PDFs, `.recv` files and client-dropped inputs (`.sfc`, `.cmd`)
appear in the fax directory, so the inbound retention sweeper plus
`OUTBOUND_RETENTION_HOURS` cover everything that can accumulate. Input
cleanup still happens normally; only the status artifacts are suppressed.

If you want outbound sending on Windows, leave `PRINT_ONLY_MODE=false`
— see the warning at the top of the **PRINT_ONLY_MODE** section.

## HTTP API

The service listens on `PORT` (default `8080`) and exposes two
endpoints. Both expect `Content-Type: application/json`. Webhook
authentication (where used) is HTTP Basic Auth via
`SEND_WEBHOOK_USERNAME` / `SEND_WEBHOOK_PASSWORD`.

### `POST /fax-receive`

Inbound webhook called by the upstream fax service when a fax is
received. The request body is a JSON `FaxReceive` payload (base64-
encoded PDF in the `file_data` field, plus metadata: `uuid`, `cidnum`,
`filename`, etc.).

Behavior:
- Saves the PDF to the fax directory —
  `FTP_ROOT/synergyfaxq/{baseName}{timestamp}.pdf` by default (see
  [Fax Directory](#fax-directory)) — auto-creating the subdirectory.
- If `PRINT_ONLY_MODE=false`: also writes a `.recv` metadata file
  alongside the PDF (see [`.recv` file format](#recv-file-format)).
- If `PRINT_ONLY_MODE=true`: prints the PDF via SumatraPDF instead
  of writing `.recv`.
- Returns `200 OK` on success, `4xx`/`5xx` on validation or I/O errors.

### `POST /fax-notify`

Inbound webhook called by the upstream fax service when an outbound
fax's status changes. The request body is a JSON `WebhookPayload`
containing a `fax_job_results.results` map (keyed by job UUID, with
`status`, `result.success`, etc.) and a top-level `fax_job.calluuid`.

Behavior:
- Updates the in-memory job record (`LastStatus`, `LastUpdatedAt`).
- On success: writes `q{jobID}.sts` + `q{jobID}.done`, removes the
  original `.sfc` and `.pdf`.
- On failure: writes `q{jobID}.sts` + `q{jobID}.fail`, removes the
  original `.sfc` and `.pdf`.
- For a UUID that matches no queued outbound job (unknown job, or a
  notify that arrives after a restart — the queue is in-memory only):
  writes nothing and logs the UUID.
- Writes no status files at all when `STORE_STATUS_FILES=false`.

This endpoint is a **no-op** when `PRINT_ONLY_MODE=true` because the
outbound watcher that creates the job records isn't running.

## Fax Retention / Cleanup

Two independent sweepers run over the fax directory
(`FTP_ROOT/synergyfaxq/` by default — see [Fax Directory](#fax-directory)):

| Sweeper | Covers | Controlled by | Default |
| ------- | ------ | ------------- | ------- |
| Inbound | `.pdf`, `.recv` (received faxes) | `FAX_RETENTION_HOURS` | `24` hours |
| Outbound | `.sfc`, `.cmd`, `.jobid`, `q*.sts`, `q*.done`, `q*.fail`, `*.bad` | `OUTBOUND_RETENTION_HOURS` | `0` (disabled) |

Both run once on startup and then every `FAX_CLEANUP_INTERVAL_MINUTES`,
and both delete by modification time (`mtime`).

The outbound sweeper **skips files belonging to jobs still waiting for their
`/fax-notify` callback** — `q{jobID}.sts` / `.done` / `.fail` and the
`{jobID}.jobid` marker — so an in-flight job never loses its status files
mid-flight, and a restart can't mistake it for an unsubmitted one.

> ⚠️ `OUTBOUND_RETENTION_HOURS` defaults to `0` (never sweep) because
> downstream tools poll the status files. If you enable it, set a window
> **longer than your pollers' read interval**, or they will miss statuses.
> If nothing polls them, either set `STORE_STATUS_FILES=false` (no status
> artifacts are created at all) or enable a retention window.

### Configuration

| Variable                     | Default | Notes                                                              |
| ---------------------------- | ------- | ------------------------------------------------------------------ |
| `FAX_RETENTION_HOURS`        | `24`    | Inbound `.pdf` / `.recv` older than this are deleted. Set to `0` to disable entirely. |
| `OUTBOUND_RETENTION_HOURS`   | `0`     | Outbound artifacts older than this are deleted. `0` = disabled.    |
| `FAX_CLEANUP_INTERVAL_MINUTES` | `60`  | How often both sweepers run (and once on startup).                  |
| `STORE_STATUS_FILES`         | `true`  | `false` means no outbound status files exist to retain.            |

### How the timer relates to printing

The sweeper uses each file's modification time (`mtime`):

- **`PRINT_ONLY_MODE=false`** — file mtime is the **receipt time**
  (when the PDF was written). Retention is "keep for 24h after
  receipt".
- **`PRINT_ONLY_MODE=true`** — after a **successful** SumatraPDF
  print, the service updates the file's mtime to the print time via
  `os.Chtimes`. Retention is therefore "keep for 24h after print".
  - **Failed prints keep the original mtime** and survive for the
    full retention window, giving you a longer tail to debug/retry
    from disk before they're deleted.

### Notes & caveats

- Locked files (currently being printed, or being read by a downstream
  tool that opened the `.recv`) fail to delete silently and are
  retried on the next sweep — there's no separate retry queue.
- `FAX_RETENTION_HOURS=0` disables the inbound sweeper entirely; received
  PDFs will then accumulate forever (a warning is logged on startup).
- `OUTBOUND_RETENTION_HOURS=0` (the default) disables the outbound
  sweeper; `.sfc`, `.cmd`, `.jobid`, `q*.sts`, `q*.done`, `q*.fail` and
  `*.bad` then accumulate forever (a warning is logged on startup).
- The sweepers do not look at file content — they only use mtime. If you
  manually touch/rewrite a file and want it retained, set its mtime back
  manually.
- The retention clock is wall-clock based, not based on the receipt
  notification — clock skew on the fax server affects deletion timing.

## Publishing a Release

Push a `v*` tag and GitHub Actions builds the Windows and
Linux (64-bit x86) packages and publishes them:
```bash
git tag v1.0.0
git push origin v1.0.0
```
Or do it in the browser: **Releases → Draft a new release**, create a new
`v*` tag and publish; the packages are attached a few minutes later. Tags with a
hyphen pushed from git (e.g. `v1.1.0-rc1`) are published as pre-releases.

Pushes to `master` and pull requests also build the packages, available under
**Artifacts** on the workflow run, without publishing a release.

## Accessing the Services

- **Main Fax Service:** `http://<SERVER_IP>:8080` (default port, configurable via `PORT` env var)
- **SFTPGo Web Interface:** Accessible at `http://<SERVER_IP>:8081`
- **FTP:** Port 21 (for SFTPGo file transfers)

## Troubleshooting

- Verify that your `.env` file is correctly configured.
- **Linux service logs:**
  ```bash
  sudo journalctl -u synergymattersfax -f
  ```
- **Docker Compose logs:**
  ```bash
  sudo docker compose logs
  ```
- **Windows service logs (Servy):** use the Servy Manager app's
  "Console" tab for live stdout/stderr preview, or read the configured
  log files (set under Servy → Process → Log output in the GUI).
  Falls back to Windows Event Viewer → Windows Logs → Application.
- **"PDF printed but not deleted after retention"** — the cleanup
  sweeper only touches files older than `FAX_RETENTION_HOURS`. Watch
  the service log for `Cleanup: removed ...` to confirm it's running.
- **"PRINT_ONLY_MODE=true on Linux"** — expected to be a no-op
  (powershell shell-out fails, failure is logged). Leave it `false`
  on Linux.
- **"`.sfc` file sits in the watched directory forever"** — almost
  always means `PRINT_ONLY_MODE=true`. The watcher is intentionally
  not started in that mode. See the warning at the top of the
  **PRINT_ONLY_MODE** section.
- **"SumatraPDF print fails silently"** — check the service log for
  `SumatraPDF print failed: <reason>`. Most common cause is
  `PRINTER_NAME` not matching exactly (case-sensitive on Windows), or
  `SUMATRA_PDF_PATH` pointing at a path the service can't read.
- **"Faxes land in the wrong folder"** — check the `Resolved fax directory:`
  line in the startup log. `USE_FAX_DIR=true` with an empty `FAX_DIR` writes
  straight into `FTP_ROOT`; `USE_FAX_DIR` unset/false always uses
  `FTP_ROOT/synergyfaxq`. See [Fax Directory](#fax-directory).
- **"Service exits at startup with `Invalid FAX_DIR`"** — `FAX_DIR` contains a
  `..` segment, which is rejected so the service can't write outside
  `FTP_ROOT`. Use a plain subdirectory name.
- **"No `.jobid` / `q*.sts` / `q*.done` / `q*.fail` files appear"** —
  `STORE_STATUS_FILES=false`. Set it to `true` (or remove it) if downstream
  tools poll those files.
- **"Outbound status files pile up forever"** — `OUTBOUND_RETENTION_HOURS=0`
  (the default) keeps them indefinitely so pollers don't miss statuses. Set a
  window longer than your pollers' read interval, or set
  `STORE_STATUS_FILES=false` if nothing polls them.
- **"`.bad` files appear in the fax directory"** — an `.sfc` was unreadable or
  had fewer than 2 lines and was quarantined so the watcher stops
  re-processing it. Inspect the contents, and let `OUTBOUND_RETENTION_HOURS`
  sweep them.
- **"A leftover `.sfc` wasn't sent after a restart"** — the startup backlog
  scan only submits `.sfc` files with no sibling `{jobID}.jobid` (proof they
  never reached the fax service). With `STORE_STATUS_FILES=false` there's no
  marker to test, so leftovers are left alone and only logged.
- **"Notify produced no status files"** — the UUID didn't match any queued
  outbound job (unknown job, or a notify that arrived after a restart; the
  queue is in-memory only). The service logs
  `Notify for job ... does not match any queued outbound job`.
- **"SFTPGo user can't see files"** — confirm each user's root
  directory in the SFTPGo admin UI is set to
  `/srv/sftpgo/synergyfax_ftp` (matches the `docker-compose.yml`
  bind mount).

## License

Refer to the [LICENSE](LICENSE) file for details.
