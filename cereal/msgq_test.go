package cereal

import (
	"os"
	"path/filepath"
	"testing"

	"pfeifer.dev/mapd/settings"
)

func TestParseMaxReaders(t *testing.T) {
	for _, tc := range []struct {
		name, header string
		want         int64
	}{
		{"legacy", "#define NUM_READERS 15\n", 15},
		{"new", "#define NUM_READERS 31\n", 31},
		{"whitespace", "// header\n  # define\tNUM_READERS\t63 // readers\n", 63},
		{"old number in comments", "// #define NUM_READERS 10\n/*\n#define NUM_READERS 15\n*/\n#define NUM_READERS 25\r\n", 25},
		{"missing", "#define OTHER 31\n", 0},
		{"zero", "#define NUM_READERS 0\n", 0},
		{"negative", "#define NUM_READERS -1\n", 0},
		{"overflow", "#define NUM_READERS 9223372036854775808\n", 0},
		{"invalid", "#define NUM_READERS invalid\n", 0},
		{"expression", "#define NUM_READERS 25 - 10\n", 0},
		{"two definitions", "#if X\n#define NUM_READERS 25\n#else\n#define NUM_READERS 15\n#endif\n", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseMaxReaders([]byte(tc.header))
			if got != tc.want || (err == nil) != (tc.want > 0) {
				t.Fatalf("got %d, err=%v; want %d", got, err, tc.want)
			}
		})
	}
}

func TestDetectMaxReaders(t *testing.T) {
	path := filepath.Join(t.TempDir(), "msgq.h")
	if got, err := detectMaxReaders(path); err == nil {
		t.Fatalf("missing header: got %d, want an error", got)
	}
	if err := os.WriteFile(path, []byte("#define NUM_READERS 31\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := detectMaxReaders(path); err != nil || got != 31 {
		t.Fatalf("got %d, err=%v; want 31", got, err)
	}
}

func TestMaxReadersOverride(t *testing.T) {
	original := settings.Settings
	t.Cleanup(func() { settings.Settings = original })
	writeOpenpilot(t, 25)
	settings.Settings = settings.MapdSettings{MsgqQueueSize: 31}
	assertMaxReaders(t, "setting", 31)
	if err := settings.Settings.SetMsgqQueueSizeOverride(63); err != nil {
		t.Fatal(err)
	}
	assertMaxReaders(t, "override", 63)
	if err := settings.Settings.SetMsgqQueueSizeOverride(0); err != nil {
		t.Fatal(err)
	}
	assertMaxReaders(t, "explicit auto", 25)
}

func assertMaxReaders(t *testing.T, label string, want int64) {
	t.Helper()
	if got, err := maxReaders(); err != nil || got != want {
		t.Fatalf("%s: got %d, err=%v; want %d", label, got, err, want)
	}
}
