package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/bootfile"
)

// Only the shared G-code library opts into this repair. Stock runs as root
// and can leave existing job folders and generated thumbnails unwritable by
// Moonraker. Preserve normal files, links and anything on another filesystem.
func repairGcodeTree(parent *os.Root, name string, permission sharedPermission) error {
	root, err := bootfile.OpenDir(parent, name)
	if err != nil {
		return err
	}
	defer root.Close()
	info, err := root.Stat(".")
	if err != nil {
		return err
	}
	return repairGcodeChildren(root, info.Sys().(*syscall.Stat_t).Dev, permission, false)
}

func repairGcodeChildren(root *os.Root, device uint64, permission sharedPermission, thumbnails bool) error {
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() && !(thumbnails && entry.Type().IsRegular() && isThumbnail(entry.Name())) {
			continue
		}
		info, err := root.Lstat(entry.Name())
		if err != nil {
			return err
		}
		if info.Sys().(*syscall.Stat_t).Dev != device {
			continue
		}
		if info.IsDir() {
			if err := repairGcodeDirectory(root, entry.Name(), device, permission); err != nil {
				return err
			}
		} else if thumbnails && info.Mode().IsRegular() && isThumbnail(entry.Name()) {
			if err := repairThumbnail(root, entry.Name(), device, permission.gid); err != nil {
				return err
			}
		}
	}
	return nil
}

func repairGcodeDirectory(parent *os.Root, name string, device uint64, permission sharedPermission) error {
	child, err := bootfile.OpenDir(parent, name)
	if err != nil {
		return err
	}
	defer child.Close()
	handle, err := child.Open(".")
	if err != nil {
		return err
	}
	defer handle.Close()
	info, err := handle.Stat()
	if err != nil {
		return err
	}
	owner := info.Sys().(*syscall.Stat_t)
	if owner.Dev != device {
		return nil
	}
	// Keep existing owner and public access bits. Grant the shared service
	// group access and make new entries inherit that group.
	mode := info.Mode()&(fs.ModePerm|fs.ModeSticky) | fs.ModeSetgid | 0070
	if int(owner.Gid) != permission.gid {
		if err := handle.Chown(-1, permission.gid); err != nil {
			return err
		}
	}
	if info.Mode()&(fs.ModePerm|fs.ModeSetgid|fs.ModeSticky) != mode || int(owner.Gid) != permission.gid {
		if err := handle.Chmod(mode); err != nil {
			return err
		}
	}
	return repairGcodeChildren(child, device, permission, name == ".thumbs")
}

func isThumbnail(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".png", ".jpg", ".jpeg", ".webp":
		return true
	}
	return false
}

func repairThumbnail(root *os.Root, name string, device uint64, gid int) error {
	handle, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer handle.Close()
	info, err := handle.Stat()
	if err != nil {
		return err
	}
	owner := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || owner.Dev != device || owner.Nlink != 1 {
		return nil
	}
	if int(owner.Gid) != gid {
		if err := handle.Chown(-1, gid); err != nil {
			return err
		}
	}
	mode := info.Mode().Perm() | 0060
	if info.Mode().Perm() != mode {
		return handle.Chmod(mode)
	}
	return nil
}
