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
			if got := string(transferPrintWatchSwitches([]byte(tc.old), []byte(bundled))); got != tc.want {
				t.Fatalf("got %q want %q", got, tc.want)
			}
		})
	}
	const incomplete = "[print_watch]\nenabled=true\nenabled=false\nfailed_print_enabled=false\n"
	const want = "[print_watch]\nenabled=true\nenabled=false\nfailed_print_enabled=true\n"
	if got := string(transferPrintWatchSwitches([]byte(`{"enabled":false,"failed_print_enabled":true,"no_extrusion_enabled":true}`), []byte(incomplete))); got != want {
		t.Fatalf("ambiguous or absent destination key was changed: %q", got)
	}
}
