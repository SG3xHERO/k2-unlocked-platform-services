package main

import (
	"archive/zip"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"
)

const (
	evidenceRoot       = thresholdCaptureBase + "/evidence"
	sampleBudget       = 24 << 20
	alertBudget        = 8 << 20
	evidenceSummaryMax = 16 << 10
	evidenceReserve    = 64 << 20
	periodicInterval   = 5 * time.Minute
	crossingInterval   = 30 * time.Second
	latestBedAlert     = "latest-bed-debris.zip"
)

var evidenceIDPattern = regexp.MustCompile(`^[a-z2-7]{26}$`)
var evidenceName = regexp.MustCompile(`^(sample|alert)-[0-9]{19}-[a-z2-7]{26}\.zip$`)

type evidenceFrame struct {
	File            string  `json:"file"`
	Number          int     `json:"number"`
	Score           float64 `json:"score"`
	RequestedAt     string  `json:"requested_at"`
	ReceivedAt      string  `json:"received_at"`
	Layer           int     `json:"layer,omitempty"`
	ActiveElapsedMS int64   `json:"active_elapsed_ms,omitempty"`
}

type evidenceSummary struct {
	SchemaVersion  int             `json:"schema_version"`
	ModelType      string          `json:"model_type"`
	ModelSHA256    string          `json:"model_sha256"`
	RunID          string          `json:"run_id"`
	Event          string          `json:"event"`
	Threshold      float64         `json:"threshold"`
	Confirmed      bool            `json:"confirmed"`
	NotifyAccepted bool            `json:"notify_accepted"`
	Frames         []evidenceFrame `json:"frames"`
}

type capturedEvidence struct {
	trace   frameTrace
	data    []byte
	layer   int
	elapsed time.Duration
}

func evidenceID() string { return strings.ToLower(rand.Text()) }

// Hash the actual loaded model graph and weights, not paths or untrusted
// manifest text. The hash is calculated once for a capture-enabled monitor.
func modelIdentity(base string) string {
	h := sha256.New()
	for _, suffix := range []string{".param", ".bin"} {
		f, err := os.Open(base + suffix)
		if err != nil {
			return ""
		}
		info, err := f.Stat()
		if err != nil || !info.Mode().IsRegular() {
			f.Close()
			return ""
		}
		_, _ = fmt.Fprintf(h, "%s:%d:", suffix, info.Size())
		_, err = io.Copy(h, f)
		closeErr := f.Close()
		if err != nil || closeErr != nil {
			return ""
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

type evidenceStore struct {
	root       *os.Root
	legacyRoot *os.Root
	space      func(*os.Root) (uint64, error)
}

func openEvidenceStore() (*evidenceStore, error) {
	root, err := openCaptureRoot(evidenceRoot)
	if err != nil {
		return nil, err
	}
	parent, err := openCaptureRoot(thresholdCaptureBase)
	if err != nil {
		root.Close()
		return nil, err
	}
	return &evidenceStore{root: root, legacyRoot: parent, space: thresholdDiskSpace}, nil
}

func (s *service) saveEvidence(summary evidenceSummary, inputs []capturedEvidence) error {
	store, err := s.evidenceOpen()
	if err != nil {
		return err
	}
	defer store.root.Close()
	if store.legacyRoot != nil {
		defer store.legacyRoot.Close()
	}
	return store.save(summary, inputs)
}

func (e *evidenceStore) save(summary evidenceSummary, inputs []capturedEvidence) error {
	if len(inputs) < 1 || len(inputs) > 3 || len(summary.Frames) != 0 {
		return errors.New("invalid evidence frame count")
	}
	summary.SchemaVersion = 1
	for _, input := range inputs {
		if len(input.data) != nv12FrameSize {
			return errors.New("invalid NV12 evidence frame")
		}
		summary.Frames = append(summary.Frames, evidenceFrame{
			File:   fmt.Sprintf("frame-%04d.nv12", input.trace.Number),
			Number: input.trace.Number, Score: input.trace.Score,
			RequestedAt: input.trace.RequestedAt, ReceivedAt: input.trace.ReceivedAt,
			Layer: input.layer, ActiveElapsedMS: input.elapsed.Milliseconds(),
		})
	}
	if !validEvidenceSummary(summary) {
		return errors.New("invalid evidence metadata")
	}
	meta, err := json.MarshalIndent(summary, "", "  ")
	if err != nil || len(meta) > evidenceSummaryMax {
		return errors.New("invalid evidence metadata")
	}
	bucket, prefix, budget := "samples", "sample", int64(sampleBudget)
	if summary.Confirmed {
		bucket, prefix, budget = "alerts", "alert", alertBudget
	}
	name := fmt.Sprintf("%s-%019d-%s.zip", prefix, time.Now().UnixNano(), evidenceID())
	if summary.ModelType == "bed-debris" && summary.Confirmed {
		name = latestBedAlert
	}
	if err = ensureEvidenceBucket(e.root, bucket); err != nil {
		return err
	}
	root, err := e.root.OpenRoot(bucket)
	if err != nil {
		return err
	}
	defer root.Close()
	if err = validateEvidenceDestination(root, name); err != nil {
		return err
	}
	// Account for the complete pending archive before writing, leaving the
	// previous actual alert intact on storage or encoding failure.
	estimate := int64((len(inputs)*nv12FrameSize + len(meta) + 8191) / 4096 * 4096)
	// Legacy captures consume the sample reservation until reviewed or
	// safely rotated; preserve the newest identifiable accepted legacy
	// alert if no current confirm archive exists.
	legacy, err := readLegacyEvidence(e.legacyRoot)
	if err != nil {
		return err
	}
	defer legacy.close()
	legacyBedUsed, err := legacyBedBytes(e.legacyRoot, e.root)
	if err != nil {
		return err
	}
	if legacyBedUsed > alertBudget {
		return errors.New("legacy bed evidence exceeds alert budget; export and review it")
	}
	sampleRequired := int64(0)
	if bucket == "samples" {
		sampleRequired = estimate
	}
	// Reserve both existing sample storage and the pending sample before
	// pruning legacy, but never delete an unrecognized entry.
	sampleUsed, err := evidenceBucketSize(e.root, "samples")
	if err != nil {
		return err
	}
	legacyBudget := max(0, int64(sampleBudget)-sampleRequired-sampleUsed)
	legacyUsed, err := legacy.trim(legacyBudget, hasNewFailedAlert(e.root))
	if err != nil && !errors.Is(err, errLegacyProtected) {
		return err
	}
	if legacyUsed > int64(sampleBudget)-sampleRequired {
		return errLegacyProtected
	}
	if bucket == "samples" {
		budget -= legacyUsed
		// Verify the other bucket as well; an external/unexpected overfull
		// alerts directory is never silently excluded from the global limit.
		if alertUsed, err := evidenceBucketSize(e.root, "alerts"); err != nil {
			return err
		} else if alertUsed+legacyBedUsed > int64(alertBudget) {
			alerts, err := e.root.OpenRoot("alerts")
			if err != nil {
				return err
			}
			err = prepareEvidenceSpace(alerts, int64(alertBudget)-legacyBedUsed, 0, e.space)
			alerts.Close()
			if err != nil {
				return err
			}
		}
	} else if sampleUsed+legacyUsed > sampleBudget {
		if err = ensureEvidenceBucket(e.root, "samples"); err != nil {
			return err
		}
		samples, err := e.root.OpenRoot("samples")
		if err != nil {
			return err
		}
		err = prepareEvidenceSpace(samples, int64(sampleBudget)-legacyUsed, 0, e.space)
		samples.Close()
		if err != nil {
			return err
		}
	}
	if bucket == "alerts" {
		budget -= legacyBedUsed
	}
	if err = prepareEvidenceSpace(root, budget, estimate, e.space); err != nil {
		return err
	}
	tmp := ".pending-evidence.tmp"
	file, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer root.Remove(tmp)
	writer := zip.NewWriter(file)
	write := func(name string, data []byte) error {
		header := &zip.FileHeader{Name: name, Method: zip.Store}
		header.SetMode(0600)
		part, err := writer.CreateHeader(header)
		if err != nil {
			return err
		}
		_, err = part.Write(data)
		return err
	}
	for i, input := range inputs {
		if err = write(summary.Frames[i].File, input.data); err != nil {
			break
		}
	}
	if err == nil {
		err = write("summary.json", meta)
	}
	err = errors.Join(err, writer.Close(), file.Sync(), file.Close())
	if err != nil {
		return err
	}
	info, err := root.Stat(tmp)
	if err != nil {
		return err
	}
	if storageBytes(info) > estimate {
		return errors.New("evidence archive exceeds reserved space")
	}
	if err = validateEvidenceDestination(root, name); err != nil {
		return err
	}
	if err = root.Rename(tmp, name); err != nil {
		return err
	}
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

// The fixed latest-bed filename may predate this collector. Never replace
// an unrecognized file, even if it lives in the service's private directory.
func validateEvidenceDestination(root *os.Root, name string) error {
	info, err := root.Lstat(name)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if name != latestBedAlert || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || !ownedEvidence(root, name, info.Size()) {
		return errors.New("unrecognized evidence destination; export and review before capture")
	}
	return nil
}

type evidenceEntry struct {
	name  string
	bytes int64
}

// Only complete archive names whose metadata proves they belong to this
// collector are eligible for rotation. Unknown files count against the cap
// but are never deleted. Protect the latest failed-print alert and bed pair.
func prepareEvidenceSpace(root *os.Root, budget, required int64, space func(*os.Root) (uint64, error)) error {
	const pending = ".pending-evidence.tmp"
	if pendingInfo, err := root.Lstat(pending); err == nil {
		if !pendingInfo.Mode().IsRegular() || pendingInfo.Mode().Perm() != 0600 {
			return errors.New("unsafe pending evidence")
		}
		if err = root.Remove(pending); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	var used int64
	var owned []evidenceEntry
	count := 0
	for {
		entries, readErr := dir.ReadDir(64)
		for _, entry := range entries {
			count++
			if count > 256 {
				return errors.New("evidence directory entry limit")
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if !info.Mode().IsRegular() {
				return errors.New("unexpected evidence directory entry")
			}
			used += storageBytes(info)
			name := entry.Name()
			if evidenceName.MatchString(name) && ownedEvidence(root, name, info.Size()) {
				owned = append(owned, evidenceEntry{name, storageBytes(info)})
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	sort.Slice(owned, func(i, j int) bool { return owned[i].name < owned[j].name })
	// No deletion if free-space reserve is already exhausted: fail closed.
	free, err := space(root)
	if err != nil {
		return err
	}
	if free < uint64(required)+evidenceReserve {
		return errors.New("insufficient free space for Print Watch evidence")
	}
	latestAlert := ""
	for _, entry := range owned {
		if strings.HasPrefix(entry.name, "alert-") {
			latestAlert = entry.name
		}
	}
	for _, entry := range owned {
		if used+required <= budget {
			break
		}
		if entry.name == latestAlert {
			continue
		}
		if err = root.Remove(entry.name); err != nil {
			return err
		}
		used -= entry.bytes
	}
	if used+required > budget {
		return errors.New("Print Watch evidence budget exhausted")
	}
	return nil
}

func storageBytes(info os.FileInfo) int64 {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		return max(info.Size(), stat.Blocks*512)
	}
	return info.Size()
}
func ensureEvidenceBucket(root *os.Root, bucket string) error {
	info, err := root.Lstat(bucket)
	if os.IsNotExist(err) {
		return root.Mkdir(bucket, 0700)
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("unsafe evidence bucket")
	}
	return nil
}
func validEvidenceSummary(summary evidenceSummary) bool {
	if summary.SchemaVersion != 1 || !evidenceIDPattern.MatchString(summary.RunID) || len(summary.ModelSHA256) != 64 {
		return false
	}
	if _, err := hex.DecodeString(summary.ModelSHA256); err != nil {
		return false
	}
	if math.IsNaN(summary.Threshold) || summary.Threshold < 0 || summary.Threshold > 1 {
		return false
	}
	if summary.ModelType != "bed-debris" && summary.ModelType != "failed-print" {
		return false
	}
	if summary.Confirmed {
		if summary.Event != "confirmed" || len(summary.Frames) < 2 || len(summary.Frames) > 3 {
			return false
		}
		if summary.ModelType == "bed-debris" && len(summary.Frames) != 2 {
			return false
		}
	} else if (summary.Event != "periodic" && summary.Event != "unconfirmed") || summary.ModelType != "failed-print" || len(summary.Frames) != 1 || summary.NotifyAccepted {
		return false
	}
	last := 0
	for _, frame := range summary.Frames {
		if frame.Number <= last || frame.File != fmt.Sprintf("frame-%04d.nv12", frame.Number) || math.IsNaN(frame.Score) || frame.Score < 0 || frame.Score > 1 || frame.Layer < 0 || frame.ActiveElapsedMS < 0 {
			return false
		}
		if _, err := time.Parse(time.RFC3339Nano, frame.RequestedAt); err != nil {
			return false
		}
		if _, err := time.Parse(time.RFC3339Nano, frame.ReceivedAt); err != nil {
			return false
		}
		last = frame.Number
	}
	if summary.Confirmed {
		frames := summary.Frames
		if frames[len(frames)-1].Score < summary.Threshold || frames[len(frames)-2].Score < summary.Threshold {
			return false
		}
	}
	return true
}

func evidenceBucketSize(root *os.Root, bucket string) (int64, error) {
	dir, err := root.Open(bucket)
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer dir.Close()
	var used int64
	count := 0
	for {
		entries, readErr := dir.ReadDir(64)
		for _, entry := range entries {
			count++
			if count > 256 {
				return 0, errors.New("evidence directory entry limit")
			}
			info, err := entry.Info()
			if err != nil {
				return 0, err
			}
			if !info.Mode().IsRegular() {
				return 0, errors.New("unexpected evidence directory entry")
			}
			used += storageBytes(info)
		}
		if errors.Is(readErr, io.EOF) {
			return used, nil
		}
		if readErr != nil {
			return 0, readErr
		}
	}
}

func ownedEvidence(root *os.Root, name string, size int64) bool {
	baseName := filepath.Base(name)
	if size <= 0 || size > 3*nv12FrameSize+evidenceSummaryMax+4096 {
		return false
	}
	f, err := root.Open(name)
	if err != nil {
		return false
	}
	defer f.Close()
	archive, err := zip.NewReader(f, size)
	if err != nil {
		return false
	}
	var summary evidenceSummary
	metadata := false
	frames := map[string]bool{}
	for _, member := range archive.File {
		if !member.Mode().IsRegular() || member.Method != zip.Store {
			return false
		}
		if member.Name == "summary.json" {
			if metadata || member.UncompressedSize64 > evidenceSummaryMax {
				return false
			}
			r, err := member.Open()
			if err != nil {
				return false
			}
			dec := json.NewDecoder(io.LimitReader(r, evidenceSummaryMax+1))
			dec.DisallowUnknownFields()
			err = dec.Decode(&summary)
			trailing := dec.Decode(new(any))
			r.Close()
			if err != nil || !errors.Is(trailing, io.EOF) {
				return false
			}
			metadata = true
		} else {
			if !legacyFrameName.MatchString(member.Name) || member.UncompressedSize64 != nv12FrameSize || frames[member.Name] {
				return false
			}
			frames[member.Name] = true
		}
	}
	if !metadata || !validEvidenceSummary(summary) || len(frames) != len(summary.Frames) {
		return false
	}
	for _, frame := range summary.Frames {
		if !frames[frame.File] {
			return false
		}
	}
	return ((strings.HasPrefix(baseName, "alert-") && summary.Confirmed && summary.ModelType == "failed-print") ||
		(strings.HasPrefix(baseName, "sample-") && !summary.Confirmed && summary.ModelType == "failed-print") ||
		(baseName == latestBedAlert && summary.Confirmed && summary.ModelType == "bed-debris"))
}

func (s *service) captureEvidence(summary evidenceSummary, input []capturedEvidence, session *printSession) {
	if err := s.saveEvidence(summary, input); err != nil {
		logEvidenceError(err)
		if session != nil {
			s.mu.Lock()
			session.status.ThresholdCaptureError = err.Error()
			s.mu.Unlock()
		}
		return
	}
	if session != nil {
		s.mu.Lock()
		session.status.ThresholdCaptureError = ""
		session.status.ThresholdCaptureDir = evidenceRoot
		session.status.ThresholdCapturedFrames += len(input)
		s.mu.Unlock()
	}
}

func logEvidenceError(err error) {
	// Evidence errors must never affect model decisions or notifications.
	log.Printf("Print Watch evidence not retained: %v", err)
}
