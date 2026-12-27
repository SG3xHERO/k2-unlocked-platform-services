package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/bootfile"
	"github.com/carmanspb/k2-unlocked-platform-services/internal/timelapsecfg"
	"github.com/carmanspb/k2-unlocked-platform-services/internal/udisk"
)

func (p *platform) timelapseGet(context.Context) (any, error) {
	root, err := udisk.Open(p.mount, p.device)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return timelapseSetting(root, nil)
}
func (p *platform) timelapseSet(_ context.Context, args map[string]any) (any, error) {
	enabled, ok := args["enabled"].(bool)
	opening, editOpening := args["add_opening"].(bool)
	if (!ok && !editOpening) || len(args) != 1 {
		return nil, operationError{"invalid_params", "Expected one boolean, enabled or add_opening."}
	}
	root, err := udisk.Open(p.mount, p.device)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if editOpening {
		if err := setOpening(root, opening); err != nil {
			return nil, err
		}
		return timelapseSetting(root, nil)
	}
	return timelapseSetting(root, &enabled)
}

func timelapseSetting(root *os.Root, enabled *bool) (any, error) {
	const marker = ".k2-unlocked/timelapse.enabled"
	if enabled != nil {
		if *enabled {
			f, err := root.OpenFile(marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
			if err == nil {
				err = f.Close()
			}
			if err != nil && !errors.Is(err, os.ErrExist) {
				return nil, err
			}
		} else if err := root.Remove(marker); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	info, err := root.Lstat(marker)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	state := map[string]bool{"enabled": err == nil && info.Mode().IsRegular()}
	// Keep the recording switch usable if the separate config needs repair.
	if opening, err := timelapsecfg.Read(root); err == nil {
		state["add_opening"] = opening
	}
	return state, nil
}

func setOpening(root *os.Root, enabled bool) error {
	dir, err := bootfile.OpenDir(root, filepath.Dir(timelapsecfg.Path))
	if err != nil {
		return err
	}
	defer dir.Close()
	name := filepath.Base(timelapsecfg.Path)
	old, err := bootfile.Read(dir, name, timelapsecfg.Limit, false)
	if err != nil {
		return err
	}
	_, updated, err := timelapsecfg.Opening(old, &enabled)
	if err != nil || bytes.Equal(old, updated) {
		return err
	}
	return replaceManagedConfig(dir, name, old, updated)
}
