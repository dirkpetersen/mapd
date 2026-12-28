package cereal

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pfeiferj/gomsgq"
	"pfeifer.dev/mapd/cereal/custom"
)

const (
	testSegment = 512 * 1024 // not a built-in size, so a built-in fallback is noticed
	childEnv    = "MAPD_TEST_CHILD"
)

// writeOpenpilot makes a source tree with this reader capacity and selects it.
func writeOpenpilot(t *testing.T, readers int) (root string) {
	t.Helper()
	root = t.TempDir()
	files := map[string]string{msgqHeaderPath: fmt.Sprintf("#define NUM_READERS %d\n", readers)}
	services := ""
	for _, name := range queueNames {
		if name != "mapdCli" { // openpilot does not know this one
			services += fmt.Sprintf("  { %q, {%q, true, 20.000000, 20, %d}},\n", name, name, testSegment)
		}
	}
	files["openpilot/cereal/services.h"] = services
	for name, contents := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("MAPD_OPENPILOT_DIR", root)
	return root
}

// useQueues gives the test, and the processes it starts, their own queue folder.
func useQueues(t *testing.T) (dir string) {
	t.Helper()
	oldPrefix, oldUse, oldSizes := gomsgq.OPENPILOT_PREFIX, gomsgq.USE_MSGQ_PREFIX, installedQueueSizes
	prefix := fmt.Sprintf("mapdtest%d_%d", os.Getpid(), time.Now().UnixNano())
	gomsgq.OPENPILOT_PREFIX, gomsgq.USE_MSGQ_PREFIX = prefix, "true"
	installedQueueSizes = func() (queueSizes, error) { return findQueueSizes(openpilotDir()) }
	checkQueuesOnce = sync.Once{}
	t.Setenv("OPENPILOT_PREFIX", prefix)
	t.Setenv("USE_MSGQ_PREFIX", "true")
	dir = filepath.Dir(queuePath("carState"))
	if err := os.Mkdir(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		gomsgq.OPENPILOT_PREFIX, gomsgq.USE_MSGQ_PREFIX, installedQueueSizes = oldPrefix, oldUse, oldSizes
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	return dir
}

func queueSize(segment, readers int64) int64 { return segment + 3*8 + 3*8*readers }

func makeQueue(t *testing.T, name string, size int64) {
	t.Helper()
	if err := os.WriteFile(queuePath(name), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(queuePath(name), size); err != nil {
		t.Fatal(err)
	}
}

func TestQueuesUseTheInstalledLayout(t *testing.T) {
	for _, readers := range []int{15, 25, 31} {
		t.Run(fmt.Sprint(readers), func(t *testing.T) {
			writeOpenpilot(t, readers)
			useQueues(t)
			want := queueSize(testSegment, int64(readers))
			makeQueue(t, "carState", want) // openpilot was first
			NewSubscriber("carState", CarStateReader, true, false)
			assertAllReadersGetAMessage(t, readers)
			for _, name := range []string{"carState", "mapdOut"} {
				if info, err := os.Stat(queuePath(name)); err != nil || info.Size() != want {
					t.Fatalf("%s: got %v, err=%v; want %d bytes", name, info, err, want)
				}
			}
		})
	}
}

func assertAllReadersGetAMessage(t *testing.T, readers int) {
	t.Helper()
	pub := NewPublisher("mapdOut", MapdOutCreator)
	subs := make([]Subscriber[custom.MapdOut], readers)
	for i := range subs {
		subs[i] = NewSubscriber("mapdOut", MapdOutReader, true, false)
	}
	if n := *pub.Pub.Msgq.Header.NumReaders; n != uint64(readers) {
		t.Fatalf("%d reader slots in use, want %d", n, readers)
	}
	msg, out := pub.NewMessage(true)
	out.SetWayId(4711)
	if err := pub.Send(msg); err != nil {
		t.Fatal(err)
	}
	for i := range subs {
		if got, ok := subs[i].Read(); !ok || got.WayId() != 4711 {
			t.Fatalf("reader %d did not get the message", i)
		}
	}
}

// Another process can create a queue between the check of all queues and the opening of this one.
func TestEachQueueIsCheckedAgainWhenOpened(t *testing.T) {
	writeOpenpilot(t, 25)
	useQueues(t)
	if err := checkQueues(); err != nil {
		t.Fatal(err)
	}
	size := queueSize(testSegment, 15)
	makeQueue(t, "carState", size)
	if _, err := initQueue("carState"); err == nil {
		t.Error("opened a queue with another layout")
	}
	if info, err := os.Stat(queuePath("carState")); err != nil || info.Size() != size {
		t.Errorf("the queue was changed: %v, err=%v", info, err)
	}
}

func TestServiceThatOpenpilotDoesNotDefine(t *testing.T) {
	root := writeOpenpilot(t, 25)
	useQueues(t)
	services := `  "carState": (True, 100., 10, 1024),`
	if err := os.WriteFile(filepath.Join(root, "openpilot/cereal/services.h"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// All sizes unknown (older openpilot), or some services not defined: built-in sizes.
	for _, contents := range []string{services, `  "carState": (True, 100., 10),`} {
		if err := os.WriteFile(filepath.Join(root, "openpilot/cereal/services.py"), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := checkQueues(); err != nil {
			t.Errorf("%s: %v", contents, err)
		}
	}
}

func TestWaitsForAQueueInTheMaking(t *testing.T) {
	for _, tc := range []struct {
		size int64
		good bool
	}{{queueSize(testSegment, 25), true}, {queueSize(testSegment, 15), false}, {0, false}} {
		useQueues(t)
		makeQueue(t, "carState", 0)
		done := make(chan error, 1)
		go func() {
			time.Sleep(100 * time.Millisecond)
			done <- os.Truncate(queuePath("carState"), tc.size)
		}()
		err := checkQueue("carState", testSegment, 25)
		if truncateErr := <-done; truncateErr != nil {
			t.Fatal(truncateErr)
		}
		if (err == nil) != tc.good {
			t.Fatalf("final size %d: got %v", tc.size, err)
		}
	}
}

// TestChild is no test, it is the process that TestRefusalChangesNothing starts.
func TestChild(t *testing.T) {
	if os.Getenv(childEnv) == "" {
		t.Skip("only as a child process")
	}
	NewPublisher("mapdOut", MapdOutCreator)
}

func TestRefusalChangesNothing(t *testing.T) {
	remove := func(name string) func(*testing.T, string) {
		return func(t *testing.T, root string) {
			t.Helper()
			if err := os.RemoveAll(filepath.Join(root, name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	queue := func(name string, segment, readers int64) func(*testing.T, string) {
		return func(t *testing.T, _ string) {
			t.Helper()
			makeQueue(t, name, queueSize(segment, readers))
		}
	}
	for _, tc := range []struct {
		name, want string
		readers    int
		change     func(*testing.T, string)
	}{
		{"no msgq.h", "msgq.h", 25, remove(msgqHeaderPath)},
		{"no number in msgq.h", "NUM_READERS", 0, func(*testing.T, string) {}},
		{"no services", "services.h", 25, remove("openpilot")},
		{"unreadable size of one service", "selfdriveState", 25, func(t *testing.T, root string) {
			t.Helper()
			path := filepath.Join(root, "openpilot/cereal/services.h")
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			line := `{"selfdriveState", true, 20.000000, 20, `
			changed := strings.Replace(string(data), line, line+"SIZE_", 1)
			if err := os.WriteFile(path, []byte(changed), 0o600); err != nil || changed == string(data) {
				t.Fatalf("services.h not changed, err=%v", err)
			}
		}},
		{"fewer readers in use", "carState", 25, queue("carState", testSegment, 15)},
		{"more readers in use", "modelV2", 15, queue("modelV2", testSegment, 25)},
		{"other segment size in use", "gpsLocation", 25, queue("gpsLocation", 2*testSegment, 25)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := writeOpenpilot(t, tc.readers)
			dir := useQueues(t)
			tc.change(t, root)
			before := readQueues(t, dir)
			assertChildRefuses(t, tc.want)
			if after := readQueues(t, dir); after != before {
				t.Fatal("the refused process changed the queues")
			}
		})
	}
}

func assertChildRefuses(t *testing.T, want string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestChild$")
	cmd.Env = append(os.Environ(), childEnv+"=1")
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != layoutExitCode {
		t.Fatalf("got %v, want exit code %d\n%s", err, layoutExitCode, out)
	}
	if !strings.Contains(string(out), want) {
		t.Fatalf("the message does not name %q:\n%s", want, out)
	}
}

// readQueues returns the names and contents of all queues.
func readQueues(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	all := ""
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		all += entry.Name() + "\n" + string(data)
	}
	return all
}
