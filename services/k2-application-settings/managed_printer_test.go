package main

import (
	"strings"
	"testing"
	"time"
)

const cartographerDefaults = `[mcu cartographer]
serial: /dev/k2-cartographer
[cartographer]
x_offset: 0.00
y_offset: -21.00
[cartographer scan]
mesh_direction: x
mesh_max_corner_radius: 5
[bed_mesh]
mesh_min: 15, 29
mesh_max: 335, 334
horizontal_move_z: 5
`

func TestManagedPrinterSettingsPackageUpgrade(t *testing.T) {
	for _, model := range []string{"K2Plus", "K2Pro"} {
		for _, scoped := range []bool{false, true} {
			t.Run(model+map[bool]string{false: "/legacy", true: "/scoped"}[scoped], func(t *testing.T) {
				f := newVersionFixture(t)
				entries := []setting{{Source: "{model}.cfg", Target: "printer.cfg"}, {Source: "overrides.cfg", Target: "printer-overrides.cfg"}, {Source: "cartographer-{model}.cfg", Target: "cartographer.cfg"}, {Source: "common.cfg", Target: "macros.cfg"}}
				writeConfig(t, f.defaults, "overrides.cfg", overrideTemplate)
				oldCart := strings.Replace(cartographerDefaults, "horizontal_move_z: 5", "horizontal_move_z: 10", 1)
				writeConfig(t, f.defaults, "cartographer-"+model+".cfg", oldCart)
				apply := func(version string) {
					var err error
					if scoped {
						err = updateScope(f.defaults, f.target, f.storage, f.state, model, "printer", entries, true)
					} else {
						err = updateVersion(f.defaults, f.target, f.storage, f.state, model, entries, version, time.Now())
					}
					if err != nil {
						t.Fatal(err)
					}
				}
				apply("1.0.0")
				oldOverrides := "# owner edits\n[include dxc2.cfg]\n[include micro-swiss-flowtech.cfg]\n[include cartographer.cfg]\n[external_rfid_reader]\nenabled: False\n[prtouch]\nthermal_expansion: 0.00083\n[temperature_fan chamber_exhaust_fans]\nmax_speed: 0.9\n[include custom.cfg]\n"
				writeConfig(t, f.target, "printer-overrides.cfg", oldOverrides)
				oldCart = strings.NewReplacer("x_offset: 0.00", "x_offset: 1.25", "mesh_min: 15, 29", "mesh_min: 20, 35", "serial: /dev/k2-cartographer", "serial: /dev/user-custom", "mesh_direction: x", "mesh_direction: y").Replace(oldCart)
				writeConfig(t, f.target, "cartographer.cfg", oldCart)
				writeConfig(t, f.target, "printer.cfg", "[box]\n\n"+savedCalibration)
				// The template intentionally stays unchanged. Only Cartographer and macro defaults differ.
				writeConfig(t, f.defaults, "cartographer-"+model+".cfg", cartographerDefaults)
				writeConfig(t, f.defaults, "common.cfg", "new macros")
				apply("1.1.0")
				wantOverrides := strings.NewReplacer("# [include dxc2.cfg]", "[include dxc2.cfg]", "# [include micro-swiss-flowtech.cfg]", "[include micro-swiss-flowtech.cfg]", "# [include cartographer.cfg]", "[include cartographer.cfg]", "# [external_rfid_reader]\n# enabled: False", "[external_rfid_reader]\nenabled: False").Replace(overrideTemplate)
				expectConfig(t, f.target, "printer-overrides.cfg", wantOverrides)
				wantCart := strings.NewReplacer("x_offset: 0.00", "x_offset: 1.25", "mesh_min: 15, 29", "mesh_min: 20, 35").Replace(cartographerDefaults)
				expectConfig(t, f.target, "cartographer.cfg", wantCart)
				if data, err := f.target.ReadFile("printer.cfg"); err != nil || !strings.HasSuffix(string(data), savedCalibration) {
					t.Fatal("SAVE_CONFIG lost", err)
				}
				archives := f.archives(t)
				if len(archives) != 1 {
					t.Fatalf("expected one backup, got %v", archives)
				}
				archive := readArchive(t, archives[0])
				if archive["config/printer-overrides.cfg"] != oldOverrides || archive["config/cartographer.cfg"] != oldCart {
					t.Fatal("original managed files were not archived")
				}
				apply("1.1.0")
				expectConfig(t, f.target, "printer-overrides.cfg", wantOverrides)
				expectConfig(t, f.target, "cartographer.cfg", wantCart)
				if len(f.archives(t)) != 1 {
					t.Fatal("identical repeated upgrade rewrote settings")
				}
				if scoped {
					// An ordinary boot must not rewrite files when package digests match.
					writeConfig(t, f.target, "printer-overrides.cfg", oldOverrides)
					if err := updateScope(f.defaults, f.target, f.storage, f.state, model, "printer", entries, false); err != nil {
						t.Fatal(err)
					}
					expectConfig(t, f.target, "printer-overrides.cfg", oldOverrides)
					// An explicit Config package trigger rebuilds them even with identical defaults.
					apply("1.2.0")
					expectConfig(t, f.target, "printer-overrides.cfg", wantOverrides)
				}
			})
		}
	}
}

func TestManagedCartographerRejectsMalformedAndAmbiguousValues(t *testing.T) {
	old := `[cartographer]
x_offset: NaN
y_offset: -19.5
y_offset: -18
[bed_mesh]
mesh_min: 999, 999
mesh_max: 1, 2
horizontal_move_z: 10
[unknown]
value: old
`
	got, err := preserveCartographer([]byte(old), []byte(cartographerDefaults))
	if err != nil || string(got) != cartographerDefaults {
		t.Fatalf("malformed values were transferred: %q %v", got, err)
	}
	got, err = preserveCartographer([]byte("[cartographer]\ny_offset: -19.5\n[bed_mesh]\nmesh_min: 20, 30\n"), []byte(cartographerDefaults))
	if err != nil || string(got) != cartographerDefaults {
		t.Fatalf("partial geometry was transferred: %q %v", got, err)
	}
	got, err = preserveCartographer([]byte("[cartographer]\nx_offset: 0.0\ny_offset: -19.5\n[bed_mesh]\nmesh_min: 20, 30\nmesh_max: 335, 334\n"), []byte(cartographerDefaults))
	want := strings.NewReplacer("y_offset: -21.00", "y_offset: -19.5", "mesh_min: 15, 29", "mesh_min: 20, 30").Replace(cartographerDefaults)
	if err != nil || string(got) != want {
		t.Fatalf("valid fields not transferred: %q %v", got, err)
	}
}

func TestManagedOverridesRejectMalformedAndDuplicateKnownSettings(t *testing.T) {
	old := "[include dxc2.cfg]\n# [include dxc2.cfg]\n[include micro-swiss-flowtech.cfg]\n[external_rfid_reader]\nenabled: broken\n[unknown]\nenabled: False\n"
	got, err := preserveOverrides([]byte(old), []byte(overrideTemplate))
	want := strings.Replace(overrideTemplate, "# [include micro-swiss-flowtech.cfg]", "[include micro-swiss-flowtech.cfg]", 1)
	if err != nil || string(got) != want {
		t.Fatalf("unexpected transfer %q %v", got, err)
	}
}
