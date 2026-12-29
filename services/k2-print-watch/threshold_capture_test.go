package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func testEvidence(t *testing.T) (*evidenceStore, string) {
	t.Helper()
	path := t.TempDir()
	root, err := os.OpenRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return &evidenceStore{root: root, space: func(*os.Root) (uint64, error) { return 1 << 30, nil }}, path
}

func testEvidenceSummary(model, event string) evidenceSummary {
	return evidenceSummary{ModelType: model, ModelSHA256: strings.Repeat("a", 64), RunID: evidenceID(),
		Event: event, Confirmed: event == "confirmed", Threshold: .67}
}

func testInput(number int, score float64) capturedEvidence {
	stamp := time.Now().UTC().Format(time.RFC3339Nano)
	return capturedEvidence{trace: frameTrace{Number: number, Score: score, RequestedAt: stamp, ReceivedAt: stamp},
		data: bytes.Repeat([]byte{byte(number)}, nv12FrameSize), layer: 5, elapsed: time.Minute}
}

func TestEvidenceRollingAndAlertIndependence(t *testing.T) {
	store, path := testEvidence(t)
	bed := testEvidenceSummary("bed-debris", "confirmed")
	if err := store.save(bed, []capturedEvidence{testInput(1, .8), testInput(2, .9)}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 15; i++ {
		if err := store.save(testEvidenceSummary("failed-print", "confirmed"), []capturedEvidence{testInput(1, .2), testInput(2, .8), testInput(3, .9)}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 85; i++ {
		if err := store.save(testEvidenceSummary("failed-print", "periodic"), []capturedEvidence{testInput(i+1, .2)}); err != nil {
			t.Fatal(err)
		}
	}
	for _, bucket := range []string{"samples", "alerts"} {
		size, err := evidenceBucketSize(store.root, bucket)
		if err != nil {
			t.Fatal(err)
		}
		budget := int64(sampleBudget)
		if bucket == "alerts" {
			budget = alertBudget
		}
		if size > budget {
			t.Fatalf("%s size %d exceeds %d", bucket, size, budget)
		}
		files, err := os.ReadDir(filepath.Join(path, bucket))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if f.Name() == latestBedAlert {
				continue
			}
			if !evidenceName.MatchString(f.Name()) {
				t.Fatalf("unrecognized file %s", f.Name())
			}
		}
	}
	if _, err := os.Stat(filepath.Join(path, "alerts", latestBedAlert)); err != nil {
		t.Fatal("bed alert lost", err)
	}
	// Reopened store accounts for files after a restart, retaining actual alerts.
	reopened, err := os.OpenRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	store.root = reopened
	if err = store.save(testEvidenceSummary("failed-print", "unconfirmed"), []capturedEvidence{testInput(1, .65)}); err != nil {
		t.Fatal(err)
	}
	size, _ := evidenceBucketSize(reopened, "samples")
	if size > sampleBudget {
		t.Fatal("rotation not applied after reopening")
	}
}

func TestEvidenceAtomicBedAndStorageFailures(t *testing.T) {
	store, path := testEvidence(t)
	summary := testEvidenceSummary("bed-debris", "confirmed")
	data := []capturedEvidence{testInput(1, .8), testInput(2, .9)}
	if err := store.save(summary, data); err != nil {
		t.Fatal(err)
	}
	full := filepath.Join(path, "alerts", latestBedAlert)
	original, err := os.ReadFile(full)
	if err != nil {
		t.Fatal(err)
	}
	store.space = func(*os.Root) (uint64, error) { return evidenceReserve, nil }
	if err = store.save(summary, data); err == nil {
		t.Fatal("accepted low space")
	}
	store.space = func(*os.Root) (uint64, error) { return 1 << 30, nil }
	summary.Threshold = math.NaN()
	if err = store.save(summary, data); err == nil {
		t.Fatal("accepted invalid metadata")
	}
	after, _ := os.ReadFile(full)
	if !bytes.Equal(original, after) {
		t.Fatal("old alert modified after failure")
	}
	// Reboot interruption: discard only the known private pending file.
	pending := filepath.Join(path, "alerts", ".pending-evidence.tmp")
	if err = os.WriteFile(pending, []byte("interrupted"), 0600); err != nil {
		t.Fatal(err)
	}
	summary.Threshold = .67
	data[0] = testInput(1, .99)
	if err = store.save(summary, data); err != nil {
		t.Fatal(err)
	}
	z, err := zip.OpenReader(full)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	r, err := z.Open("frame-0002.nv12")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(r)
	r.Close()
	if err != nil || !bytes.Equal(raw, data[1].data) {
		t.Fatal("wrong retained frame")
	}
	if _, err = os.Stat(pending); !os.IsNotExist(err) {
		t.Fatal("pending archive left")
	}
}

func TestEvidenceRejectsUnknownAndUnsafeStorage(t *testing.T) {
	for _, path := range []string{"", "/tmp/print-watch", "/mnt/UDISK/.k2-unlocked/scratch/print-watch/../../tmp", thresholdCaptureBase + "-other/frames"} {
		if _, err := openCaptureRoot(path); err == nil {
			t.Fatalf("accepted %q", path)
		}
	}
	store, path := testEvidence(t)
	if err := os.Symlink(t.TempDir(), filepath.Join(path, "samples")); err != nil {
		t.Fatal(err)
	}
	if err := store.save(testEvidenceSummary("failed-print", "periodic"), []capturedEvidence{testInput(1, .2)}); err == nil {
		t.Fatal("accepted symlink")
	}
}

func makeLegacy(t *testing.T, path string, index, frames int, actual, complete bool) string {
	t.Helper()
	name := "failed-print-threshold-" + strings.ToUpper(evidenceID())
	dir := filepath.Join(path, name)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	var lines bytes.Buffer
	for i := 1; i <= frames; i++ {
		file := fmt.Sprintf("frame-%04d.nv12", i)
		f, err := os.OpenFile(filepath.Join(dir, file), os.O_CREATE|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		if err = f.Truncate(nv12FrameSize); err != nil {
			t.Fatal(err)
		}
		f.Close()
		_ = json.NewEncoder(&lines).Encode(frameTrace{Number: i, FrameFormat: "nv12", FrameBytes: nv12FrameSize, ImageFile: file, Score: .8})
	}
	if err := os.WriteFile(filepath.Join(dir, "frames.jsonl"), lines.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	if complete {
		var status failedPrintStatus
		status.ThresholdCapturedFrames = frames
		if actual {
			status.Alerts = 1
			status.NotifyAccepted = true
		}
		meta, _ := json.Marshal(map[string]any{"threshold": .67, "status": status})
		summary := filepath.Join(dir, "summary.json")
		if err := os.WriteFile(summary, meta, 0600); err != nil {
			t.Fatal(err)
		}
		when := time.Unix(int64(index), 0)
		_ = os.Chtimes(summary, when, when)
	}
	return dir
}

func TestLegacyFullStoreRotatesOnlyKnownCompletedSessions(t *testing.T) {
	store, _ := testEvidence(t)
	base := t.TempDir()
	legacyDir := filepath.Join(base, "failed-print-threshold")
	if err := os.Mkdir(legacyDir, 0700); err != nil {
		t.Fatal(err)
	}
	// Former 128 MiB logical budget; sparse fixtures still count logical bytes.
	old := makeLegacy(t, legacyDir, 1, 160, false, true)
	makeLegacy(t, legacyDir, 2, 160, false, true)
	latest := makeLegacy(t, legacyDir, 3, 30, true, true)
	incomplete := makeLegacy(t, legacyDir, 4, 1, false, false)
	user := filepath.Join(base, "user-backup.zip")
	if err := os.WriteFile(user, []byte("user"), 0600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	store.legacyRoot = root
	if err = store.save(testEvidenceSummary("failed-print", "periodic"), []capturedEvidence{testInput(1, .2)}); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("old completed corpus not retired")
	}
	for _, p := range []string{latest, incomplete, user} {
		if _, err = os.Stat(p); err != nil {
			t.Fatal("protected or user files lost", p, err)
		}
	}
	inv, err := readLegacyEvidence(root)
	if err != nil {
		t.Fatal(err)
	}
	defer inv.close()
	var used int64
	for _, session := range inv.sessions {
		used += session.bytes
	}
	newUsed, _ := evidenceBucketSize(store.root, "samples")
	if used+newUsed > sampleBudget {
		t.Fatalf("old+new sample bytes %d", used+newUsed)
	}
	// Unknown files in old default directory must not be removed or ignored.
	unknown := filepath.Join(legacyDir, "personal.zip")
	if err = os.WriteFile(unknown, []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = store.save(testEvidenceSummary("failed-print", "periodic"), []capturedEvidence{testInput(2, .2)}); err == nil {
		t.Fatal("unknown legacy corpus ignored")
	}
	if _, err = os.Stat(unknown); err != nil {
		t.Fatal("unknown user file deleted")
	}
}

func TestEvidencePeriodicAndDisabled(t *testing.T) {
	store, path := testEvidence(t)
	s := newService(config{PrintThresholdCaptureDir: defaultThresholdCaptureDir, PrintThreshold: .67})
	s.evidenceOpen = func() (*evidenceStore, error) {
		root, err := os.OpenRoot(path)
		if err != nil {
			return nil, err
		}
		return &evidenceStore{root: root, space: store.space}, nil
	}
	session := &printSession{evidenceRunID: evidenceID(), evidenceIdentity: strings.Repeat("a", 64)}
	frame := testInput(1, .1)
	frame.elapsed = periodicInterval - time.Second
	s.maybeSample(session, frame, false)
	frame.elapsed = periodicInterval
	s.maybeSample(session, frame, false)
	frame = testInput(2, .65)
	frame.elapsed = periodicInterval + time.Second
	s.maybeSample(session, frame, false)
	frame = testInput(3, .65)
	frame.elapsed = periodicInterval + 2*time.Second
	s.maybeSample(session, frame, false)
	if session.status.ThresholdCapturedFrames != 2 {
		t.Fatalf("periodic/near rate incorrect: %d", session.status.ThresholdCapturedFrames)
	}
	s.config.PrintThresholdCaptureDir = ""
	frame.elapsed = periodicInterval * 2
	s.maybeSample(session, frame, false)
	if session.status.ThresholdCapturedFrames != 2 {
		t.Fatal("disabled evidence still captured")
	}
	if !regexp.MustCompile(`^[a-z2-7]{26}$`).MatchString(session.evidenceRunID) {
		t.Fatal("unexpected ID")
	}
}

func TestLegacyBedArchiveReservedAndRetiredOnlyAfterReplacement(t *testing.T) {
	store, path := testEvidence(t)
	base := t.TempDir()
	legacyDir := filepath.Join(base, "bed-debris")
	if err := os.Mkdir(legacyDir, 0700); err != nil {
		t.Fatal(err)
	}
	legacyPath := filepath.Join(legacyDir, latestBedAlert)
	f, err := os.OpenFile(legacyPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal(err)
	}
	z := zip.NewWriter(f)
	write := func(name string, data []byte) {
		h := &zip.FileHeader{Name: name, Method: zip.Store}
		h.SetMode(0600)
		w, err := z.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	for number := 1; number <= 2; number++ {
		write(fmt.Sprintf("frame-%04d.nv12", number), testInput(number, .9).data)
	}
	meta, _ := json.Marshal(map[string]any{"threshold": .75, "metrics": metrics{AlertFrames: []frameTrace{{Number: 1, Score: .9}, {Number: 2, Score: .9}}}})
	write("summary.json", meta)
	if err = z.Close(); err != nil {
		t.Fatal(err)
	}
	f.Close()
	root, err := os.OpenRoot(base)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	store.legacyRoot = root
	used, err := legacyBedBytes(root, store.root)
	if err != nil || used == 0 {
		t.Fatalf("legacy alert not reserved: %d %v", used, err)
	}
	if err = store.save(testEvidenceSummary("failed-print", "periodic"), []capturedEvidence{testInput(1, .2)}); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(legacyPath); err != nil {
		t.Fatal("old bed pair retired without replacement", err)
	}
	if err = store.save(testEvidenceSummary("bed-debris", "confirmed"), []capturedEvidence{testInput(1, .9), testInput(2, .9)}); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(path, "alerts", latestBedAlert)); err != nil {
		t.Fatal(err)
	}
	used, err = legacyBedBytes(root, store.root)
	if err != nil || used != 0 {
		t.Fatalf("legacy alert not retired: %d %v", used, err)
	}
	if _, err = os.Stat(legacyPath); !os.IsNotExist(err) {
		t.Fatal("legacy alert remains after valid replacement")
	}
}

func TestBedEvidenceNeverReplacesUnrecognizedDestination(t *testing.T) {
	store, path := testEvidence(t)
	dir := filepath.Join(path, "alerts")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(dir, latestBedAlert)
	original := []byte("user-owned archive")
	if err := os.WriteFile(destination, original, 0600); err != nil {
		t.Fatal(err)
	}
	err := store.save(testEvidenceSummary("bed-debris", "confirmed"), []capturedEvidence{testInput(1, .8), testInput(2, .9)})
	if err == nil {
		t.Fatal("replaced unrecognized destination")
	}
	got, err := os.ReadFile(destination)
	if err != nil || !bytes.Equal(got, original) {
		t.Fatal("user file modified", err)
	}
}
