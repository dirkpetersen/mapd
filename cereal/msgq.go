package cereal

import (
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"strings"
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
	numReadersAny  = regexp.MustCompile(`(?m)^.*#\s*(define|undef)\s+NUM_READERS\b.*$`)
	numReadersGood = regexp.MustCompile(fmt.Sprintf(`^\s*#\s*define\s+NUM_READERS\s+%d\s*(//.*|/\*[^*]*\*/\s*)?$`, msgqReaders))

	// msgq's fake events (tests only) share the prefix but are no queues
	fakeEventName = regexp.MustCompile(`^msgq_[0-9a-f]{16}$`)
)

// queueDir returns the folder of the queues and the prefix of their file names, as in
// openpilot's msgq_new_queue: /dev/shm/msgq_<name> or /dev/shm/msgq_<OPENPILOT_PREFIX>/<name>
func queueDir() (dir string, filePrefix string) {
	if gomsgq.OPENPILOT_PREFIX != "" {
		return shmDir + gomsgq.MSGQ_PREFIX + gomsgq.OPENPILOT_PREFIX + "/", ""
	}
	return shmDir, gomsgq.MSGQ_PREFIX
}

// queueFileSize returns the size of a queue, -1 if it does not exist. Size 0 means that its
// creator is between open and ftruncate: that is no proof of anything, so wait for the real size.
func queueFileSize(path string) (int64, error) {
	for range 50 {
		info, err := os.Stat(path)
		if os.IsNotExist(err) {
			return -1, nil
		}
		if err != nil {
			return 0, err
		}
		if info.Size() != 0 {
			return info.Size(), nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	return 0, fmt.Errorf("queue %s stays at 0 bytes", path)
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
	lines := numReadersAny.FindAllString(string(contents), -1)
	if len(lines) != 1 || !numReadersGood.MatchString(lines[0]) {
		return fmt.Errorf("%s must have one line '#define NUM_READERS %d', found %q", header, msgqReaders, lines)
	}
	if !gomsgq.IsPrefixedMsgq() {
		return fmt.Errorf("msgq queues are not prefixed: start mapd with USE_MSGQ_PREFIX=true")
	}

	dir, filePrefix := queueDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("cannot list the queues: %w", err)
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !strings.HasPrefix(entry.Name(), filePrefix) || fakeEventName.MatchString(entry.Name()) {
			continue
		}
		size, err := queueFileSize(dir + entry.Name())
		if err != nil {
			return err
		}
		if size < 0 { // removed since ReadDir
			continue
		}
		data := size - msgqHeaderSize
		want, known := settings.ServiceQueueSize[strings.TrimPrefix(entry.Name(), filePrefix)]
		// all queue sizes of openpilot are whole KiB, and the headers of 15 and 25 readers differ by 240 bytes
		if (known && data != int64(want)) || data <= 0 || data%1024 != 0 {
			return fmt.Errorf("queue %s has %d bytes, that does not fit %d readers: other msgq version or an old queue (a reboot clears it)",
				dir+entry.Name(), size, msgqReaders)
		}
	}
	return nil
}

func refuse(err error) {
	slog.Error("MAPD REFUSES TO START: msgq layout does not fit", "error", err)
	fmt.Fprintf(os.Stderr, "MAPD REFUSES TO START: msgq layout does not fit: %v\n", err)
	os.Exit(layoutExitCode)
}

// openQueue is the only way mapd and its cli open a queue. The full check runs every time, so the
// first call is a check before any queue is made, and later calls see processes that started since.
func openQueue(name string) gomsgq.Msgq {
	if _, known := settings.ServiceQueueSize[name]; !known {
		refuse(fmt.Errorf("queue %s has no size in settings.ServiceQueueSize", name))
	}
	if err := CheckMsgqLayout(); err != nil {
		refuse(err)
	}
	size := settings.GetSegmentSize(name)
	msgq := gomsgq.Msgq{}
	if err := msgq.Init(name, size, msgqReaders); err != nil {
		panic(err)
	}
	// Init sets the file size and maps it, but writes no header. Look again before the first write,
	// at the path that was checked: this also ends mapd if gomsgq used another path.
	dir, filePrefix := queueDir()
	got, err := queueFileSize(dir + filePrefix + name)
	if err != nil {
		refuse(err)
	}
	if got != size+msgqHeaderSize {
		refuse(fmt.Errorf("queue %s has %d bytes after opening, expected %d", dir+filePrefix+name, got, size+msgqHeaderSize))
	}
	return msgq
}
