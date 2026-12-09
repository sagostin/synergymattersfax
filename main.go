package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/ioutil"
	"log"
	"mime/multipart"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/google/uuid"
	"github.com/joho/godotenv"
	"github.com/kataras/iris/v12"
)

const (
	defaultFaxDir = "/synergyfaxq"
	JobIDPrefix   = ""
)

// FaxDir is the subdirectory for fax files, relative to FTP_ROOT. It
// defaults to /synergyfaxq and is resolved once at startup from
// USE_FAX_DIR / FAX_DIR (see main). An empty value means files are
// written directly to FTP_ROOT.
var FaxDir = defaultFaxDir

// storeStatusFiles controls whether the outbound status artifacts
// (.jobid, q*.sts, q*.done, q*.fail) are written at all. Defaults to true
// and is resolved once at startup from STORE_STATUS_FILES. When false,
// nothing but PDFs, .recv files and client-dropped inputs (.sfc, .cmd)
// ever appear in the fax directory, so downstream pollers of the status
// files get nothing.
var storeStatusFiles = true

// errPdfNotReady is returned by submitFax when the PDF named by the .sfc
// file is not on disk yet. Clients commonly drop the .sfc before the .pdf,
// so this case must not fail or delete the job.
var errPdfNotReady = errors.New("pdf not present yet")

// faxDirMu serialises the outbound sweeper against the startup backlog
// scan. The backlog scan uses a sibling {jobID}.jobid file as proof that a
// job was already submitted; without this lock the sweeper could delete
// that marker while the scan is deciding, and the job would be resubmitted.
var faxDirMu sync.Mutex

// faxDirPath joins the resolved fax directory with name.
func faxDirPath(name string) string {
	return filepath.Join(os.Getenv("FTP_ROOT")+FaxDir, name)
}

// writeStatusFile writes a status artifact, unless STORE_STATUS_FILES is
// disabled. Returns nil (no-op) when disabled.
func writeStatusFile(name, content string) error {
	if !storeStatusFiles {
		return nil
	}
	return createFile(faxDirPath(name), content)
}

// normalizeFaxDir turns a raw FAX_DIR value into the form that gets
// appended to FTP_ROOT: either "" (write directly to FTP_ROOT) or
// "/subdir" with a single leading separator and no trailing one.
func normalizeFaxDir(v string) string {
	v = strings.TrimSpace(v)
	v = strings.TrimRight(v, `/\`)
	if v == "" {
		return ""
	}
	if strings.Contains(v, "..") {
		log.Fatalf("Invalid FAX_DIR %q: path traversal segments are not allowed", v)
	}
	if !strings.HasPrefix(v, "/") {
		v = "/" + v
	}
	return v
}

// --- Approach 1: Using part of the UUID ---

// getJobIdFromUUID extracts the last section of a UUID string,
// converts it from hex, and returns a number in the range 1 to 32000.
func getJobIdFromUUID(uuidStr string) (int, error) {
	parts := strings.Split(uuidStr, "-")
	if len(parts) == 0 {
		return 0, errors.New("invalid uuid format")
	}
	lastPart := parts[len(parts)-1]
	// Convert the last section from hex to an integer.
	num, err := strconv.ParseInt(lastPart, 16, 64)
	if err != nil {
		return 0, err
	}
	// Calculate jobId as modulo 32000. If the result is zero, set to 1.
	jobId := int(num % 32000)
	if jobId == 0 {
		jobId = 1
	}
	return jobId, nil
}

// --- Approach 2: Global Counter with Reset ---

var (
	jobCounter = 0
	jobMutex   sync.Mutex
)

// getNextJobId returns a new job id by incrementing a global counter.
// It resets to 1 if the counter exceeds 32000.
func getNextJobId() int {
	jobMutex.Lock()
	defer jobMutex.Unlock()
	jobCounter++
	if jobCounter >= 32000 {
		jobCounter = 1
	}
	return jobCounter
}

// -------------------------------------
// IN-MEMORY TRACKING STRUCTURES
// -------------------------------------

// FaxJobRecord tracks a fax job (sent or received).
type FaxJobRecord struct {
	ReceivedUUID  string    // For received faxes
	CallUUID      string    // Unique key (from payload) used to correlate notifications
	HylafaxJobID  string    // Generated Hylafax job ID (e.g. "fax1234")
	PdfPath       string    // Local path of saved PDF file
	RecvPath      string    // Local path of created .recv file
	LastStatus    string    // Status (e.g. "received", "sent", "completed", "failed", etc.)
	ReceivedAt    time.Time // When the fax was received/submitted
	LastUpdatedAt time.Time // Last update time
}

// Global map to track received and sent faxes by a unique key (here CallUUID)
var (
	faxRecords      = make(map[string]*FaxJobRecord)
	faxRecordsMutex sync.Mutex
)

// Global job queue for sent faxes.
// For sending, we can map the Synergy fax job ID (e.g. derived from an SFC filename) to the Hylafax job ID.
var jobQueue = struct {
	sync.Mutex
	entries map[string]jobQ // synergyJobID -> hylafaxJobID
}{entries: make(map[string]jobQ)}

type WebhookPayload struct {
	FaxJobResults FaxJobResults `json:"fax_job_results"`
	FileData      string        `json:"file_data"`
}

type FaxJobResults struct {
	Results map[string]FaxJob `json:"results"`
	FaxJob  FaxJob            `json:"fax_job"`
}

type FaxJob struct {
	UUID          string        `json:"uuid"`
	CallUUID      string        `json:"call_uuid"`
	SrcTenantID   int           `json:"src_tenant_id"`
	DstTenantID   int           `json:"dst_tenant_id"`
	Number        string        `json:"number"`
	CIDNum        string        `json:"cidnum"`
	CIDName       string        `json:"cidname"`
	Filename      string        `json:"filename"`
	Ident         string        `json:"ident"`
	Header        string        `json:"header"`
	Endpoints     []Endpoint    `json:"endpoints"`
	Result        FaxResult     `json:"result"`
	FaxSourceInfo FaxSourceInfo `json:"fax_source_info"`
	Status        string        `json:"status"`
	TotDials      int           `json:"totdials"`
	NDials        int           `json:"ndials"`
	TotTries      int           `json:"tottries"`
	Ts            string        `json:"ts"`
}

type FaxReceive struct {
	UUID          string        `json:"uuid"`
	CallUUID      string        `json:"call_uuid"`
	SrcTenantID   int           `json:"src_tenant_id"`
	DstTenantID   int           `json:"dst_tenant_id"`
	Number        string        `json:"number"`
	CIDNum        string        `json:"cidnum"`
	CIDName       string        `json:"cidname"`
	Filename      string        `json:"filename"`
	Ident         string        `json:"ident"`
	Header        string        `json:"header"`
	Result        FaxResult     `json:"result"`
	FaxSourceInfo FaxSourceInfo `json:"fax_source_info"`
	Status        string        `json:"status"`
	TotDials      int           `json:"totdials"`
	NDials        int           `json:"ndials"`
	TotTries      int           `json:"tottries"`
	Ts            string        `json:"ts"`
	FileData      string        `json:"file_data"`
}

type Endpoint struct {
	ID           int    `json:"id"`
	Type         string `json:"type"`
	TypeID       int    `json:"type_id"`
	EndpointType string `json:"endpoint_type"`
	Endpoint     string `json:"endpoint"`
	Priority     int    `json:"priority"`
}

type FaxResult struct {
	UUID       string `json:"uuid"`
	StartTs    string `json:"start_ts"`
	EndTs      string `json:"end_ts"`
	Success    bool   `json:"success"`
	ResultCode int    `json:"result_code"`
	ResultText string `json:"result_text"`
}

type FaxSourceInfo struct {
	Timestamp  string `json:"timestamp"`
	SourceType string `json:"source_type"`
	Source     string `json:"source"`
	SourceID   string `json:"source_id"`
}

// -------------------------------------
// MAIN FUNCTION
// -------------------------------------

func main() {
	// Load env variables.
	if err := godotenv.Load(); err != nil {
		log.Println("No .env file found; proceeding with defaults")
	}

	getEnvBool := func(key string, defaultVal bool) bool {
		val := os.Getenv(key)
		if val == "" {
			return defaultVal
		}
		return val == "true" || val == "1"
	}

	// Fax directory: defaults to /synergyfaxq. Set USE_FAX_DIR=true plus
	// FAX_DIR=<subdir> to override; an empty FAX_DIR with USE_FAX_DIR=true
	// writes directly into FTP_ROOT. Resolved before any handler or
	// background goroutine reads FaxDir.
	if getEnvBool("USE_FAX_DIR", false) {
		FaxDir = normalizeFaxDir(os.Getenv("FAX_DIR"))
		log.Printf("Fax directory override enabled (USE_FAX_DIR=true), FAX_DIR=%q", os.Getenv("FAX_DIR"))
	} else {
		log.Printf("Fax directory override disabled (USE_FAX_DIR unset/false); using default %s", defaultFaxDir)
	}
	log.Printf("Resolved fax directory: %s", os.Getenv("FTP_ROOT")+FaxDir)

	// Outbound status artifacts (.jobid, q*.sts, q*.done, q*.fail) are
	// written by default. Set STORE_STATUS_FILES=false to suppress them
	// entirely — nothing but PDFs, .recv files and client-dropped inputs
	// then appear in the fax directory.
	storeStatusFiles = getEnvBool("STORE_STATUS_FILES", true)
	if storeStatusFiles {
		log.Printf("Outbound status files enabled (STORE_STATUS_FILES unset/true)")
	} else {
		log.Printf("Outbound status files disabled (STORE_STATUS_FILES=false); .jobid/.sts/.done/.fail will not be written")
	}

	// Timezone for .recv timestamps. Checked here so a bad value fails at
	// startup rather than when a fax arrives.
	faxTimezone := strings.TrimSpace(os.Getenv("FAX_TIMEZONE"))
	if faxTimezone == "" {
		faxTimezone = "America/Vancouver"
	}
	faxLocation, err := time.LoadLocation(faxTimezone)
	if err != nil {
		log.Fatalf("Invalid FAX_TIMEZONE %q (use a name like America/Toronto, or Local): %v", faxTimezone, err)
	}

	// Shut down receiving lines when killed
	sigchan := make(chan os.Signal, 1)
	signal.Notify(sigchan, syscall.SIGTERM, syscall.SIGINT)

	// Start background FTP server and folder watcher.
	/*go startFtp()
	go watchFaxFolder(os.Getenv("FTP_ROOT") + FaxDir)*/
	// Optionally, you can start monitors for .done or .sts files:
	// go monitorDoneFiles(os.Getenv("FTP_ROOT") + FaxDir)
	// go monitorStatusFiles(os.Getenv("FTP_ROOT") + FaxDir)

	app := iris.New()

	// -----------------------------
	// RECEIVING FAXES
	// -----------------------------
	// This endpoint is called when a fax is received.
	app.Post("/fax-receive", func(ctx iris.Context) {
		var fax FaxReceive
		if err := ctx.ReadJSON(&fax); err != nil {
			ctx.StatusCode(iris.StatusBadRequest)
			ctx.JSON(iris.Map{"error": err.Error()})
			return
		}

		// Decode the incoming base64-encoded file data (actual PDF data).
		pdfBytes, err := base64.StdEncoding.DecodeString(fax.FileData)
		if err != nil {
			ctx.StatusCode(iris.StatusBadRequest)
			ctx.JSON(iris.Map{"error": "failed to decode file_data: " + err.Error()})
			return
		}

		// hylafaxJobID := generateJobID()

		uuidParts := strings.Split(fax.UUID, "-")
		if len(uuidParts) == 0 {
			// handle error: invalid UUID format
		}
		baseName := uuidParts[len(uuidParts)-1]

		t := time.Now()
		fileTimestamp := t.Format("20060102150405")

		// Change the file extension to .pdf even if fax.Filename ends with .tiff.
		pdfName := "{" + baseName + "}" + fileTimestamp
		pdfLocalPath := filepath.Join(os.Getenv("FTP_ROOT")+FaxDir, pdfName+".pdf")

		if err := os.MkdirAll(filepath.Dir(pdfLocalPath), 0755); err != nil {
			ctx.StatusCode(iris.StatusInternalServerError)
			ctx.JSON(iris.Map{"error": "failed to create local directory: " + err.Error()})
			return
		}
		if err := ioutil.WriteFile(pdfLocalPath, pdfBytes, 0644); err != nil {
			ctx.StatusCode(iris.StatusInternalServerError)
			ctx.JSON(iris.Map{"error": "failed to write PDF file: " + err.Error()})
			return
		}
		log.Printf("Saved PDF file to: %s", pdfLocalPath)

		if getEnvBool("PRINT_ONLY_MODE", false) {
			if err := printPdfWithSumatraPDF(pdfLocalPath); err != nil {
				log.Printf("SumatraPDF print failed: %v", err)
			} else {
				// Successful print: reset mtime so the cleanup sweeper
				// counts retention from "after print" rather than from
				// receipt. Failed prints keep their original mtime and
				// therefore survive longer for debugging/retry.
				now := time.Now()
				if err := os.Chtimes(pdfLocalPath, now, now); err != nil {
					log.Printf("Failed to update mtime after print: %v", err)
				}
			}
		} else {
			recvTime := time.Now().In(faxLocation).Format("01/02/06 15:04")

			recvFilename := pdfName + ".recv"
			recvLocalPath := filepath.Join(os.Getenv("FTP_ROOT")+FaxDir, recvFilename)
			recvContent := fmt.Sprintf("%s\n%s\n%s\n%s\n",
				recvTime,
				"ttyS0",
				pdfName,
				fax.CIDNum,
			)
			if err := ioutil.WriteFile(recvLocalPath, []byte(recvContent), 0644); err != nil {
				ctx.StatusCode(iris.StatusInternalServerError)
				ctx.JSON(iris.Map{"error": "failed to write recv file: " + err.Error()})
				return
			}
			log.Printf("Created recv file: %s", recvLocalPath)
		}

		ctx.StatusCode(iris.StatusOK)
	})

	// -----------------------------
	// NOTIFICATION ENDPOINT
	// -----------------------------
	// This endpoint is called by the fax-notify system when the status of a fax (sent or received)
	// is updated. Use the CallUUID (or similar unique identifier) to match the notification
	// to an existing fax record.
	// In your /fax-notify endpoint, after updating the in-memory records:
	app.Post("/fax-notify", func(ctx iris.Context) {
		var payload WebhookPayload
		if err := ctx.ReadJSON(&payload); err != nil {
			ctx.StatusCode(iris.StatusBadRequest)
			ctx.JSON(iris.Map{"error": err.Error()})
			return
		}

		// Process each fax job from the notify payload.
		for key, job := range payload.FaxJobResults.Results {
			faxRecordsMutex.Lock()
			if record, exists := faxRecords[job.UUID]; exists {
				record.LastStatus = job.Status
				record.LastUpdatedAt = time.Now()
				log.Printf("Updated fax job %s: new status %s", key, job.Status)
			} else {
				log.Printf("No record found for fax job with UUID: %s", job.UUID)
			}
			faxRecordsMutex.Unlock()

			// For outbound faxes, check if this notify corresponds to a job in our jobQueue.
			matched := false
			success := false
			var jobQq jobQ

			jobQueue.Lock()
			for jobUUID, jobQf := range jobQueue.entries {
				// Assuming that you can correlate based on the fax UUID or CallUUID,
				// here we check if the notify's UUID matches.
				if job.UUID == jobUUID { // Adjust matching logic as needed.
					matched = true
					jobQq = jobQf

					// Based on the notify result, create .done or .fail.
					if job.Result.Success {
						success = true

						// Remove job from queue since we've processed it.
						delete(jobQueue.entries, jobUUID)
						break
					}
				}
			}

			switch {
			case !matched:
				// Nothing to correlate against (unknown UUID, or a notify that
				// arrived after a restart — jobQueue is in-memory only). Write
				// nothing: previously this produced q.sts / q.fail files with an
				// empty job ID that nothing ever cleaned up.
				log.Printf("Notify for job %s does not match any queued outbound job; no status files written", job.UUID)
			case success:
				log.Printf("Notify indicates fax completed for job %s", job.UUID)
				createStsFile(jobQq.hylaJobID, "7", "0", "0", "success")
				writeStatusFile(fmt.Sprintf("q%s.done", jobQq.hylaJobID), "\r")
				os.Remove(jobQq.sfcPath)
				os.Remove(jobQq.pdfPath)
			default:
				log.Printf("Notify indicates fax failed for job %s", job.UUID)
				createStsFile(jobQq.hylaJobID, "3", "0", "0", "failed")
				writeStatusFile(fmt.Sprintf("q%s.fail", jobQq.hylaJobID), "\r")
				os.Remove(jobQq.sfcPath)
				os.Remove(jobQq.pdfPath)
			}

			jobQueue.Unlock()
		}

		// Also update the overall FaxJob status if present.
		overall := payload.FaxJobResults.FaxJob
		faxRecordsMutex.Lock()
		if record, exists := faxRecords[overall.CallUUID]; exists {
			record.LastStatus = overall.Status
			record.LastUpdatedAt = time.Now()
			log.Printf("Updated overall fax job with CallUUID %s: new status %s", overall.CallUUID, overall.Status)
		}
		faxRecordsMutex.Unlock()

		ctx.StatusCode(iris.StatusOK)
	})

	printOnlyMode := getEnvBool("PRINT_ONLY_MODE", false)
	if !printOnlyMode {
		go watchFaxFolder(os.Getenv("FTP_ROOT") + FaxDir)
	}

	// Background cleanup of old received faxes. Controlled by
	// FAX_RETENTION_HOURS (default 24) and FAX_CLEANUP_INTERVAL_MINUTES
	// (default 60). Set FAX_RETENTION_HOURS=0 to disable.
	retentionHours := 24
	if v := os.Getenv("FAX_RETENTION_HOURS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			retentionHours = n
		}
	}
	cleanupIntervalMin := 60
	if v := os.Getenv("FAX_CLEANUP_INTERVAL_MINUTES"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			cleanupIntervalMin = n
		}
	}
	if retentionHours > 0 {
		go cleanupOldFaxes(
			os.Getenv("FTP_ROOT")+FaxDir,
			time.Duration(retentionHours)*time.Hour,
			time.Duration(cleanupIntervalMin)*time.Minute,
		)
	} else {
		log.Printf("Fax cleanup disabled (FAX_RETENTION_HOURS=0); received PDFs will accumulate indefinitely")
	}

	// Background cleanup of outbound artifacts (.sfc, .cmd, .jobid,
	// q*.sts, q*.done, q*.fail, *.bad). Controlled by
	// OUTBOUND_RETENTION_HOURS (default 0 = disabled) and the same
	// FAX_CLEANUP_INTERVAL_MINUTES. Disabled by default so downstream
	// pollers of the status files keep them indefinitely; set it to a
	// window longer than your pollers' read interval.
	outboundRetentionHours := 0
	if v := os.Getenv("OUTBOUND_RETENTION_HOURS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			outboundRetentionHours = n
		}
	}
	if outboundRetentionHours > 0 {
		go cleanupOldFiles(
			os.Getenv("FTP_ROOT")+FaxDir,
			time.Duration(outboundRetentionHours)*time.Hour,
			time.Duration(cleanupIntervalMin)*time.Minute,
			isOutboundArtifact,
			inFlightJobFile,
			" (outbound)",
			&faxDirMu,
		)
	} else {
		log.Printf("Outbound cleanup disabled (OUTBOUND_RETENTION_HOURS=0); .sfc/.cmd/.jobid/q*.sts/q*.done/q*.fail/*.bad will accumulate indefinitely")
	}

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	app.Listen(":" + port)
	select {
	case sig := <-sigchan:
		fmt.Print("Received ", sig, ", killing all channels")
		time.Sleep(3 * time.Second)
		//logger.Logger.Print("Terminating")
		os.Exit(0)
	}
}

func printPdfWithSumatraPDF(pdfPath string) error {
	sumatraPath := os.Getenv("SUMATRA_PDF_PATH")
	if sumatraPath == "" {
		sumatraPath = ".\\SumatraPDF.exe"
	}
	printerName := os.Getenv("PRINTER_NAME")
	if printerName == "" {
		return fmt.Errorf("PRINTER_NAME environment variable is not set")
	}
	cmd := exec.Command("powershell", "-Command",
		fmt.Sprintf(`%s -print-settings simplex,fit,monochrome -print-to "%s" "%s"`, sumatraPath, printerName, pdfPath))
	return cmd.Run()
}

func createStsFile(jobID, state, npages, totpages, status string) error {
	if !storeStatusFiles {
		return nil
	}
	stsFilePath := faxDirPath(fmt.Sprintf("q%s.sts", jobID))

	// Open (or create) the file in read-write mode.
	file, err := os.OpenFile(stsFilePath, os.O_RDWR|os.O_CREATE, 0660)
	if err != nil {
		return fmt.Errorf("error opening .sts file: %w", err)
	}
	defer file.Close()

	// Read current file contents.
	content, err := ioutil.ReadAll(file)
	if err != nil {
		return fmt.Errorf("error reading .sts file: %w", err)
	}

	// Split the file content into lines.
	lines := strings.Split(string(content), "\n")

	// We'll update the known keys and mark which ones we've seen.
	keysFound := map[string]bool{
		"state":    false,
		"npages":   false,
		"totpages": false,
		"status":   false,
	}

	// Update lines that start with our keys.
	for i, line := range lines {
		if strings.HasPrefix(line, "state:") {
			lines[i] = "state:" + state
			keysFound["state"] = true
		} else if strings.HasPrefix(line, "npages:") {
			lines[i] = "npages:" + npages
			keysFound["npages"] = true
		} else if strings.HasPrefix(line, "totpages:") {
			lines[i] = "totpages:" + totpages
			keysFound["totpages"] = true
		} else if strings.HasPrefix(line, "status:") {
			lines[i] = "status:" + status
			keysFound["status"] = true
		}
	}

	// Append lines for any keys that weren't found.
	if !keysFound["state"] {
		lines = append(lines, "state:"+state)
	}
	if !keysFound["npages"] {
		lines = append(lines, "npages:"+npages)
	}
	if !keysFound["totpages"] {
		lines = append(lines, "totpages:"+totpages)
	}
	if !keysFound["status"] {
		lines = append(lines, "status:"+status)
	}

	newContent := strings.Join(lines, "\n")

	// Seek to the beginning and truncate the file.
	if _, err := file.Seek(0, 0); err != nil {
		return fmt.Errorf("error seeking in .sts file: %w", err)
	}
	if err := file.Truncate(0); err != nil {
		return fmt.Errorf("error truncating .sts file: %w", err)
	}

	// Write the updated content back to the file.
	if _, err := file.WriteString(newContent); err != nil {
		return fmt.Errorf("error writing to .sts file: %w", err)
	}
	if err := file.Sync(); err != nil {
		return fmt.Errorf("error syncing .sts file: %w", err)
	}

	log.Printf(".sts file updated: %s", stsFilePath)
	return nil
}

// watchRetryInterval is how often the watcher re-checks for a fax
// directory that does not exist yet.
const watchRetryInterval = 30 * time.Second

// attachWatcher creates an fsnotify watcher on dir, retrying until it
// succeeds. Attaching is done under faxDirMu so a sweeper cannot delete
// entries mid-attach (on kqueue-backed fsnotify that surfaces as an lstat
// error and used to be fatal). A failure is never fatal: the service keeps
// running and retries.
func attachWatcher(dir string) *fsnotify.Watcher {
	for {
		watcher, err := fsnotify.NewWatcher()
		if err != nil {
			log.Printf("Error creating watcher: %v; retrying in %s", err, watchRetryInterval)
			time.Sleep(watchRetryInterval)
			continue
		}

		faxDirMu.Lock()
		err = watcher.Add(dir)
		faxDirMu.Unlock()

		if err != nil {
			watcher.Close()
			log.Printf("Error adding directory to watcher: %v; retrying in %s", err, watchRetryInterval)
			time.Sleep(watchRetryInterval)
			continue
		}
		return watcher
	}
}

func watchFaxFolder(dir string) {
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		log.Printf("Directory does not exist yet, retrying every %s: %s", watchRetryInterval, dir)
		for {
			time.Sleep(watchRetryInterval)
			if _, err := os.Stat(dir); err == nil {
				break
			}
		}
		log.Printf("Directory now exists: %s", dir)
	}

	watcher := attachWatcher(dir)
	defer watcher.Close()

	log.Printf("Watching directory: %s", dir)

	processBacklog(dir)

	for {
		select {
		case event, ok := <-watcher.Events:
			if !ok {
				return
			}
			if event.Op&(fsnotify.Create|fsnotify.Write) != 0 {
				processFile(event.Name)
			}
		case err, ok := <-watcher.Errors:
			if !ok {
				return
			}
			log.Printf("Watcher error: %v", err)
		}
	}
}

// processBacklog handles files that were already in the fax directory when
// the watcher attached (e.g. dropped while the service was down, or before
// the directory existed). .cmd files are always removed. An .sfc is only
// submitted when no sibling {jobID}.jobid exists: the .jobid file is
// written before the upstream POST, so its absence proves the job never
// reached the fax service and resubmitting cannot double-send. With
// STORE_STATUS_FILES disabled there is no .jobid marker to test against,
// so .sfc files are left untouched.
func processBacklog(dir string) {
	faxDirMu.Lock()
	defer faxDirMu.Unlock()

	entries, err := os.ReadDir(dir)
	if err != nil {
		log.Printf("Backlog: failed to read directory %s: %v", dir, err)
		return
	}

	pendingSfc := 0
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		ext := strings.ToLower(filepath.Ext(name))
		switch ext {
		case ".cmd":
			log.Printf("Backlog: removing .cmd file: %s", filepath.Join(dir, name))
			os.Remove(filepath.Join(dir, name))
		case ".sfc":
			if !storeStatusFiles {
				pendingSfc++
				continue
			}
			jobID := strings.TrimSuffix(name, filepath.Ext(name))
			if _, err := os.Stat(filepath.Join(dir, jobID+".jobid")); err == nil {
				log.Printf("Backlog: skipping %s (%s.jobid exists, so this job was already submitted)", name, jobID)
				continue
			}
			log.Printf("Backlog: processing previously unprocessed .sfc file: %s", name)
			processFile(filepath.Join(dir, name))
		}
	}

	if pendingSfc > 0 {
		log.Printf("Backlog: left %d .sfc file(s) untouched (STORE_STATUS_FILES=false, so no .jobid marker exists to prove they were never submitted)", pendingSfc)
	}
}

func processFile(filePath string) {
	ext := strings.ToLower(filepath.Ext(filePath))
	if ext != ".sfc" && ext != ".cmd" {
		return
	}
	if _, err := os.Stat(filePath); os.IsNotExist(err) {
		return
	}
	switch ext {
	case ".sfc":
		handleSfcFile(filePath)
	case ".cmd":
		log.Printf("removing .cmd file: %s", filePath)
		os.Remove(filePath)
	}
}

// quarantineSfcFile renames an .sfc file to .bad so the watcher stops
// re-processing it on every subsequent write event. The file is kept for
// debugging and is swept by OUTBOUND_RETENTION_HOURS when that is enabled.
func quarantineSfcFile(filePath, reason string) {
	badPath := strings.TrimSuffix(filePath, filepath.Ext(filePath)) + ".bad"
	if err := os.Rename(filePath, badPath); err != nil {
		log.Printf("Failed to rename malformed .sfc file (%s) %s -> %s: %v", reason, filePath, badPath, err)
		return
	}
	log.Printf("Renamed malformed .sfc file (%s): %s -> %s", reason, filePath, badPath)
}

func handleSfcFile(filePath string) {
	if _, err := os.Stat(filePath); os.IsNotExist(err) {
		return
	}
	content, err := os.ReadFile(filePath)
	if err != nil {
		log.Printf("Error reading SFC file: %v", err)
		quarantineSfcFile(filePath, "unreadable")
		return
	}
	log.Printf("SFC Content: %s", string(content))

	lines := strings.Split(string(content), "\n")
	if len(lines) < 2 {
		log.Printf("Invalid SFC file format (len = %d): %s - content: %s", len(lines), filePath, string(content))
		quarantineSfcFile(filePath, "invalid format")
		return
	}

	faxNumber := strings.TrimSpace(strings.ReplaceAll(lines[0], "\r", ""))
	pdfFile := strings.TrimSpace(strings.ReplaceAll(lines[1], "\r", ""))
	if faxNumber == "" || pdfFile == "" {
		log.Printf("Invalid SFC file (empty fax number or PDF filename): %s - content: %s", filePath, string(content))
		quarantineSfcFile(filePath, "invalid format")
		return
	}
	log.Printf("SFC file processed: FaxNumber=%s, PDFFile=%s", faxNumber, pdfFile)

	if _, err := submitFax(faxNumber, pdfFile, faxDirPath(pdfFile), filepath.Base(filePath)); err != nil {
		if !errors.Is(err, errPdfNotReady) {
			log.Printf("Unable to send fax: %s", err)
		}
		return
	}
}

// OutboundResponse represents the expected JSON response structure from the PUT request.
type OutboundResponse struct {
	JobUUID string `json:"job_uuid"`
	Message string `json:"message"`
}

// failOutboundJob records a failed outbound submission: writes
// q{hylaJobID}.fail (unless STORE_STATUS_FILES is disabled) and removes the
// .sfc and the input .pdf so they don't linger in the fax directory.
func failOutboundJob(hylaJobID, sfcFileName, pdfFile, reason string) {
	log.Printf("Outbound job %s failed: %s", hylaJobID, reason)
	if err := writeStatusFile(fmt.Sprintf("q%s.fail", hylaJobID), "\r"); err != nil {
		log.Printf("Error creating .fail file: %v", err)
	}
	os.Remove(faxDirPath(sfcFileName))
	os.Remove(faxDirPath(pdfFile))
}

// submitFax sends the fax via an HTTP POST multipart/form-data request and returns the submitted job UUID.
// Every failure path records a .fail file and removes the .sfc and input .pdf.
func submitFax(faxNumber, pdfFile, pdfPath, sfcFileName string) (string, error) {
	jobID := strings.TrimSuffix(sfcFileName, ".sfc")
	hylaJobID := generateJobID() // e.g. "12345678"

	// Create a .jobid file with the generated Hylafax job ID. Written before
	// the POST so the startup backlog scan can tell an unsubmitted .sfc from
	// one that already reached the fax service.
	if err := writeStatusFile(fmt.Sprintf("%s.jobid", jobID), hylaJobID+"\r"); err != nil {
		log.Printf("Error creating .jobid file: %v", err)
		// Continue even if file creation fails.
	}

	fileData, err := os.ReadFile(pdfPath)
	if err != nil {
		if os.IsNotExist(err) {
			// The client may drop the .sfc before the .pdf. Leave both files
			// in place and drop the .jobid marker written above, so the job
			// stays retryable (next write of the .sfc, or the startup
			// backlog scan) instead of being failed and deleted.
			os.Remove(faxDirPath(fmt.Sprintf("%s.jobid", jobID)))
			log.Printf("PDF %s not present yet for %s; leaving the job in place for retry", pdfPath, sfcFileName)
			return "", errPdfNotReady
		}
		log.Printf("Error reading PDF file: %v", err)
		failOutboundJob(hylaJobID, sfcFileName, pdfFile, fmt.Sprintf("cannot read PDF: %v", err))
		return "", err
	}

	// Build the multipart form data.
	var b bytes.Buffer
	writer := multipart.NewWriter(&b)
	// Write form fields.
	if err := writer.WriteField("callee_number", faxNumber); err != nil {
		failOutboundJob(hylaJobID, sfcFileName, pdfFile, fmt.Sprintf("cannot write callee_number: %v", err))
		return "", err
	}
	if err := writer.WriteField("caller_number", os.Getenv("FAX_NUMBER")); err != nil {
		failOutboundJob(hylaJobID, sfcFileName, pdfFile, fmt.Sprintf("cannot write caller_number: %v", err))
		return "", err
	}
	// Create the file field.
	part, err := writer.CreateFormFile("file", pdfFile)
	if err != nil {
		failOutboundJob(hylaJobID, sfcFileName, pdfFile, fmt.Sprintf("cannot create form file: %v", err))
		return "", err
	}
	if _, err := part.Write(fileData); err != nil {
		failOutboundJob(hylaJobID, sfcFileName, pdfFile, fmt.Sprintf("cannot write file data: %v", err))
		return "", err
	}
	writer.Close()

	// Construct the POST request URL (no query parameters needed now).
	postURL := os.Getenv("SEND_WEBHOOK_URL")
	req, err := http.NewRequest("POST", postURL, &b)
	if err != nil {
		failOutboundJob(hylaJobID, sfcFileName, pdfFile, fmt.Sprintf("cannot create POST request: %v", err))
		return "", err
	}
	// Set Basic Auth using credentials from environment variables.
	req.SetBasicAuth(os.Getenv("SEND_WEBHOOK_USERNAME"), os.Getenv("SEND_WEBHOOK_PASSWORD"))
	req.Header.Set("Content-Type", writer.FormDataContentType())

	client := &http.Client{}
	resp, err := client.Do(req)
	if err != nil {
		failOutboundJob(hylaJobID, sfcFileName, pdfFile, fmt.Sprintf("POST request failed: %v", err))
		return "", err
	}
	defer resp.Body.Close()

	// Create a .sts file to indicate the fax has been sent.
	if err := createStsFile(hylaJobID, "3", "0", "0", "Sent to WebHook"); err != nil {
		failOutboundJob(hylaJobID, sfcFileName, pdfFile, fmt.Sprintf("cannot write .sts file: %v", err))
		return "", err
	}

	// Read and decode the response.
	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		log.Printf("Error reading response body: %v", err)
		failOutboundJob(hylaJobID, sfcFileName, pdfFile, fmt.Sprintf("cannot read response body: %v", err))
		return "", err
	}

	if resp.StatusCode != http.StatusOK {
		log.Printf("POST request failed with status: %s \n %s", resp.Status, bodyBytes)
		failOutboundJob(hylaJobID, sfcFileName, pdfFile, fmt.Sprintf("fax submission failed with status: %s", resp.Status))
		return "", fmt.Errorf("fax submission failed with status: %s", resp.Status)
	}
	var outResp OutboundResponse
	if err := json.Unmarshal(bodyBytes, &outResp); err != nil {
		log.Printf("Error decoding response JSON: %v \n %s", err, bodyBytes)
		failOutboundJob(hylaJobID, sfcFileName, pdfFile, fmt.Sprintf("cannot decode response JSON: %v", err))
		return "", err
	}

	// For outbound faxes, add the job to the queue for later notify updates.
	addFaxJob(outResp.JobUUID, jobID, hylaJobID, pdfPath, faxDirPath(sfcFileName))
	log.Printf("Fax submitted successfully: FaxNumber=%s, PDFFile=%s, JobID=%s, Returned Job UUID=%s",
		faxNumber, pdfFile, jobID, outResp.JobUUID)

	os.Remove(faxDirPath(sfcFileName))
	os.Remove(faxDirPath(pdfFile))

	return outResp.JobUUID, nil
}

func createFile(filePath, content string) error {
	f, err := os.Create(filePath)
	if err != nil {
		return fmt.Errorf("error creating file %s: %w", filePath, err)
	}
	defer f.Close()

	_, err = f.WriteString(content)
	if err != nil {
		return fmt.Errorf("error writing content to file %s: %w", filePath, err)
	}

	log.Printf("File created with content: %s content: %s", filePath, string(content))
	return nil
}

type jobQ struct {
	hylaJobID string
	pdfPath   string
	sfcPath   string
}

func addFaxJob(jobUUID, synergyJobID, hylafaxJobID, pdfPath, sfcFilePath string) {
	jobQueue.Lock()
	defer jobQueue.Unlock()
	jobQueue.entries[jobUUID] = jobQ{hylaJobID: hylafaxJobID, pdfPath: pdfPath, sfcPath: sfcFilePath}
	log.Printf("Fax job added to queue: JobUUID=%s SynergyJobID=%s, HylaFaxJobID=%s", jobUUID, synergyJobID, hylafaxJobID)
}

// generateJobID returns the last 6 characters of a newly generated UUID.
func generateJobID() string {
	// Generate a new UUID.
	id := uuid.New().String() // Example: "123e4567-e89b-12d3-a456-426614174000"
	// Remove hyphens.
	id = strings.ReplaceAll(id, "-", "")
	// Return the last 6 characters.
	if len(id) >= 6 {
		return id[len(id)-6:]
	}
	return id
}

// isInboundArtifact reports whether a file in the fax directory is a
// received-fax artifact (.pdf / .recv) handled by the inbound sweeper.
func isInboundArtifact(lowerName string) bool {
	return strings.HasSuffix(lowerName, ".pdf") || strings.HasSuffix(lowerName, ".recv")
}

// isOutboundArtifact reports whether a file in the fax directory is an
// outbound artifact: client-dropped inputs (.sfc, .cmd), status files
// (.jobid, q*.sts, q*.done, q*.fail) and quarantined malformed .sfc files
// (*.bad).
func isOutboundArtifact(lowerName string) bool {
	for _, ext := range []string{".sfc", ".cmd", ".jobid", ".sts", ".done", ".fail", ".bad"} {
		if strings.HasSuffix(lowerName, ext) {
			return true
		}
	}
	return false
}

// inFlightJobFile reports whether a status file belongs to an outbound job
// that is still waiting for its /fax-notify callback, so the outbound
// sweeper leaves it alone.
func inFlightJobFile(name string) bool {
	base := filepath.Base(name)
	ext := filepath.Ext(base)

	jobQueue.Lock()
	defer jobQueue.Unlock()

	if strings.HasPrefix(base, "q") {
		// q{hylafaxJobID}.sts / .done / .fail
		id := strings.TrimSuffix(strings.TrimPrefix(base, "q"), ext)
		for _, entry := range jobQueue.entries {
			if entry.hylaJobID == id {
				return true
			}
		}
		return false
	}

	if ext == ".jobid" {
		// {synergyJobID}.jobid — the queue stores the .sfc path, whose base
		// name is the synergy job ID.
		jobID := strings.TrimSuffix(base, ext)
		for _, entry := range jobQueue.entries {
			if strings.TrimSuffix(filepath.Base(entry.sfcPath), ".sfc") == jobID {
				return true
			}
		}
	}

	return false
}

// cleanupOldFaxes periodically deletes received `.pdf` and `.recv` files
// in `dir` whose modification time is older than `retention`. Runs once
// on startup, then every `interval`. In PRINT_ONLY_MODE, files have
// their mtime reset to "now" after a successful print, so the timer is
// effectively "retention after print" in that mode and "retention after
// receipt" in the default mode. Locked files (e.g. currently being
// printed or read by a downstream tool) fail to delete and are retried
// on the next sweep.
func cleanupOldFaxes(dir string, retention, interval time.Duration) {
	cleanupOldFiles(dir, retention, interval, isInboundArtifact, nil, "", nil)
}

// cleanupOldFiles is the shared sweeper behind cleanupOldFaxes and the
// outbound sweeper. `match` selects which files are eligible, `protected`
// (optional) vetoes individual files, and `label` distinguishes the two
// sweepers in the log.
func cleanupOldFiles(dir string, retention, interval time.Duration, match func(string) bool, protected func(string) bool, label string, lock *sync.Mutex) {
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		log.Printf("Cleanup%s: directory %s does not exist; sweeper exiting", label, dir)
		return
	}

	log.Printf("Cleanup%s: sweeping %s every %s, removing files older than %s", label, dir, interval, retention)

	runOnce := func() {
		if lock != nil {
			lock.Lock()
			defer lock.Unlock()
		}
		cutoff := time.Now().Add(-retention)
		entries, err := os.ReadDir(dir)
		if err != nil {
			log.Printf("Cleanup%s: failed to read directory %s: %v", label, dir, err)
			return
		}
		removed := 0
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			name := strings.ToLower(entry.Name())
			if !match(name) {
				continue
			}
			if protected != nil && protected(entry.Name()) {
				continue
			}
			info, err := entry.Info()
			if err != nil {
				continue
			}
			if !info.ModTime().Before(cutoff) {
				continue
			}
			fullPath := filepath.Join(dir, entry.Name())
			if err := os.Remove(fullPath); err != nil {
				log.Printf("Cleanup%s: failed to remove %s: %v", label, fullPath, err)
				continue
			}
			log.Printf("Cleanup%s: removed %s (mtime %s, cutoff %s)",
				label, fullPath, info.ModTime().Format(time.RFC3339), cutoff.Format(time.RFC3339))
			removed++
		}
		if removed > 0 {
			log.Printf("Cleanup%s: removed %d file(s) from %s", label, removed, dir)
		}
	}

	runOnce()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for range ticker.C {
		runOnce()
	}
}
