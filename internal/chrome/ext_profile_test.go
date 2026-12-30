package chrome

import "testing"

func TestMineIsAlwaysAnExtensionProfile(t *testing.T) {
	t.Setenv("OKO_HOME", t.TempDir())
	for name, want := range map[string]bool{ExtProfile: true, "default": false} {
		p, err := Load(name)
		if err != nil {
			t.Fatal(err)
		}
		if p.State.Extension != want {
			t.Errorf("profile %s: extension = %v, want %v", name, p.State.Extension, want)
		}
	}
}
