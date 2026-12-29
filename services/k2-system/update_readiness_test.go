package main

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func readyUpdateStatus() printerStatus {
	var s printerStatus
	s.Status.Webhooks.State = "ready"
	s.Status.PrintStats.State = "cancelled"
	s.Status.Idle.State = "Ready"
	s.Status.Motor.Ready = true
	return s
}

func TestUpdateSavesPendingCalibrationWithoutRestart(t *testing.T) {
	for _, firmware := range []bool{false, true} {
		t.Run(map[bool]string{false: "packages", true: "firmware"}[firmware], func(t *testing.T) {
			status := readyUpdateStatus()
			status.Status.Config.Pending = true
			queries, saves := 0, 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/printer/objects/query":
					queries++
					json.NewEncoder(w).Encode(map[string]any{"result": status})
				case "/printer/gcode/script":
					if r.Method != http.MethodPost || r.URL.Query().Get("script") != "SAVE_CONFIG RESTART=0" {
						t.Errorf("unexpected command: %s %s", r.Method, r.URL)
					}
					saves++
					status.Status.Config.Pending = false
					w.Write([]byte(`{"result":"ok"}`))
				default:
					t.Errorf("unexpected request: %s", r.URL)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()
			p := platform{moonraker: srv.URL}
			got, err := p.prepareUpdate(t.Context(), firmware)
			if err != nil || got.Status.Config.Pending || queries != 2 || saves != 1 {
				t.Fatalf("queries=%d saves=%d pending=%v err=%v", queries, saves, got.Status.Config.Pending, err)
			}
		})
	}
}

func TestUpdateSaveFailuresStopInstallation(t *testing.T) {
	for _, failure := range []string{"write_failed", "still_pending", "connection_lost", "printing_after_save"} {
		t.Run(failure, func(t *testing.T) {
			status := readyUpdateStatus()
			status.Status.Config.Pending = true
			saved := false
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/printer/gcode/script" {
					saved = true
					if failure == "write_failed" {
						http.Error(w, "cannot save", http.StatusBadRequest)
						return
					}
					w.Write([]byte(`{"result":"ok"}`))
					return
				}
				if saved {
					if failure == "connection_lost" {
						http.Error(w, "unavailable", http.StatusServiceUnavailable)
						return
					}
					if failure == "printing_after_save" {
						status.Status.Config.Pending = false
						status.Status.PrintStats.State = "printing"
					}
				}
				json.NewEncoder(w).Encode(map[string]any{"result": status})
			}))
			defer srv.Close()
			p := platform{moonraker: srv.URL}
			_, err := p.prepareUpdate(t.Context(), failure == "connection_lost")
			var oe operationError
			if !saved || !errors.As(err, &oe) || !strings.Contains(oe.message, map[string]string{
				"write_failed": "Could not save", "still_pending": "still unsaved", "connection_lost": "Could not verify", "printing_after_save": "print to finish",
			}[failure]) {
				t.Fatalf("saved=%v err=%v", saved, err)
			}
		})
	}
}

func TestUpdateReadinessExplainsBlockersWithoutSaving(t *testing.T) {
	cases := []struct {
		name, message string
		change        func(*printerStatus)
	}{
		{"printing", "print to finish", func(s *printerStatus) { s.Status.PrintStats.State = "printing" }},
		{"paused", "paused print", func(s *printerStatus) { s.Status.PrintStats.State = "paused" }},
		{"reserved SD work before print_stats", "print to finish", func(s *printerStatus) { s.Status.VirtualSD.Active = true }},
		{"native pause", "print to finish", func(s *printerStatus) { s.Status.PauseResume.Paused = true }},
		{"active print watch", "print to finish", func(s *printerStatus) { s.Status.PrintWatch.Active = true }},
		{"waiting startup retry", "print to finish", func(s *printerStatus) { s.Status.PrintWatch.StartupRetry = true }},
		{"error", "print error", func(s *printerStatus) { s.Status.PrintStats.State = "error" }},
		{"homing", "homing", func(s *printerStatus) { s.Status.Motor.Homing = true }},
		{"filament", "filament change", func(s *printerStatus) { s.Status.CFS.Pending = true }},
		{"external prestart attendance", "print to finish", func(s *printerStatus) { s.Status.Box.Prompt.Start = true; s.Status.Box.Prompt.Kind = "insert" }},
		{"manual attendance", "filament change", func(s *printerStatus) { s.Status.Box.Prompt.Kind = "pull" }},
		{"box operation", "filament change", func(s *printerStatus) { s.Status.Box.Operation.State = "running" }},
		{"box API reservation", "filament change", func(s *printerStatus) { s.Status.BoxAPI.Active = "request" }},
		{"loading", "filament change", func(s *printerStatus) { s.Status.CFS.Activity.Action = "load" }},
		{"unloading", "filament change", func(s *printerStatus) { s.Status.CFS.Activity.Action = "unload" }},
		{"operation", "current operation", func(s *printerStatus) { s.Status.Idle.State = "Printing" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := readyUpdateStatus()
			s.Status.Config.Pending = true
			tc.change(&s)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Errorf("saved while busy: %s", r.URL)
				}
				json.NewEncoder(w).Encode(map[string]any{"result": s})
			}))
			defer srv.Close()
			p := platform{moonraker: srv.URL}
			_, err := p.prepareUpdate(t.Context(), false)
			if err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Fatal(err)
			}
		})
	}
}

func TestUpdateWithoutPendingChangesDoesNotSave(t *testing.T) {
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.URL.Path != "/printer/objects/query" {
			t.Errorf("unexpected request: %s", r.URL)
		}
		json.NewEncoder(w).Encode(map[string]any{"result": readyUpdateStatus()})
	}))
	defer srv.Close()
	p := platform{moonraker: srv.URL}
	if _, err := p.prepareUpdate(t.Context(), false); err != nil || requests != 1 {
		t.Fatalf("requests=%d err=%v", requests, err)
	}
}

func TestPackagesStartReportsSaveFailure(t *testing.T) {
	saves := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/printer/gcode/script" {
			saves++
			http.Error(w, "config write failed", http.StatusBadRequest)
			return
		}
		status := readyUpdateStatus()
		status.Status.Config.Pending = true
		json.NewEncoder(w).Encode(map[string]any{"result": status})
	}))
	defer srv.Close()
	p := platform{runtime: t.TempDir(), etc: t.TempDir(), moonraker: srv.URL}
	lock, err := p.packageLock()
	if err != nil {
		t.Fatal(err)
	}
	if err = p.savePackages(packageState{ID: "test", Packages: []packageChange{{Name: "k2-system"}}}); err != nil {
		t.Fatal(err)
	}
	lock.Close()
	_, err = p.startPackages(t.Context(), startPackages{ID: "test"})
	var oe operationError
	if saves != 1 || !errors.As(err, &oe) || oe.code != "config_save_failed" {
		t.Fatalf("saves=%d error=%v", saves, err)
	}
	state, err := p.readPackages()
	if err != nil || state.Updating || state.ID != "test" {
		t.Fatalf("update started or plan lost: %+v %v", state, err)
	}
}

func TestUpdateExplainsUnavailablePrinter(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("attempted save without status")
		}
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	p := platform{moonraker: srv.URL}
	if _, err := p.prepareUpdate(t.Context(), false); err != nil {
		t.Fatalf("unavailable Klipper blocked package update: %v", err)
	}
	_, err := p.prepareUpdate(t.Context(), true)
	var oe operationError
	if !errors.As(err, &oe) || oe.code != "printer_unavailable" || !strings.Contains(oe.message, "connection") {
		t.Fatal(err)
	}
}

func TestPackagesDoNotRequireKlipperOrReadyMotors(t *testing.T) {
	for _, change := range []struct {
		name string
		edit func(*printerStatus)
	}{
		{"motors_starting", func(s *printerStatus) { s.Status.Motor.Ready = false }},
		{"klipper_starting", func(s *printerStatus) { s.Status.Webhooks.State = "startup" }},
		{"klipper_shutdown", func(s *printerStatus) { s.Status.Webhooks.State = "shutdown" }},
		{"unknown_print_state", func(s *printerStatus) { s.Status.PrintStats.State = "" }},
	} {
		t.Run(change.name, func(t *testing.T) {
			status := readyUpdateStatus()
			change.edit(&status)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Errorf("unexpected save")
				}
				json.NewEncoder(w).Encode(map[string]any{"result": status})
			}))
			defer srv.Close()
			p := platform{moonraker: srv.URL}
			if _, err := p.prepareUpdate(t.Context(), false); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPackagesCheckKnownActivityEvenWhenKlipperIsNotReady(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*printerStatus)
	}{
		{"printing", func(s *printerStatus) { s.Status.PrintStats.State = "printing" }},
		{"paused", func(s *printerStatus) { s.Status.PrintStats.State = "paused" }},
		{"print_error", func(s *printerStatus) { s.Status.PrintStats.State = "error" }},
		{"filament", func(s *printerStatus) { s.Status.CFS.Pending = true }},
		{"homing", func(s *printerStatus) { s.Status.Motor.Homing = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status := readyUpdateStatus()
			status.Status.Webhooks.State = "shutdown"
			tc.change(&status)
			if updateBlockReason(status, false) == "" {
				t.Fatal("known activity was ignored")
			}
		})
	}
}

func TestActivePrintGatesHardwareAndUpdateBeforeIdleStateChanges(t *testing.T) {
	for _, value := range []string{"virtual_sdcard", "pause_resume", "print_watch", "startup_retry", "external_start", "box_running", "box_api", "manual_attendance"} {
		t.Run(value, func(t *testing.T) {
			s := readyUpdateStatus()
			switch value {
			case "virtual_sdcard":
				s.Status.VirtualSD.Active = true
			case "pause_resume":
				s.Status.PauseResume.Paused = true
			case "print_watch":
				s.Status.PrintWatch.Active = true
			case "startup_retry":
				s.Status.PrintWatch.StartupRetry = true
			case "external_start":
				s.Status.Box.Prompt.Start = true
			case "box_running":
				s.Status.Box.Operation.State = "running"
			case "box_api":
				s.Status.BoxAPI.Active = "request"
			case "manual_attendance":
				s.Status.Box.Prompt.Kind = "pull"
			}
			if idle(s) || updateBlockReason(s, false) == "" || updateBlockReason(s, true) == "" {
				t.Fatalf("accepted active job: %+v", s)
			}
			s = readyUpdateStatus()
			if !idle(s) || updateBlockReason(s, false) != "" || updateBlockReason(s, true) != "" {
				t.Fatal("idle controls did not recover")
			}
		})
	}
}

func TestPackageRepairFallbackRejectsLiveNativePrint(t *testing.T) {
	runtime := t.TempDir()
	if err := os.MkdirAll(filepath.Join(runtime, "klipper"), 0700); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", filepath.Join(runtime, "klipper", "klippy.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	p := platform{runtime: runtime}
	for _, activity := range []string{"sd", "external_start", "manual_attendance", "box_operation", "box_api", ""} {
		go func(activity string) {
			c, err := listener.Accept()
			if err != nil {
				return
			}
			defer c.Close()
			c.SetDeadline(time.Now().Add(time.Second))
			b := make([]byte, 4096)
			n, _ := c.Read(b)
			if !strings.Contains(string(b[:n]), `"virtual_sdcard":["is_active"]`) ||
				!strings.Contains(string(b[:n]), `"box":["operation","filament_prompt"]`) {
				t.Error("native update guard did not query SD activity")
			}
			msg := map[string]any{"id": 1, "result": map[string]any{"status": map[string]any{
				"virtual_sdcard": map[string]any{"is_active": activity == "sd"},
				"box": map[string]any{"filament_prompt": map[string]any{
					"start": activity == "external_start",
					"kind":  map[string]string{"external_start": "insert", "manual_attendance": "pull"}[activity],
				}, "operation": map[string]any{"state": map[string]string{"box_operation": "running"}[activity]}},
				"box_api":      map[string]any{"active_request_id": map[string]string{"box_api": "request"}[activity]},
				"print_stats":  map[string]any{"state": "standby"},
				"idle_timeout": map[string]any{"state": "Idle"},
			}}}
			raw, _ := json.Marshal(msg)
			c.Write(append(raw, 3))
		}(activity)
		_, err := p.prepareUpdate(t.Context(), false)
		if (err != nil) != (activity != "") {
			t.Fatalf("activity=%v err=%v", activity, err)
		}
	}
}
