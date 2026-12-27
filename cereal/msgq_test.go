package cereal

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pfeiferj/gomsgq"
	"pfeifer.dev/mapd/cereal/custom"
)

const (
	goodHeader = "#define NUM_READERS 25\n"
	small      = 250 * 1024
	medium     = 2 * 1024 * 1024
)

// useQueues gives the test its own queue folder in the real /dev/shm, through OPENPILOT_PREFIX.
func useQueues(t *testing.T, header string) (dir string) {
	t.Helper()
	prefix := fmt.Sprintf("mapdtest%d_%d", os.Getpid(), time.Now().UnixNano())
	dir = "/dev/shm/msgq_" + prefix + "/"
	if err := os.Mkdir(dir, 0o775); err != nil {
		t.Fatal(err)
	}
	oldPrefix, oldUse := gomsgq.OPENPILOT_PREFIX, gomsgq.USE_MSGQ_PREFIX
	gomsgq.OPENPILOT_PREFIX, gomsgq.USE_MSGQ_PREFIX = prefix, "true"
	t.Cleanup(func() {
		gomsgq.OPENPILOT_PREFIX, gomsgq.USE_MSGQ_PREFIX = oldPrefix, oldUse
		os.RemoveAll(dir)
	})
	// also for the child process of runChild
	t.Setenv("OPENPILOT_PREFIX", prefix)
	t.Setenv("USE_MSGQ_PREFIX", "true")
	path := filepath.Join(t.TempDir(), "msgq.h")
	t.Setenv("MAPD_MSGQ_HEADER", path)
	if header != "" {
		if err := os.WriteFile(path, []byte(header), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func makeQueue(t *testing.T, path string, size int64) {
	t.Helper()
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, size); err != nil {
		t.Fatal(err)
	}
}

func TestCheckMsgqLayout(t *testing.T) {
	const header = "NUM_READERS 25'"
	for _, tc := range []struct {
		name   string
		header string // "" = no msgq.h
		queue  string
		size   int64
		want   string // "" = accepted
	}{
		{"no queue yet", goodHeader, "", 0, ""},
		{"comment behind", "#define NUM_READERS 25  // slots\r\n", "", 0, ""},
		{"own queue", goodHeader, "carState", small + 624, ""},
		{"other queue", goodHeader, "deviceState", small + 624, ""},
		{"own queue, 15 readers", goodHeader, "carState", small + 384, "carState"},
		{"other queue, 15 readers", goodHeader, "deviceState", small + 384, "deviceState"},
		{"other big queue, 15 readers", goodHeader, "logMessage", 10*1024*1024 + 384, "logMessage"},
		{"own queue, other queue size", goodHeader, "carState", medium + 624, "carState"},
		{"queue stays empty", goodHeader, "deviceState", 0, "0 bytes"},
		{"old source", "#define NUM_READERS 15\n", "", 0, header},
		{"expression", "#define NUM_READERS 25 - 10\n", "", 0, header},
		{"expression between comments", "#define NUM_READERS 25 /* a */ - 10 /* b */\n", "", 0, header},
		{"two lines", "/*\n#define NUM_READERS 25\n*/\n#define NUM_READERS 15\n", "", 0, header},
		{"no line", "#pragma once\n", "", 0, header},
		{"no source", "", "", 0, "cannot prove"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := useQueues(t, tc.header)
			if tc.queue != "" {
				makeQueue(t, dir+tc.queue, tc.size)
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
	useQueues(t, goodHeader)
	gomsgq.USE_MSGQ_PREFIX = "false"
	if err := CheckMsgqLayout(); err == nil || !strings.Contains(err.Error(), "not prefixed") {
		t.Fatalf("got %v", err)
	}
}

func TestWaitsForAQueueInTheMaking(t *testing.T) {
	for _, tc := range []struct {
		size int64
		good bool
	}{{small + 624, true}, {small + 384, false}} {
		dir := useQueues(t, goodHeader)
		makeQueue(t, dir+"carState", 0)
		done := make(chan error, 1)
		go func() {
			time.Sleep(200 * time.Millisecond)
			done <- os.Truncate(dir+"carState", tc.size)
		}()
		err := CheckMsgqLayout()
		if truncateErr := <-done; truncateErr != nil {
			t.Fatal(truncateErr)
		}
		if (err == nil) != tc.good {
			t.Fatalf("final size %d: got %v", tc.size, err)
		}
	}
}

func TestQueuesHave25Readers(t *testing.T) {
	dir := useQueues(t, goodHeader)
	pub := NewPublisher("mapdOut", MapdOutCreator)
	defer pub.Pub.Msgq.Close()
	subs := make([]Subscriber[custom.MapdOut], 25)
	for i := range subs {
		subs[i] = NewSubscriber("mapdOut", MapdOutReader, true, false)
		defer subs[i].Sub.Msgq.Close()
	}
	info, err := os.Stat(dir + "mapdOut")
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != medium+624 {
		t.Fatalf("queue has %d bytes, want %d", info.Size(), medium+624)
	}
	if n := *pub.Pub.Msgq.Header.NumReaders; n != 25 {
		t.Fatalf("%d reader slots in use, want 25", n)
	}
	msg, out := pub.NewMessage(true)
	out.SetWayId(4711)
	if err := pub.Send(msg); err != nil {
		t.Fatal(err)
	}
	for i := range subs {
		got, ok := subs[i].Read()
		if !ok || got.WayId() != 4711 {
			t.Fatalf("reader %d did not get the message", i)
		}
	}
}

// TestChild is not a test: it is the process that runChild starts.
func TestChild(t *testing.T) {
	switch os.Getenv("MAPD_TEST_CHILD") {
	case "":
		t.Skip("only as a child process")
	case "publisher":
		NewPublisher("mapdExtendedOut", MapdExtendedOutCreator)
	case "subscriber":
		NewSubscriber("carState", CarStateReader, true, false)
	case "unknown":
		NewPublisher("noSuchQueue", MapdOutCreator)
	}
}

func TestRefusalEndsTheProcessAndWritesNothing(t *testing.T) {
	for _, tc := range []struct{ child, header, queue, want string }{
		{"publisher", "#define NUM_READERS 15\n", "", "NUM_READERS 15"},
		{"publisher", goodHeader, "deviceState", "deviceState"},
		{"subscriber", goodHeader, "deviceState", "deviceState"},
		{"subscriber", goodHeader, "carState", "carState"},
		{"unknown", goodHeader, "", "noSuchQueue"},
	} {
		t.Run(tc.child+" "+tc.want, func(t *testing.T) {
			dir := useQueues(t, tc.header)
			files := 0
			if tc.queue != "" {
				makeQueue(t, dir+tc.queue, small+384)
				files = 1
			}
			cmd := exec.Command(os.Args[0], "-test.run=^TestChild$")
			cmd.Env = append(os.Environ(), "MAPD_TEST_CHILD="+tc.child)
			out, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 78 {
				t.Fatalf("got %v, want exit code 78\n%s", err, out)
			}
			if !strings.Contains(string(out), "MAPD REFUSES TO START") || !strings.Contains(string(out), tc.want) {
				t.Fatalf("message does not name the reason %q:\n%s", tc.want, out)
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != files {
				t.Fatalf("the refused process made a queue: %v", entries)
			}
			if tc.queue != "" {
				content, err := os.ReadFile(dir + tc.queue)
				if err != nil {
					t.Fatal(err)
				}
				if len(content) != small+384 || strings.Trim(string(content), "\x00") != "" {
					t.Fatal("the refused process changed the queue")
				}
			}
		})
	}
}
