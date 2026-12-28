package main

import (
	"os"

	"testing"
)

func TestConfig(t *testing.T) {
	f, err := os.ReadFile("config.cfg")
	if err != nil {
		t.Fatal(err)
	}

	if got, err := parseSettings(f); err != nil || got != defaults {
		t.Fatalf("packaged settings %+v %v", got, err)
	}
	const header = "[timelapse]\n"
	if enabled, err := parseSettings([]byte(header + "add_opening = false")); err != nil || enabled.addOpening {
		t.Fatalf("opening: %+v %v", enabled, err)
	}
	c, err := parseSettings([]byte(header + "output_fps=10 # fps\nlong_layer_interval=20\nminimum_print_duration=0\nfallback_frames=40\nmax_capture_mib=32\nestimated_keyframe_kib=64\nminimum_duration=3\nshort_print_threshold=100\nshort_print_factor=1"))
	if err != nil || c != (settings{10, 20, 0, 40, 32, 64, true}) {
		t.Fatalf("%+v %v", c, err)
	}
	var s stats
	if _, err := s.merge([]byte(`{"virtual_sdcard":{"progress":0.5}}`), c); err != nil || s.Progress != 20 {
		t.Fatal(s, err)
	}
	for _, bad := range []string{"add_opening=0", "add_opening=1", "add_opening=yes", "add_opening=true\nadd_opening=false", "output_fps=0", "output_fps=61", "long_layer_interval=0", "minimum_print_duration=-1", "fallback_frames=0", "max_capture_mib=4097", "output_fps=9\noutput_fps=10", "long_print_factor=abc", "unknown=2"} {
		if got, err := parseSettings([]byte(header + bad)); err == nil || got != defaults {
			t.Error(bad)
		}
	}
}
