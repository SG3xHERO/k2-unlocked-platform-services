package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/timelapsecfg"
)

func TestTimelapseSetting(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.Mkdir(".k2-unlocked", 0711); err != nil {
		t.Fatal(err)
	}
	for _, enabled := range []bool{false, true, true, false, false} {
		if _, err := timelapseSetting(root, &enabled); err != nil {
			t.Fatal(err)
		}
		got, err := timelapseSetting(root, nil)
		if err != nil || got.(map[string]bool)["enabled"] != enabled {
			t.Fatal(got, err)
		}
	}
}

func TestOpeningPreservesRecordingAndConfig(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.MkdirAll(filepath.Dir(timelapsecfg.Path), 0755); err != nil {
		t.Fatal(err)
	}
	const original = "[timelapse]\r\noutput_fps = 20 # custom\r\n# add_opening = false"
	if err := root.WriteFile(timelapsecfg.Path, []byte(original), 0640); err != nil {
		t.Fatal(err)
	}
	on := true
	state, err := timelapseSetting(root, &on)
	if err != nil || !state.(map[string]bool)["add_opening"] {
		t.Fatal(state, err)
	}
	for _, opening := range []bool{false, true, false} {
		if err := setOpening(root, opening); err != nil {
			t.Fatal(err)
		}
		got, err := timelapseSetting(root, nil)
		if err != nil || !reflect.DeepEqual(got, map[string]bool{"enabled": true, "add_opening": opening}) {
			t.Fatal(got, err)
		}
		data, err := root.ReadFile(timelapsecfg.Path)
		if err != nil || string(data) != original+"\r\nadd_opening = "+strconv.FormatBool(opening)+"\r\n" {
			t.Fatal(string(data), err)
		}
	}
	for _, line := range []string{"add_opening = bad", "add_opening=true\nadd_opening=false"} {
		bad := original + "\n" + line
		if err := root.WriteFile(timelapsecfg.Path, []byte(bad), 0640); err != nil {
			t.Fatal(err)
		}
		if setOpening(root, false) == nil {
			t.Fatal("accepted invalid opening")
		}
		if got, err := root.ReadFile(timelapsecfg.Path); err != nil || string(got) != bad {
			t.Fatal("modified invalid config")
		}
	}
}
