package haconfig

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

const carPackage = `binary_sensor:
  - platform: group
    name: Outback openings
    entities:
      - binary_sensor.door
template:
  - sensor:
      - name: Range
        state: "{{ 1 }}"
automation:
  - id: car
    alias: Car
`

func TestPackageReloads(t *testing.T) {
	for _, tc := range []struct {
		name     string
		old, new map[string]string
		want     []string
	}{{
		name: "unchanged",
		old:  map[string]string{"car.yaml": carPackage},
		new:  map[string]string{"car.yaml": carPackage},
	}, {
		name: "comments and style only",
		old:  map[string]string{"car.yaml": carPackage},
		new: map[string]string{"car.yaml": "# The car.\n" + `binary_sensor:
  - {platform: group, name: Outback openings, entities: [binary_sensor.door]}
template:
  - sensor:
      - name: Range  # miles
        state: "{{ 1 }}"
automation:
  - id: car
    alias: Car
`},
	}, {
		name: "an automation beside a group",
		old:  map[string]string{"car.yaml": carPackage},
		new:  map[string]string{"car.yaml": carPackage + "  - id: car2\n    alias: Car 2\n"},
		want: []string{"automation"},
	}, {
		name: "a platform's entry",
		old:  map[string]string{"car.yaml": carPackage},
		new: map[string]string{"car.yaml": `binary_sensor:
  - platform: group
    name: Outback openings
    entities:
      - binary_sensor.door
      - binary_sensor.hood
template:
  - sensor:
      - name: Range
        state: "{{ 1 }}"
automation:
  - id: car
    alias: Car
`},
		want: []string{"group"},
	}, {
		name: "a platform added to a domain",
		old:  map[string]string{"car.yaml": carPackage},
		new:  map[string]string{"car.yaml": carPackage + "sensor:\n  - platform: statistics\n    name: Mean\n"},
		want: []string{"statistics"},
	}, {
		name: "a removed package",
		old:  map[string]string{"car.yaml": carPackage, "tv.yaml": "wake_on_lan: {}\n"},
		new:  map[string]string{"car.yaml": carPackage},
		want: []string{"wake_on_lan"},
	}, {
		name: "an added package, by labeled keys",
		new:  map[string]string{"tv.yaml": "automation tv:\n  - id: tv\n"},
		want: []string{"automation"},
	}, {
		name: "a tag",
		old:  map[string]string{"tv.yaml": "media_player:\n  - platform: universal\n    name: tv\n"},
		new:  map[string]string{"tv.yaml": "media_player:\n  - platform: universal\n    name: !secret tv\n"},
		want: []string{"universal"},
	}, {
		name: "not YAML",
		new:  map[string]string{"README.md": "notes"},
	}, {
		name: "a package that doesn't parse",
		old:  map[string]string{"car.yaml": carPackage},
		new:  map[string]string{"car.yaml": "binary_sensor: [\n"},
		want: []string{ReloadAll},
	}} {
		t.Run(tc.name, func(t *testing.T) {
			old, new := writeDir(t, tc.old), writeDir(t, tc.new)
			got, err := packageReloads(old, new)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("packageReloads = %v, want %v", got, tc.want)
			}
		})
	}
}

// writeDir writes files into a directory of their own, or returns a missing
// directory when there are none.
func writeDir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "packages")
	for name, content := range files {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}
