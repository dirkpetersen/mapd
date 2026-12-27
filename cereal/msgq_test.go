package cereal

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pfeiferj/gomsgq"
	"pfeifer.dev/mapd/settings"
)

func TestCheckMsgqLayout(t *testing.T) {
	const small = 250 * 1024
	for _, tc := range []struct {
		name    string
		header  string // "" = no msgq.h
		carSize int64  // -1 = no queue
		want    string // "" = accepted
	}{
		{"target, no queue yet", "#define NUM_READERS 25\n", -1, ""},
		{"target, live queue", "#define NUM_READERS 25\n", small + 624, ""},
		{"queue is being created", "#define NUM_READERS 25\n", 0, ""},
		{"old source", "#define NUM_READERS 15\n", -1, "NUM_READERS 15"},
		{"old queue", "#define NUM_READERS 25\n", small + 384, "carState"},
		{"other queue size", "#define NUM_READERS 25\n", 2*1024*1024 + 624, "carState"},
		{"no source", "", -1, "cannot prove"},
		{"unreadable source", "#pragma once\n", -1, "no NUM_READERS"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir() + "/"
			oldDir, oldPrefix, oldUse := shmDir, gomsgq.OPENPILOT_PREFIX, gomsgq.USE_MSGQ_PREFIX
			shmDir, gomsgq.OPENPILOT_PREFIX, gomsgq.USE_MSGQ_PREFIX = dir, "", "true"
			defer func() { shmDir, gomsgq.OPENPILOT_PREFIX, gomsgq.USE_MSGQ_PREFIX = oldDir, oldPrefix, oldUse }()

			header := filepath.Join(dir, "msgq.h")
			t.Setenv("MAPD_MSGQ_HEADER", header)
			if tc.header != "" {
				if err := os.WriteFile(header, []byte(tc.header), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if tc.carSize >= 0 {
				if err := os.WriteFile(dir+"msgq_carState", nil, 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.Truncate(dir+"msgq_carState", tc.carSize); err != nil {
					t.Fatal(err)
				}
			}

			err := CheckMsgqLayout()
			if tc.want == "" && err != nil {
				t.Fatalf("refused a good layout: %v", err)
			}
			if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("got %v, want an error with %q", err, tc.want)
			}
		})
	}
}

func TestUnprefixedQueuesAreRefused(t *testing.T) {
	header := filepath.Join(t.TempDir(), "msgq.h")
	if err := os.WriteFile(header, []byte("#define NUM_READERS 25\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MAPD_MSGQ_HEADER", header)
	old := gomsgq.USE_MSGQ_PREFIX
	gomsgq.USE_MSGQ_PREFIX = "false"
	defer func() { gomsgq.USE_MSGQ_PREFIX = old }()
	if err := CheckMsgqLayout(); err == nil {
		t.Fatal("accepted unprefixed queues")
	}
}

func TestHeaderSizeMatchesGomsgq(t *testing.T) {
	m := gomsgq.Msgq{MaxReaders: msgqReaders}
	if m.HeaderSize() != msgqHeaderSize {
		t.Fatal(fmt.Sprint(m.HeaderSize(), " != ", msgqHeaderSize))
	}
	if settings.ServiceQueueSize["modelV2"] == 0 {
		t.Fatal("queue sizes missing")
	}
}
