package merge3

import (
	"reflect"
	"testing"
)

const base = "# Pay\n\nRetries.\n\n## Limits\n\nTBD.\n\n## Errors\n\nNone.\n"

func TestMerge(t *testing.T) {
	for _, tc := range []struct {
		name         string
		ours, theirs string
		want         string
		conflicts    []Conflict
	}{
		{"only ours", "# Pay\n\nRetries, three times.\n\n## Limits\n\nTBD.\n\n## Errors\n\nNone.\n", base,
			"# Pay\n\nRetries, three times.\n\n## Limits\n\nTBD.\n\n## Errors\n\nNone.\n", nil},
		{"different sections",
			"# Pay\n\nRetries, three times.\n\n## Limits\n\nTBD.\n\n## Errors\n\nNone.\n",
			"# Pay\n\nRetries.\n\n## Limits\n\nTBD.\n\n## Errors\n\nA 500 retries.\n",
			"# Pay\n\nRetries, three times.\n\n## Limits\n\nTBD.\n\n## Errors\n\nA 500 retries.\n", nil},
		{"same change on both sides",
			"# Pay\n\nRetries.\n\n## Limits\n\n100 a second.\n\n## Errors\n\nNone.\n",
			"# Pay\n\nRetries.\n\n## Limits\n\n100 a second.\n\n## Errors\n\nNone.\n",
			"# Pay\n\nRetries.\n\n## Limits\n\n100 a second.\n\n## Errors\n\nNone.\n", nil},
		{"one line changed two ways",
			"# Pay\n\nRetries.\n\n## Limits\n\n100 a second.\n\n## Errors\n\nNone.\n",
			"# Pay\n\nRetries.\n\n## Limits\n\n50 a second.\n\n## Errors\n\nNone.\n",
			"", []Conflict{{Start: 7, End: 7}}},
		{"insert and edit apart",
			"# Pay\n\nIntro.\n\nRetries.\n\n## Limits\n\nTBD.\n\n## Errors\n\nNone.\n",
			"# Pay\n\nRetries.\n\n## Limits\n\nTBD.\n\n## Errors\n\nNone.\n\n## Owners\n\nAda.\n",
			"# Pay\n\nIntro.\n\nRetries.\n\n## Limits\n\nTBD.\n\n## Errors\n\nNone.\n\n## Owners\n\nAda.\n", nil},
		{"two inserts at one place",
			base + "\nOurs.\n",
			base + "\nTheirs.\n",
			"", []Conflict{{Start: 12, End: 12}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, conflicts := Merge(base, tc.ours, tc.theirs)
			if !reflect.DeepEqual(conflicts, tc.conflicts) {
				t.Fatalf("conflicts = %v, want %v", conflicts, tc.conflicts)
			}
			if tc.conflicts == nil && got != tc.want {
				t.Errorf("got\n%q\nwant\n%q", got, tc.want)
			}
		})
	}
}
