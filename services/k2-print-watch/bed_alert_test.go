package main

import (
	"encoding/json"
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
