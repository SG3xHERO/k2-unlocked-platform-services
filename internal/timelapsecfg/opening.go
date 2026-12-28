// Package timelapsecfg shares the live opening preference between K2 System and the recorder.
package timelapsecfg

import (
	"bytes"
	"errors"
	"os"
	"strconv"
	"strings"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/bootfile"
)

const Path = ".k2-unlocked/printer_data/config/k2-unlocked-services/timelapse.cfg"
const Limit = 16 << 10

func Read(root *os.Root) (bool, error) {
	data, err := bootfile.Read(root, Path, Limit, false)
	if err != nil {
		return true, err
	}
	enabled, _, err := Opening(data, nil)
	return enabled, err
}

// Opening edits only the boolean token, retaining comments and line endings.
// A missing option in a previously provisioned file means enabled.
func Opening(data []byte, set *bool) (bool, []byte, error) {
	enabled, section := true, false
	start, end, offset := -1, 0, 0
	for line := range strings.SplitAfterSeq(string(data), "\n") {
		raw, _, _ := strings.Cut(line, "#")
		s := strings.TrimSpace(raw)
		if s == "[timelapse]" && !section {
			section = true
		} else if s != "" {
			key, value, ok := strings.Cut(raw, "=")
			if !section || !ok || strings.HasPrefix(s, "[") {
				return true, nil, errors.New("invalid timelapse.cfg")
			}
			if strings.TrimSpace(key) == "add_opening" {
				token := strings.TrimSpace(value)
				if start >= 0 || (token != "true" && token != "false") {
					return true, nil, errors.New("invalid or duplicate add_opening")
				}
				enabled = token == "true"
				start = offset + len(key) + 1 + strings.Index(value, token)
				end = start + len(token)
			}
		}
		offset += len(line)
	}
	if !section {
		return true, nil, errors.New("missing [timelapse]")
	}
	if set == nil || enabled == *set {
		return enabled, data, nil
	}
	value := strconv.FormatBool(*set)
	var result []byte
	if start >= 0 {
		result = append(append(append([]byte{}, data[:start]...), value...), data[end:]...)
	} else {
		newline := "\n"
		if bytes.Contains(data, []byte("\r\n")) {
			newline = "\r\n"
		}
		result = bytes.Clone(data)
		if !bytes.HasSuffix(data, []byte("\n")) {
			result = append(result, newline...)
		}
		result = append(result, "add_opening = "+value+newline...)
	}
	if len(result) > Limit {
		return true, nil, errors.New("timelapse.cfg exceeds size limit")
	}
	return *set, result, nil
}
