package main

import (
	"bytes"
	"encoding/json"
	"io"
	"strconv"
	"strings"
)

const maxPrintWatchConfig = 64 << 10

func printWatchSwitch(key string) bool {
	switch key {
	case "enabled", "failed_print_enabled", "no_extrusion_enabled":
		return true
	}
	return false
}

type printWatchCFGSwitch struct {
	value bool
	line  int
}

// Parse only the three feature switches, with the same section and boolean
// syntax as the service. A duplicate or invalid value is deliberately absent.
func printWatchCFGSwitches(data []byte) map[string]printWatchCFGSwitch {
	if len(data) > maxPrintWatchConfig {
		return nil
	}
	switches := map[string]printWatchCFGSwitch{}
	seen := map[string]bool{}
	section := false
	for i, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			if line != "[print_watch]" || section {
				return nil
			}
			section = true
			continue
		}
		key, value, found := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		if !printWatchSwitch(key) {
			continue
		}
		if !section {
			seen[key] = true
			delete(switches, key)
			continue
		}
		if seen[key] {
			delete(switches, key)
			continue
		}
		seen[key] = true
		parsed, err := strconv.ParseBool(strings.TrimSpace(value))
		if found && err == nil {
			switches[key] = printWatchCFGSwitch{parsed, i}
		}
	}
	if !section {
		return nil
	}
	return switches
}

// The old service also accepts legacy JSON. Walk the object instead of
// unmarshalling into a map, so duplicated keys cannot silently win.
func printWatchJSONSwitches(data []byte) map[string]bool {
	decoder := json.NewDecoder(bytes.NewReader(data))
	first, err := decoder.Token()
	if err != nil || first != json.Delim('{') {
		return nil
	}
	switches := map[string]bool{}
	seen := map[string]bool{}
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok {
			return nil
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil
		}
		// encoding/json accepts case-insensitive field names. Count aliases
		// together so a duplicate cannot override the intended switch.
		switch {
		case strings.EqualFold(key, "enabled"):
			key = "enabled"
		case strings.EqualFold(key, "failed_print_enabled"):
			key = "failed_print_enabled"
		case strings.EqualFold(key, "no_extrusion_enabled"):
			key = "no_extrusion_enabled"
		default:
			continue
		}
		if seen[key] {
			delete(switches, key)
			continue
		}
		seen[key] = true
		switch string(bytes.TrimSpace(value)) {
		case "true":
			switches[key] = true
		case "false":
			switches[key] = false
		}
	}
	end, err := decoder.Token()
	if err != nil || end != json.Delim('}') {
		return nil
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil
	}
	return switches
}

func printWatchSwitches(data []byte) map[string]bool {
	if len(data) > maxPrintWatchConfig {
		return nil
	}
	if bytes.HasPrefix(bytes.TrimSpace(data), []byte("{")) {
		return printWatchJSONSwitches(data)
	}
	switches := map[string]bool{}
	for key, value := range printWatchCFGSwitches(data) {
		switches[key] = value.value
	}
	return switches
}

// The bundled CFG remains authoritative. A switch must be recognized and
// unambiguous in both the old configuration and the current bundled CFG.
// Nothing else from the old configuration is transferred.
func transferPrintWatchSwitches(old, bundled []byte) []byte {
	switches := printWatchSwitches(old)
	destination := printWatchCFGSwitches(bundled)
	lines := strings.Split(string(bundled), "\n")
	for key, value := range switches {
		dest, ok := destination[key]
		if !ok || value == dest.value {
			continue
		}
		prefix, raw, _ := strings.Cut(lines[dest.line], "=")
		spacing := raw[:len(raw)-len(strings.TrimLeft(raw, " \t"))]
		trailing := raw[len(strings.TrimRight(raw, " \t\r")):]
		lines[dest.line] = prefix + "=" + spacing + strconv.FormatBool(value) + trailing
	}
	return []byte(strings.Join(lines, "\n"))
}
