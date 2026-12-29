package main

import (
	"archive/zip"
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"
)

var errLegacyProtected = errors.New("protected or incomplete legacy evidence exceeds retention budget; export and review it")

var (
	legacyDirName   = regexp.MustCompile(`^failed-print-threshold-[A-Z2-7]{26}$`)
	legacyFrameName = regexp.MustCompile(`^frame-[0-9]{4,}\.nv12$`)
)

type legacyCapture struct {
	name      string
	files     []string
	bytes     int64
	completed bool
	actual    bool
	modified  time.Time
}

type legacyInventory struct {
	root     *os.Root
	sessions []legacyCapture
}

// Only the former default service-owned directory is eligible for migration.
// Custom exports and arbitrary paths are never included in automatic deletion.
func readLegacyEvidence(base *os.Root) (*legacyInventory, error) {
	inventory := &legacyInventory{}
	if base == nil {
		return inventory, nil
	}
	info, err := base.Lstat("failed-print-threshold")
	if os.IsNotExist(err) {
		return inventory, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("legacy evidence directory is not a real directory")
	}
	root, err := base.OpenRoot("failed-print-threshold")
	if err != nil {
		return nil, err
	}
	inventory.root = root
	fail := true
	defer func() {
		if fail {
			root.Close()
		}
	}()
	dir, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	count := 0
	for {
		entries, readErr := dir.ReadDir(64)
		for _, entry := range entries {
			count++
			if count > 4096 {
				return nil, errors.New("legacy evidence entry limit")
			}
			// Fail closed on unknown material in the service-owned directory,
			// rather than deleting or ignoring a potentially oversized corpus.
			if !legacyDirName.MatchString(entry.Name()) || !entry.IsDir() {
				return nil, errors.New("unknown legacy evidence; export and review before capture")
			}
			session, err := inspectLegacySession(root, entry.Name())
			if err != nil {
				return nil, err
			}
			inventory.sessions = append(inventory.sessions, session)
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return nil, readErr
		}
	}
	sort.Slice(inventory.sessions, func(i, j int) bool { return inventory.sessions[i].modified.Before(inventory.sessions[j].modified) })
	fail = false
	return inventory, nil
}

func inspectLegacySession(root *os.Root, name string) (legacyCapture, error) {
	session := legacyCapture{name: name}
	sub, err := root.OpenRoot(name)
	if err != nil {
		return session, err
	}
	defer sub.Close()
	dirInfo, err := sub.Stat(".")
	if err != nil {
		return session, err
	}
	session.modified = dirInfo.ModTime()
	dir, err := sub.Open(".")
	if err != nil {
		return session, err
	}
	defer dir.Close()
	frames := map[string]bool{}
	completeShape := dirInfo.Mode().Perm() == 0700
	hasManifest, hasSummary := false, false
	for {
		entries, readErr := dir.ReadDir(64)
		for _, entry := range entries {
			if len(session.files) > 4096 {
				return session, errors.New("legacy evidence file limit")
			}
			info, err := entry.Info()
			if err != nil {
				return session, err
			}
			if !info.Mode().IsRegular() {
				return session, errors.New("unknown nested legacy evidence; export and review before capture")
			}
			session.bytes += storageBytes(info)
			session.files = append(session.files, entry.Name())
			if info.Mode().Perm() != 0600 {
				completeShape = false
			}
			switch {
			case entry.Name() == "frames.jsonl" && info.Size() <= 512*(8<<10):
				hasManifest = true
			case entry.Name() == "summary.json" && info.Size() <= 64<<10:
				hasSummary = true
				session.modified = info.ModTime()
			case legacyFrameName.MatchString(entry.Name()) && info.Size() == nv12FrameSize:
				frames[entry.Name()] = true
			default:
				completeShape = false
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return session, readErr
		}
	}
	if !completeShape || !hasManifest || !hasSummary || len(frames) == 0 {
		return session, nil
	}
	f, err := sub.Open("summary.json")
	if err != nil {
		return session, err
	}
	var summary struct {
		Threshold float64           `json:"threshold"`
		Status    failedPrintStatus `json:"status"`
	}
	err = json.NewDecoder(io.LimitReader(f, 64<<10)).Decode(&summary)
	f.Close()
	if err != nil || summary.Threshold < 0 || summary.Threshold > 1 || summary.Status.ThresholdCapturedFrames != len(frames) {
		return session, nil
	}
	f, err = sub.Open("frames.jsonl")
	if err != nil {
		return session, err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 4096), 8<<10)
	for scanner.Scan() {
		var frame frameTrace
		if json.Unmarshal(scanner.Bytes(), &frame) != nil || frame.FrameFormat != "nv12" ||
			frame.FrameBytes != nv12FrameSize || frame.ImageFile != fmt.Sprintf("frame-%04d.nv12", frame.Number) ||
			!frames[frame.ImageFile] {
			return session, nil
		}
		delete(frames, frame.ImageFile)
	}
	if scanner.Err() != nil || len(frames) != 0 {
		return session, nil
	}
	session.completed = true
	session.actual = summary.Status.Alerts > 0 && summary.Status.NotifyAccepted
	return session, nil
}

// Rotate only strictly proven complete captures. A previously accepted actual
// alert is kept until a new-format confirmed alert exists; the old summary
// cannot reliably identify its exact model or triggering pair after resume.
func (i *legacyInventory) trim(budget int64, haveNewAlert bool) (int64, error) {
	var used int64
	protect := ""
	for _, session := range i.sessions {
		used += session.bytes
		if session.completed && session.actual && !haveNewAlert {
			protect = session.name
		}
	}
	for _, session := range i.sessions {
		if used <= budget {
			break
		}
		if !session.completed || session.name == protect {
			continue
		}
		// Revalidate immediately before deleting only known regular members.
		current, err := inspectLegacySession(i.root, session.name)
		if err != nil || !current.completed || current.bytes != session.bytes {
			return used, errors.New("legacy evidence changed during rotation")
		}
		sub, err := i.root.OpenRoot(session.name)
		if err != nil {
			return used, err
		}
		for _, file := range current.files {
			if err = sub.Remove(file); err != nil {
				sub.Close()
				return used, err
			}
		}
		sub.Close()
		if err = i.root.Remove(session.name); err != nil {
			return used, err
		}
		used -= session.bytes
	}
	if used > budget {
		return used, errLegacyProtected
	}
	return used, nil
}

func (i *legacyInventory) close() {
	if i.root != nil {
		i.root.Close()
	}
}

func hasNewFailedAlert(root *os.Root) bool {
	dir, err := root.Open("alerts")
	if err != nil {
		return false
	}
	defer dir.Close()
	for {
		batch, err := dir.ReadDir(64)
		for _, entry := range batch {
			if strings.HasPrefix(entry.Name(), "alert-") && evidenceName.MatchString(entry.Name()) && entry.Type().IsRegular() {
				info, e := entry.Info()
				if e == nil && ownedEvidence(root, "alerts/"+entry.Name(), info.Size()) {
					return true
				}
			}
		}
		if err != nil {
			return false
		}
	}
}

// The earlier latest-bed pair archive was developed before this shared
// store. Preserve it and reserve its actual bytes until a new complete
// bed pair exists. An unknown/manual directory is never aged out.
func legacyBedBytes(base, newRoot *os.Root) (int64, error) {
	if base == nil {
		return 0, nil
	}
	info, err := base.Lstat("bed-debris")
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if !info.IsDir() {
		return 0, errors.New("unsafe legacy bed evidence directory")
	}
	root, err := base.OpenRoot("bed-debris")
	if err != nil {
		return 0, err
	}
	defer root.Close()
	dir, err := root.Open(".")
	if err != nil {
		return 0, err
	}
	defer dir.Close()
	entries, err := dir.ReadDir(2)
	if err != nil && !errors.Is(err, io.EOF) {
		return 0, err
	}
	if len(entries) == 0 {
		return 0, nil
	}
	if len(entries) != 1 || entries[0].Name() != latestBedAlert {
		return 0, errors.New("unknown legacy bed evidence; export and review before capture")
	}
	info, err = entries[0].Info()
	if err != nil {
		return 0, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || !validLegacyBed(root, info.Size()) {
		return 0, errors.New("unverified legacy bed archive; export and review before capture")
	}
	path := "alerts/" + latestBedAlert
	if newInfo, err := newRoot.Lstat(path); err == nil && newInfo.Mode().IsRegular() && ownedEvidence(newRoot, path, newInfo.Size()) {
		if err = root.Remove(latestBedAlert); err != nil {
			return 0, err
		}
		return 0, nil
	}
	return storageBytes(info), nil
}

func validLegacyBed(root *os.Root, size int64) bool {
	if size <= 0 || size > 2*nv12FrameSize+(64<<10)+4096 {
		return false
	}
	file, err := root.Open(latestBedAlert)
	if err != nil {
		return false
	}
	defer file.Close()
	z, err := zip.NewReader(file, size)
	if err != nil || len(z.File) != 3 {
		return false
	}
	names := map[string]bool{}
	var summary struct {
		Threshold float64
		Metrics   metrics
	}
	hasMeta := false
	for _, member := range z.File {
		if !member.Mode().IsRegular() || member.Method != zip.Store {
			return false
		}
		if member.Name == "summary.json" {
			if hasMeta || member.UncompressedSize64 > 64<<10 {
				return false
			}
			r, err := member.Open()
			if err != nil {
				return false
			}
			err = json.NewDecoder(io.LimitReader(r, 64<<10)).Decode(&summary)
			r.Close()
			if err != nil {
				return false
			}
			hasMeta = true
		} else {
			if !legacyFrameName.MatchString(member.Name) || member.UncompressedSize64 != nv12FrameSize || names[member.Name] {
				return false
			}
			names[member.Name] = true
		}
	}
	if !hasMeta || len(summary.Metrics.AlertFrames) != 2 || summary.Threshold < 0 || summary.Threshold > 1 {
		return false
	}
	for _, frame := range summary.Metrics.AlertFrames {
		if !names[fmt.Sprintf("frame-%04d.nv12", frame.Number)] || frame.Score < summary.Threshold {
			return false
		}
	}
	return true
}
