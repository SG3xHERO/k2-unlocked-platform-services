package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestGcodeTreePreservesFilesAndRepairsStockFolders(t *testing.T) {
	mount := t.TempDir()
	root, err := os.OpenRoot(mount)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	const library = "printer_data/gcodes"
	for _, path := range []string{library + "/jobs/sub", library + "/.thumbs", "outside"} {
		if err := root.MkdirAll(path, 0755); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{library + "/jobs/sub/stock.gcode", library + "/.thumbs/stock.png", "outside/keep.png"} {
		if err := root.WriteFile(path, []byte("preserve"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if err := root.Link("outside/keep.png", library+"/.thumbs/hard.png"); err != nil {
		t.Fatal(err)
	}
	if err := root.Symlink(filepath.Join(mount, "outside"), library+"/linked"); err != nil {
		t.Fatal(err)
	}
	if err := root.Symlink(filepath.Join(mount, "outside/keep.png"), library+"/.thumbs/linked.png"); err != nil {
		t.Fatal(err)
	}
	permission := sharedPermission{mode: fs.ModeSetgid | 0775, uid: os.Geteuid(), gid: os.Getegid(), gcodeTree: true}
	plan := layout{shared: []string{"printer_data", library}, sharedPermissions: map[string]sharedPermission{library: permission}}
	for range 2 {
		if err := repair(root, mount, os.Geteuid(), os.Getegid(), plan); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{library, library + "/jobs", library + "/jobs/sub", library + "/.thumbs"} {
		info, err := root.Stat(path)
		if err != nil || info.Mode()&(fs.ModePerm|fs.ModeSetgid) != fs.ModeSetgid|0775 {
			t.Fatalf("directory %s not repaired: %v %v", path, info, err)
		}
	}
	for path, mode := range map[string]fs.FileMode{
		library + "/jobs/sub/stock.gcode": 0644, library + "/.thumbs/stock.png": 0664,
		library + "/.thumbs/hard.png": 0644, "outside/keep.png": 0644,
	} {
		info, err := root.Stat(path)
		if err != nil || info.Mode().Perm() != mode {
			t.Fatalf("%s: expected %04o, got %v %v", path, mode, info, err)
		}
		data, err := root.ReadFile(path)
		if err != nil || string(data) != "preserve" {
			t.Fatalf("%s content changed: %q %v", path, data, err)
		}
	}
	for _, path := range []string{library + "/linked", library + "/.thumbs/linked.png"} {
		info, err := root.Lstat(path)
		if err != nil || info.Mode()&fs.ModeSymlink == 0 {
			t.Fatalf("link %s was changed", path)
		}
	}
}
