package cereal

import (
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pfeiferj/gomsgq"
	"pfeifer.dev/mapd/settings"
)

// Msgq has no layout version: a program with another reader count reads garbage and writes
// into live queues. So this build has one fixed count and refuses to touch any other layout.
const (
	msgqReaders    = 25
	msgqHeaderSize = 3*8 + 3*msgqReaders*8

	// exit code for "this binary does not fit the installed openpilot" (EX_CONFIG)
	layoutExitCode = 78

	shmDir = "/dev/shm/"
)

var (
	commentPattern    = regexp.MustCompile(`(?s)/\*.*?\*/|//[^\n]*`)
	numReadersPattern = regexp.MustCompile(`(?m)^\s*#\s*(?:define|undef)\s+NUM_READERS\b(.*)$`)

	// msgq's fake events (tests only) share the prefix but are no queues
	fakeEventName = regexp.MustCompile(`^msgq_[0-9a-f]{16}$`)

	// every queue that mapd or its cli opens
	queueNames = []string{
		"mapdOut", "mapdExtendedOut", "mapdIn", "mapdCli", "carState", "modelV2",
		"selfdriveState", "gpsLocation", "gpsLocationExternal",
	}

	checkLayoutOnce sync.Once
)

// queueDir returns the folder of the queues and the prefix of their file names, as in
// openpilot's msgq_new_queue: /dev/shm/msgq_<name> or /dev/shm/msgq_<OPENPILOT_PREFIX>/<name>
func queueDir() (dir string, filePrefix string) {
	if gomsgq.OPENPILOT_PREFIX != "" {
		return shmDir + gomsgq.MSGQ_PREFIX + gomsgq.OPENPILOT_PREFIX + "/", ""
	}
	return shmDir, gomsgq.MSGQ_PREFIX
}

// CheckMsgqLayout proves, without writing, that openpilot uses our layout: msgq.h says what will
// be built, and every queue that exists, also those mapd never opens, says what runs now.
func CheckMsgqLayout() error {
	header := os.Getenv("MAPD_MSGQ_HEADER")
	if header == "" {
		header = "/data/openpilot/msgq_repo/msgq/msgq.h"
	}
	contents, err := os.ReadFile(header)
	if err != nil {
		return fmt.Errorf("cannot prove the msgq layout: %w", err)
	}
	lines := numReadersPattern.FindAllStringSubmatch(commentPattern.ReplaceAllString(string(contents), " "), -1)
	if len(lines) != 1 || strings.TrimSpace(lines[0][1]) != strconv.Itoa(msgqReaders) {
		return fmt.Errorf("%s must define NUM_READERS once, as %d, found %q", header, msgqReaders, lines)
	}
	if !gomsgq.IsPrefixedMsgq() {
		return fmt.Errorf("msgq queues are not prefixed: start mapd with USE_MSGQ_PREFIX=true")
	}

	dir, filePrefix := queueDir()
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) { // no folder: no queues yet
		return fmt.Errorf("cannot list the queues: %w", err)
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !strings.HasPrefix(entry.Name(), filePrefix) || fakeEventName.MatchString(entry.Name()) {
			continue
		}
		info, err := entry.Info()
		if os.IsNotExist(err) { // removed since ReadDir
			continue
		}
		if err != nil {
			return fmt.Errorf("cannot check queue %s: %w", entry.Name(), err)
		}
		if info.Size() == 0 { // its creator is between open and ftruncate; openQueue waits for our own
			fmt.Fprintf(os.Stderr, "mapd: queue %s has 0 bytes, not checked\n", entry.Name())
			continue
		}
		// all queue sizes of openpilot are whole KiB, and the headers of 15 and 25 readers differ by 240 bytes
		if info.Size()%1024 != msgqHeaderSize {
			return fmt.Errorf("queue %s has %d bytes, that does not fit %d readers: other msgq version or an old queue (a reboot clears it)",
				dir+entry.Name(), info.Size(), msgqReaders)
		}
		if name := strings.TrimPrefix(entry.Name(), filePrefix); slices.Contains(queueNames, name) {
			if err := checkQueue(name); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkQueue proves the exact size of one queue that mapd opens. A missing queue is normal.
func checkQueue(name string) error {
	dir, filePrefix := queueDir()
	path, want := dir+filePrefix+name, settings.GetSegmentSize(name)+msgqHeaderSize
	size := int64(0)
	for try := 0; size == 0 && try < 50; try++ { // 0 bytes: in the making, wait up to 1 s
		if try > 0 {
			time.Sleep(20 * time.Millisecond)
		}
		info, err := os.Stat(path)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("cannot check queue %s: %w", name, err)
		}
		size = info.Size()
	}
	if size != want {
		return fmt.Errorf("queue %s has %d bytes, this mapd needs %d (%d readers): other msgq version or an old queue (a reboot clears it)",
			path, size, want, msgqReaders)
	}
	return nil
}

func refuse(err error) {
	slog.Error("MAPD REFUSES TO START: msgq layout does not fit", "error", err)
	fmt.Fprintf(os.Stderr, "MAPD REFUSES TO START: msgq layout does not fit: %v\n", err)
	os.Exit(layoutExitCode)
}

// openQueue is the only way mapd and its cli open a queue. The first call checks the whole folder,
// before any queue is made; after that only the queue itself, so a foreign queue cannot end mapd.
func openQueue(name string) gomsgq.Msgq {
	if !slices.Contains(queueNames, name) {
		refuse(fmt.Errorf("queue %s is not in queueNames", name))
	}
	checkLayoutOnce.Do(func() {
		if err := CheckMsgqLayout(); err != nil {
			refuse(err)
		}
	})
	if err := checkQueue(name); err != nil {
		refuse(err)
	}
	// Accepted gap: Init sets the file size, so another layout made in between is not seen (every build has 25, a reboot clears /dev/shm).
	msgq := gomsgq.Msgq{}
	if err := msgq.Init(name, settings.GetSegmentSize(name), msgqReaders); err != nil {
		panic(err)
	}
	return msgq
}
