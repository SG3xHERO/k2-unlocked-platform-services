package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"math"
	"os"
	"path/filepath"
	"testing"
)

func TestBedAlertDefaultForExistingSettings(t *testing.T) {
	c, err := readConfig("config.cfg")
	if err != nil || c.AlertCaptureDir != defaultBedAlertDir || c.Enabled {
		t.Fatalf("bundled default: %q enabled=%t err=%v", c.AlertCaptureDir, c.Enabled, err)
	}
	data, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	var old map[string]any
	if err = json.Unmarshal(data, &old); err != nil {
		t.Fatal(err)
	}
	delete(old, "bed_debris_alert_capture_dir")
	old["enabled"] = true
	data, err = json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "old.json")
	if err = os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	c, err = readConfig(path)
	if err != nil || c.AlertCaptureDir != defaultBedAlertDir || !c.Enabled {
		t.Fatalf("existing config: %q enabled=%t err=%v", c.AlertCaptureDir, c.Enabled, err)
	}
}

func TestLatestBedAlertReplacesOnlyCompletePairs(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	space := func(*os.Root) (uint64, error) { return 1 << 30, nil }
	alert := metrics{AlertFrames: []frameTrace{{Number: 2, Score: .81}, {Number: 3, Score: .93}}}
	frames := [2][]byte{bytes.Repeat([]byte{1}, nv12FrameSize), bytes.Repeat([]byte{2}, nv12FrameSize)}
	for i := 0; i < 3; i++ {
		frames[0][0] = byte(i)
		if err := replaceBedAlert(root, .75, alert, frames, space); err != nil {
			t.Fatal(err)
		}
	}
	if err := replaceBedAlert(root, .75, alert, frames, func(*os.Root) (uint64, error) { return thresholdCaptureReserve, nil }); err == nil {
		t.Fatal("ignored low space")
	}
	if err := replaceBedAlert(root, math.NaN(), alert, frames, space); err == nil {
		t.Fatal("published invalid summary")
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != bedAlertArchive {
		t.Fatalf("retained files: %v %v", entries, err)
	}
	info, err := root.Stat(bedAlertArchive)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("archive permissions: %v %v", info, err)
	}
	file, err := zip.OpenReader(filepath.Join(dir, bedAlertArchive))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if len(file.File) != 3 {
		t.Fatalf("archive contains %d entries", len(file.File))
	}
	for i, name := range []string{"frame-0002.nv12", "frame-0003.nv12", "summary.json"} {
		reader, err := file.Open(name)
		if err != nil {
			t.Fatal(err)
		}
		actual, err := io.ReadAll(reader)
		reader.Close()
		if err != nil {
			t.Fatal(err)
		}
		if i < 2 && !bytes.Equal(actual, frames[i]) {
			t.Fatalf("wrong data for %s", name)
		}
		if i == 2 {
			var summary struct {
				Threshold float64
				Metrics   metrics
			}
			if err = json.Unmarshal(actual, &summary); err != nil || summary.Threshold != .75 || len(summary.Metrics.AlertFrames) != 2 || summary.Metrics.AlertFrames[1].Score != .93 {
				t.Fatalf("bad summary: %v", err)
			}
		}
	}
}
