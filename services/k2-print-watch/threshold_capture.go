package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/udisk"
)

const (
	thresholdCaptureBase       = udisk.Mount + "/.k2-unlocked/scratch/print-watch"
	defaultThresholdCaptureDir = thresholdCaptureBase + "/failed-print-threshold"
	defaultBedAlertDir         = thresholdCaptureBase + "/bed-debris"
)

func validThresholdCaptureDir(path string) bool {
	return filepath.IsAbs(path) && strings.HasPrefix(filepath.Clean(path), thresholdCaptureBase+"/")
}

func openCaptureRoot(path string) (*os.Root, error) {
	if path != thresholdCaptureBase && !validThresholdCaptureDir(path) {
		return nil, fmt.Errorf("capture must be inside %s", thresholdCaptureBase)
	}
	// Verify the real writable partition before creating anything. Rooted access
	// also prevents a configured symlink from redirecting writes to /tmp.
	udiskRoot, err := udisk.Open(udisk.Mount, udisk.Device)
	if err != nil {
		return nil, err
	}
	defer udiskRoot.Close()
	relative, err := filepath.Rel(udisk.Mount, filepath.Clean(path))
	if err != nil {
		return nil, err
	}
	pathPart := ""
	for _, part := range strings.Split(relative, string(filepath.Separator)) {
		pathPart = filepath.Join(pathPart, part)
		info, err := udiskRoot.Lstat(pathPart)
		if os.IsNotExist(err) {
			if err = udiskRoot.Mkdir(pathPart, 0700); err != nil {
				return nil, err
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, errors.New("capture path is not a real directory")
		}
	}
	root, err := udiskRoot.OpenRoot(relative)
	if err != nil {
		return nil, err
	}
	mountInfo, mountErr := udiskRoot.Stat(".")
	info, statErr := root.Stat(".")
	if mountErr != nil || statErr != nil || info.Sys().(*syscall.Stat_t).Dev != mountInfo.Sys().(*syscall.Stat_t).Dev {
		root.Close()
		return nil, errors.New("capture directory is not on UDISK")
	}
	return root, nil
}

func thresholdDiskSpace(root *os.Root) (uint64, error) {
	dir, err := root.Open(".")
	if err != nil {
		return 0, err
	}
	defer dir.Close()
	var stat syscall.Statfs_t
	if err := syscall.Fstatfs(int(dir.Fd()), &stat); err != nil {
		return 0, err
	}
	if stat.Type != 0xef53 { // UDISK is ext4; never capture on a RAM filesystem.
		return 0, errors.New("threshold capture requires the UDISK ext4 filesystem")
	}
	return stat.Bavail * uint64(stat.Bsize), nil
}
