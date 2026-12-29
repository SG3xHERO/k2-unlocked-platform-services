package main

import "testing"

func TestTransferPrintWatchSwitches(t *testing.T) {
	const bundled = "[print_watch]\nenabled=true\nfailed_print_enabled = false\nno_extrusion_enabled=false\nthreshold=0.75\n"
	const all = "[print_watch]\nenabled=false\nfailed_print_enabled = true\nno_extrusion_enabled=true\nthreshold=0.75\n"
	const onlyFailed = "[print_watch]\nenabled=true\nfailed_print_enabled = true\nno_extrusion_enabled=false\nthreshold=0.75\n"
	for _, tc := range []struct{ name, old, want string }{
		{"valid CFG and unrelated values", "[print_watch]\nenabled=false\nfailed_print_enabled=True\nno_extrusion_enabled=1\nthreshold=0.99\nunknown=old\n", all},
		{"missing", "[print_watch]\nthreshold=0.82\n", bundled},
		{"invalid per switch", "[print_watch]\nenabled=bad\nfailed_print_enabled=true\nno_extrusion_enabled=perhaps\n", onlyFailed},
		{"duplicate same or different", "[print_watch]\nenabled=false\nenabled=true\nfailed_print_enabled=true\nno_extrusion_enabled=true\nno_extrusion_enabled=true\n", onlyFailed},
		{"commented switches ignored", "[print_watch]\n# enabled=false\n; no_extrusion_enabled=true\nfailed_print_enabled=true\n", onlyFailed},
		{"wrong or duplicate section", "[print_watch]\nenabled=false\n[print_watch]\nfailed_print_enabled=true\n", bundled},
		{"JSON booleans", `{"enabled":false,"failed_print_enabled":true,"no_extrusion_enabled":true,"threshold":0.98}`, all},
		{"JSON invalid booleans", `{"enabled":"false","failed_print_enabled":true,"no_extrusion_enabled":null}`, onlyFailed},
		{"JSON duplicate including case alias", `{"enabled":false,"Enabled":true,"failed_print_enabled":true,"no_extrusion_enabled":true,"no_extrusion_enabled":true}`, onlyFailed},
		{"JSON numeric invalid", `{"enabled":0,"failed_print_enabled":true,"no_extrusion_enabled":1}`, onlyFailed},
		{"JSON trailing data", `{"enabled":false} {}`, bundled},
		{"malformed JSON", `{"enabled":false,`, bundled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := string(transferPrintWatchSettings([]byte(tc.old), []byte(bundled))); got != tc.want {
				t.Fatalf("got %q want %q", got, tc.want)
			}
		})
	}
	const incomplete = "[print_watch]\nenabled=true\nenabled=false\nfailed_print_enabled=false\n"
	const want = "[print_watch]\nenabled=true\nenabled=false\nfailed_print_enabled=true\n"
	if got := string(transferPrintWatchSettings([]byte(`{"enabled":false,"failed_print_enabled":true,"no_extrusion_enabled":true}`), []byte(incomplete))); got != want {
		t.Fatalf("ambiguous or absent destination key was changed: %q", got)
	}
}

func TestTransferPrintWatchEvidenceOptOut(t *testing.T) {
	const header = "[print_watch]\n"
	const failed = "failed_print_threshold_capture_dir="
	const bed = "bed_debris_alert_capture_dir="
	const bundled = header + failed + "/canonical/failed\n" + bed + "/canonical/bed\n"
	const noFailed = header + failed + "\n" + bed + "/canonical/bed\n"
	const noBed = header + failed + "/canonical/failed\n" + bed + "\n"
	const neither = header + failed + "\n" + bed + "\n"
	for _, tc := range []struct{ name, old, want string }{
		{"missing", header, bundled},
		{"failed only", header + failed + "\n", noFailed},
		{"bed only", header + bed + "\n", noBed},
		{"both with whitespace CRLF", header + failed + " \t\r\n" + bed + "\r\n", neither},
		{"custom paths", header + failed + "/previous\n" + bed + "/previous\n", bundled},
		{"malformed and duplicate", header + failed[:len(failed)-1] + "\n" + bed + "\n" + bed + "\n", bundled},
		{"duplicate mixed", header + failed + "\n" + failed + "/previous\n" + bed + "\n", noBed},
		{"commented", header + "# " + failed + "\n; " + bed + "\n", bundled},
		{"wrong section", "[other]\n" + failed + "\n", bundled},
		{"quoted nonempty CFG", header + failed + "\"\"\n", bundled},
		{"both JSON", `{"failed_print_threshold_capture_dir":"","bed_debris_alert_capture_dir":""}`, neither},
		{"JSON mixed", `{"failed_print_threshold_capture_dir":"/custom","bed_debris_alert_capture_dir":""}`, noBed},
		{"JSON malformed values", `{"failed_print_threshold_capture_dir":null,"bed_debris_alert_capture_dir":false}`, bundled},
		{"JSON whitespace string is not empty", `{"failed_print_threshold_capture_dir":" ","bed_debris_alert_capture_dir":""}`, noBed},
		{"JSON duplicate alias", `{"FAILED_PRINT_THRESHOLD_CAPTURE_DIR":"","failed_print_threshold_capture_dir":"","bed_debris_alert_capture_dir":""}`, noBed},
		{"JSON trailing data", `{"failed_print_threshold_capture_dir":""} {}`, bundled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := string(transferPrintWatchSettings([]byte(tc.old), []byte(bundled))); got != tc.want {
				t.Fatalf("got %q want %q", got, tc.want)
			}
		})
	}
}
