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

func printWatchCapture(key string) bool {
	return key == "failed_print_threshold_capture_dir" ||
		key == "bed_debris_alert_capture_dir"
}

func printWatchSetting(key string) bool {
	return printWatchSwitch(key) || printWatchCapture(key)
}

type printWatchCFGSetting struct {
	value string
	line  int
}

// Parse only managed switches and evidence controls, using the service
// syntax. A duplicate or invalid switch is deliberately absent.
func printWatchCFGSettings(data []byte) map[string]printWatchCFGSetting {
	if len(data) > maxPrintWatchConfig {
		return nil
	}
	switches := map[string]printWatchCFGSetting{}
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
		if !printWatchSetting(key) {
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
		if printWatchCapture(key) {
			if found {
				switches[key] = printWatchCFGSetting{strings.TrimSpace(value), i}
			}
			continue
		}
		parsed, err := strconv.ParseBool(strings.TrimSpace(value))
		if found && err == nil {
			switches[key] = printWatchCFGSetting{strconv.FormatBool(parsed), i}
		}
	}
	if !section {
		return nil
	}
	return switches
}

// The old service also accepts legacy JSON. Walk the object instead of
// unmarshalling into a map, so duplicated keys cannot silently win.
func printWatchJSONSettings(data []byte) map[string]string {
	decoder := json.NewDecoder(bytes.NewReader(data))
	first, err := decoder.Token()
	if err != nil || first != json.Delim('{') {
		return nil
	}
	switches := map[string]string{}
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
		key = strings.ToLower(key)
		if !printWatchSetting(key) {
			continue
		}
		if seen[key] {
			delete(switches, key)
			continue
		}
		seen[key] = true
		raw := string(bytes.TrimSpace(value))
		if printWatchCapture(key) {
			if raw == `""` {
				switches[key] = ""
			}
		} else if raw == "true" || raw == "false" {
			switches[key] = raw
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

func printWatchSettings(data []byte) map[string]string {
	if len(data) > maxPrintWatchConfig {
		return nil
	}
	if bytes.HasPrefix(bytes.TrimSpace(data), []byte("{")) {
		return printWatchJSONSettings(data)
	}
	switches := map[string]string{}
	for key, value := range printWatchCFGSettings(data) {
		switches[key] = value.value
	}
	return switches
}

// The bundled CFG remains authoritative. Transfer validated detector switches
// and explicit evidence opt-outs only, never old nonempty capture paths.
func transferPrintWatchSettings(old, bundled []byte) []byte {
	switches := printWatchSettings(old)
	destination := printWatchCFGSettings(bundled)
	lines := strings.Split(string(bundled), "\n")
	for key, value := range switches {
		dest, ok := destination[key]
		if !ok || value == dest.value || (printWatchCapture(key) && value != "") {
			continue
		}
		prefix, raw, _ := strings.Cut(lines[dest.line], "=")
		spacing := raw[:len(raw)-len(strings.TrimLeft(raw, " \t"))]
		trailing := raw[len(strings.TrimRight(raw, " \t\r")):]
		lines[dest.line] = prefix + "=" + spacing + value + trailing
	}
	return []byte(strings.Join(lines, "\n"))
}
