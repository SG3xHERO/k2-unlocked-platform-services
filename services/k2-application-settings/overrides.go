package main

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Only these package-owned hardware switches are written by hardware.patch.
var managedHardware = []string{"dxc2", "micro-swiss-flowtech", "cartographer"}

func hardwareInclude(name string) *regexp.Regexp {
	return regexp.MustCompile(`^([ \t]*)(#[ \t]*)?(\[include[ \t]+` + regexp.QuoteMeta(name) + `\.cfg\][ \t]*(?:[#;].*)?)$`)
}

type managedField struct{ section, key string }

type fieldValue struct {
	value string
	line  int
	count int
}

// Parse only option syntax. Invalid/unknown previous contents are not carried
// into a managed file. Duplicate recognized settings are ambiguous and absent.
// Commented options are considered only in the new package template.
func managedFields(lines []string, template bool) (map[managedField]fieldValue, map[string]int) {
	fields := map[managedField]fieldValue{}
	headers := map[string]int{}
	section := ""
	for i, raw := range lines {
		line := strings.TrimSpace(raw)
		if template && strings.HasPrefix(line, "#") {
			line = strings.TrimSpace(strings.TrimPrefix(line, "#"))
		}
		line = strings.TrimSpace(configLine(line))
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") {
			section = ""
			if strings.HasSuffix(line, "]") {
				section = strings.TrimSpace(line[1 : len(line)-1])
				headers[section] = i
			}
			continue
		}
		at := strings.IndexAny(line, ":=")
		if section == "" || at < 0 {
			continue
		}
		key := managedField{section, strings.ToLower(strings.TrimSpace(line[:at]))}
		prev := fields[key]
		fields[key] = fieldValue{strings.TrimSpace(line[at+1:]), i, prev.count + 1}
	}
	return fields, headers
}

func validBool(value string) (string, bool) {
	switch strings.ToLower(value) {
	case "true", "yes", "on", "1":
		return "True", true
	case "false", "no", "off", "0":
		return "False", true
	default:
		return "", false
	}
}

func setManagedLine(raw, key, value string) string {
	line := strings.TrimRight(raw, "\r\n")
	ending := raw[len(line):]
	line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "#"))
	comment := ""
	if at := strings.IndexAny(line, "#;"); at >= 0 {
		comment = "  " + strings.TrimSpace(line[at:])
	}
	return key + ": " + value + comment + ending
}

func preserveOverrides(old, bundled []byte) ([]byte, error) {
	lines := strings.SplitAfter(string(bundled), "\n")
	previous := strings.SplitAfter(string(old), "\n")
	for _, name := range managedHardware {
		include := hardwareInclude(name)
		count, enabled := 0, false
		for _, line := range previous {
			if m := include.FindStringSubmatch(strings.TrimRight(line, "\r\n")); m != nil {
				count++
				enabled = m[2] == ""
			}
		}
		if count != 1 {
			continue
		}
		for i, raw := range lines {
			line := strings.TrimRight(raw, "\r\n")
			if m := include.FindStringSubmatch(line); m != nil {
				prefix := "# "
				if enabled {
					prefix = ""
				}
				lines[i] = m[1] + prefix + m[3] + raw[len(line):]
			}
		}
	}
	// The released template documents one additional supported reader switch.
	key := managedField{"external_rfid_reader", "enabled"}
	oldFields, _ := managedFields(previous, false)
	newFields, newHeaders := managedFields(lines, true)
	if from, to := oldFields[key], newFields[key]; from.count == 1 && to.count == 1 {
		if value, ok := validBool(from.value); ok {
			i := newHeaders[key.section]
			line := strings.TrimRight(lines[i], "\r\n")
			lines[i] = "[" + key.section + "]" + lines[i][len(line):]
			lines[to.line] = setManagedLine(lines[to.line], key.key, value)
		}
	}
	return []byte(strings.Join(lines, "")), nil
}

func managedNumbers(value string, count int) ([]float64, bool) {
	parts := strings.Split(value, ",")
	if len(parts) != count {
		return nil, false
	}
	result := make([]float64, count)
	for i, part := range parts {
		n, err := strconv.ParseFloat(strings.TrimSpace(part), 64)
		if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
			return nil, false
		}
		result[i] = n
	}
	return result, true
}

// These four fields are the only Cartographer values accepted by hardware.patch.
// Offsets and scan bounds form one geometry tuple; avoid mixing a damaged or
// partial old tuple with the new model defaults.
func preserveCartographer(old, bundled []byte) ([]byte, error) {
	lines := strings.SplitAfter(string(bundled), "\n")
	previous, _ := managedFields(strings.SplitAfter(string(old), "\n"), false)
	defaults, _ := managedFields(lines, false)
	keys := []managedField{{"cartographer", "x_offset"}, {"cartographer", "y_offset"}, {"bed_mesh", "mesh_min"}, {"bed_mesh", "mesh_max"}}
	values := make([][]float64, len(keys))
	fallback := make([][]float64, len(keys))
	for i, key := range keys {
		count := 1
		if i >= 2 {
			count = 2
		}
		from, to := previous[key], defaults[key]
		value, ok := managedNumbers(from.value, count)
		if from.count != 1 || to.count != 1 || !ok {
			return bundled, nil
		}
		values[i] = value
		fallback[i], _ = managedNumbers(to.value, count)
	}
	if values[2][0] >= values[3][0] || values[2][1] >= values[3][1] {
		return bundled, nil
	}
	for i, key := range keys {
		value := values[i]
		formatted := strconv.FormatFloat(value[0], 'f', -1, 64)
		if len(value) == 2 {
			formatted = fmt.Sprintf("%g, %g", value[0], value[1])
		}
		if !slices.Equal(value, fallback[i]) {
			to := defaults[key]
			lines[to.line] = setManagedLine(lines[to.line], key.key, formatted)
		}
	}
	return []byte(strings.Join(lines, "")), nil
}
