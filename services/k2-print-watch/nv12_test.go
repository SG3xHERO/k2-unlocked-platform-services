package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

type bufferCloser struct{ bytes.Buffer }

func (*bufferCloser) Close() error { return nil }

func TestNV12FetchRejectsJPEG(t *testing.T) {
	var jpegRequests atomic.Int32
	camera := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/raw" {
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(bytes.Repeat([]byte{128}, nv12FrameSize))
			return
		}
		jpegRequests.Add(1)
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write([]byte{0xff, 0xd8, 0xff, 0xd9})
	}))
	defer camera.Close()
	s := newService(config{CameraTimeoutMS: 1000})
	frame, _, _, err := s.nextFrame(context.Background(), camera.URL+"/raw")
	if err != nil || len(frame) != nv12FrameSize || jpegRequests.Load() != 0 {
		t.Fatalf("NV12 fetch: bytes=%d error=%v", len(frame), err)
	}
	if _, _, _, err := s.nextFrame(context.Background(), camera.URL+"/jpeg"); err == nil {
		t.Fatal("accepted a JPEG camera response")
	}
}

func TestNV12RejectsWrongLength(t *testing.T) {
	camera := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(make([]byte, nv12FrameSize-1))
	}))
	defer camera.Close()
	s := newService(config{CameraTimeoutMS: 1000})
	if _, err := s.frameURL(context.Background(), camera.URL); err == nil {
		t.Fatal("accepted truncated NV12 frame")
	}
}

func TestRunnerNV12Framing(t *testing.T) {
	written := &bufferCloser{}
	r := &modelRunner{stdin: written, stdout: io.NopCloser(bytes.NewReader(make([]byte, 4)))}
	frame := make([]byte, nv12FrameSize)
	if _, err := r.infer(frame); err != nil {
		t.Fatal(err)
	}
	got := written.Bytes()
	if len(got) != 4+nv12FrameSize || binary.LittleEndian.Uint32(got[:4]) != uint32(nv12FrameSize)|nv12FrameFlag {
		t.Fatalf("wrong NV12 framing: bytes=%d header=%x", len(got), got[:4])
	}
}

func TestFailedPrintThresholdCapture(t *testing.T) {
	for _, test := range []struct {
		name         string
		confirmed    bool
		limit, saved int
		storageError bool
	}{
		{"unconfirmed", false, 2, 1, false},
		{"confirmed", true, 2, 2, false},
		{"confirmed-prior-limit-does-not-drop-alert", true, 1, 2, false},
		{"unavailable-storage", true, 2, 0, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := thresholdPrintFixture(t, test.confirmed, test.limit, test.storageError)
			if started, err := s.printStart(); !started || err != nil {
				t.Fatalf("start: %t, %v", started, err)
			}
			defer func() { _ = s.printEnd(context.Background()) }()
			if !s.layerStart() {
				t.Fatal("layer start rejected")
			}
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				status := s.status().FailedPrint
				if status.Frames >= 2 && (!test.confirmed || status.NotifyAccepted) {
					break
				}
				time.Sleep(time.Millisecond)
			}
			if err := s.printEnd(context.Background()); err != nil {
				t.Fatal(err)
			}
			status := s.status().FailedPrint
			alerts := 0
			if test.confirmed {
				alerts = 1
			}
			if status.Active || status.Frames != 2 || status.Alerts != alerts || status.ThresholdCapturedFrames != test.saved {
				t.Fatalf("unexpected status: %+v", status)
			}
			if (status.ThresholdCaptureError != "") != test.storageError {
				t.Fatalf("unexpected capture error: %+v", status)
			}
			if test.saved > 0 {
				checkThresholdPrintFiles(t, s, test.saved)
			}
		})
	}
}

func thresholdPrintFixture(t *testing.T, confirmed bool, limit int, storageError bool) *service {
	t.Helper()
	dir := t.TempDir()
	runner, model := filepath.Join(dir, "runner"), filepath.Join(dir, "model")
	second := "\\000\\000\\000\\300"
	if confirmed {
		second = "\\000\\000\\000\\100"
	}
	script := "#!/bin/sh\nprintf R\nhead -c 345604 >/dev/null\nprintf '\\000\\000\\000\\100'\nhead -c 345604 >/dev/null\nprintf '" + second + "'\n"
	if err := os.WriteFile(runner, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{".param", ".bin"} {
		if err := os.WriteFile(model+suffix, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var requests atomic.Int32
	camera := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			_, _ = w.Write([]byte(`{"result":{"accepted":true}}`))
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(bytes.Repeat([]byte{byte(requests.Add(1))}, nv12FrameSize))
	}))
	t.Cleanup(camera.Close)
	captureDir := filepath.Join(dir, "captures")
	if err := os.Mkdir(captureDir, 0700); err != nil {
		t.Fatal(err)
	}
	s := newService(config{
		RunnerPath: runner, PrintModelPath: model, PrintCameraNV12URL: camera.URL,
		PrintResultURL: camera.URL, PrintEnabled: true, PrintThreshold: 0.67, CaptureIntervalMS: 5000,
		PrintThresholdCaptureDir: captureDir, CaptureMaxFrames: limit,
		CameraTimeoutMS: 1000, PrintInferenceTimeoutMS: 1000, ModelLoadTimeoutMS: 1000, ResultTimeoutMS: 1000,
	})
	s.evidenceOpen = func() (*evidenceStore, error) {
		if storageError {
			return nil, fmt.Errorf("UDISK unavailable")
		}
		root, err := os.OpenRoot(captureDir)
		if err != nil {
			return nil, err
		}
		return &evidenceStore{root: root, space: func(*os.Root) (uint64, error) { return 1 << 30, nil }}, nil
	}
	return s
}

func checkThresholdPrintFiles(t *testing.T, s *service, count int) {
	t.Helper()
	store, err := s.evidenceOpen()
	if err != nil {
		t.Fatal(err)
	}
	defer store.root.Close()
	var frames int
	for _, bucket := range []string{"samples", "alerts"} {
		dir, err := store.root.Open(bucket)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		entries, err := dir.ReadDir(-1)
		dir.Close()
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			f, err := store.root.Open(bucket + "/" + entry.Name())
			if err != nil {
				t.Fatal(err)
			}
			info, _ := f.Stat()
			archive, err := zip.NewReader(f, info.Size())
			if err != nil {
				t.Fatal(err)
			}
			for _, member := range archive.File {
				if member.Name == "summary.json" {
					continue
				}
				r, err := member.Open()
				if err != nil {
					t.Fatal(err)
				}
				raw, err := io.ReadAll(r)
				r.Close()
				if err != nil {
					t.Fatal(err)
				}
				frames++
				if !bytes.Equal(raw, bytes.Repeat([]byte{byte(frames)}, nv12FrameSize)) {
					t.Fatalf("wrong input %s", member.Name)
				}
			}
			f.Close()
		}
	}
	if frames != count {
		t.Fatalf("saved %d frames want %d", frames, count)
	}
}

func TestNV12AlertCaptureSavesTriggerBytesAfterNotification(t *testing.T) {
	dir := t.TempDir()
	captureRoot := filepath.Join(dir, "alerts")
	runner := filepath.Join(dir, "runner")
	script := `#!/bin/sh
printf R
head -c 345604 >/dev/null
printf '\000\000\000\300'
head -c 345604 >/dev/null
printf '\000\000\000\100'
head -c 345604 >/dev/null
printf '\000\000\000\100'
`
	if err := os.WriteFile(runner, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	camera := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/nv12" {
			t.Errorf("requested %s instead of NV12", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(bytes.Repeat([]byte{byte(requests.Add(1))}, nv12FrameSize))
	}))
	defer camera.Close()
	result := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := os.Stat(captureRoot); !os.IsNotExist(err) {
			t.Errorf("capture directory touched before notification: %v", err)
		}
		_, _ = io.WriteString(w, `{"result":{"accepted":true}}`)
	}))
	defer result.Close()
	s := newService(config{
		RunnerPath: runner, ModelPath: filepath.Join(dir, "weights"),
		CameraNV12URL:   camera.URL + "/nv12",
		AlertCaptureDir: captureRoot, ResultURL: result.URL, Enabled: true, Threshold: 0.75,
		CameraTimeoutMS: 1000, InferenceTimeoutMS: 1000, ModelLoadTimeoutMS: 1000, ResultTimeoutMS: 1000,
	})
	s.evidenceOpen = func() (*evidenceStore, error) {
		if err := os.MkdirAll(captureRoot, 0700); err != nil {
			return nil, err
		}
		root, err := os.OpenRoot(captureRoot)
		if err != nil {
			return nil, err
		}
		return &evidenceStore{root: root, space: func(*os.Root) (uint64, error) { return 1 << 30, nil }}, nil
	}
	for _, suffix := range []string{".param", ".bin"} {
		if err := os.WriteFile(s.config.ModelPath+suffix, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if started, err := s.start(context.Background()); err != nil || !started {
		t.Fatalf("start: %t, %v", started, err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for s.status().Active && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	status := s.status()
	captured := status.Metrics
	if status.Active || captured.Frames != 3 || !captured.NotifyAccepted || captured.AlertCaptureDir == "" {
		t.Fatalf("missing NV12 capture: %+v", status)
	}
	file, err := zip.OpenReader(filepath.Join(captureRoot, "alerts", latestBedAlert))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	for i, name := range []string{"frame-0002.nv12", "frame-0003.nv12"} {
		r, err := file.Open(name)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(r)
		r.Close()
		if err != nil || !bytes.Equal(data, bytes.Repeat([]byte{byte(i + 2)}, nv12FrameSize)) {
			t.Fatalf("wrong input %s", name)
		}
	}
	r, err := file.Open("summary.json")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var summary evidenceSummary
	if err = json.NewDecoder(r).Decode(&summary); err != nil {
		t.Fatal(err)
	}
	if summary.Threshold != 0.75 || !summary.NotifyAccepted || !summary.Confirmed || len(summary.Frames) != 2 ||
		summary.Frames[0].Number != 2 || summary.Frames[1].Number != 3 || len(summary.ModelSHA256) != 64 {
		t.Fatalf("wrong capture metadata: %+v", summary)
	}
}
