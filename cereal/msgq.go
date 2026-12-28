package cereal

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pfeiferj/gomsgq"
	"pfeifer.dev/mapd/settings"
)

const (
	defaultOpenpilotDir = "/data/openpilot"
	msgqHeaderPath      = "msgq_repo/msgq/msgq.h"

	// EX_CONFIG: this mapd cannot share queues with the installed openpilot.
	layoutExitCode = 78
)

var (
	commentPattern    = regexp.MustCompile(`(?s)/\*.*?\*/|//[^\n]*`)
	numReadersPattern = regexp.MustCompile(`(?m)^\s*#\s*define\s+NUM_READERS\b(.*)$`)

	// Every queue that mapd or its cli opens.
	queueNames = []string{
		"mapdOut", "mapdExtendedOut", "mapdIn", "mapdCli", "carState", "modelV2",
		"selfdriveState", "gpsLocation", "gpsLocationExternal",
	}

	checkQueuesOnce sync.Once
)

// openpilotDir returns the openpilot source tree that defines the queue layout.
func openpilotDir() string {
	if dir := os.Getenv("MAPD_OPENPILOT_DIR"); dir != "" {
		return dir
	}
	return defaultOpenpilotDir
}

// maxReaders returns openpilot's configured msgq reader capacity. Mapd must
// create a queue with the same capacity as the other processes sharing it.
func maxReaders() (int64, error) {
	size, err := settings.Settings.EffectiveMsgqQueueSize()
	if err != nil || size > 0 {
		return size, err
	}
	return detectMaxReaders(filepath.Join(openpilotDir(), msgqHeaderPath))
}

func detectMaxReaders(headerPath string) (int64, error) {
	contents, err := os.ReadFile(headerPath)
	if err != nil {
		return 0, fmt.Errorf("msgq reader capacity is unknown, set MAPD_OPENPILOT_DIR or msgq_queue_size: %w", err)
	}
	readers, err := parseMaxReaders(contents)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", headerPath, err)
	}
	return readers, nil
}

func parseMaxReaders(contents []byte) (int64, error) {
	matches := numReadersPattern.FindAllStringSubmatch(commentPattern.ReplaceAllString(string(contents), " "), -1)
	if len(matches) != 1 {
		return 0, fmt.Errorf("found %d definitions of NUM_READERS, want 1", len(matches))
	}
	readers, err := strconv.ParseInt(strings.TrimSpace(matches[0][1]), 10, 64)
	if err != nil || readers <= 0 {
		return 0, fmt.Errorf("NUM_READERS is not a positive number: %q", matches[0][1])
	}
	return readers, nil
}

// queuePath mirrors the file names in gomsgq and openpilot's msgq.cc.
func queuePath(name string) string {
	path := gomsgq.PATH_PREFIX
	if _, err := os.Stat(path); err != nil {
		path = gomsgq.ALT_PATH_PREFIX
	}
	if gomsgq.IsPrefixedMsgq() {
		path += gomsgq.MSGQ_PREFIX
	}
	if gomsgq.OPENPILOT_PREFIX != "" {
		path += gomsgq.OPENPILOT_PREFIX + "/"
	}
	return path + name
}

// checkQueue compares an existing queue with the layout mapd would use, without
// writing to it. Msgq stores no layout version, and opening a queue with another
// size truncates it under the processes that use it.
func checkQueue(name string, segmentSize, readers int64) error {
	path := queuePath(name)
	want := segmentSize + (&gomsgq.Msgq{MaxReaders: readers}).HeaderSize()
	size := int64(0)
	for try := 0; size == 0 && try < 50; try++ { // empty: another process is creating it, wait up to 1 s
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
		return fmt.Errorf("queue %s has %d bytes, but %d readers and a segment of %d bytes need %d; "+
			"openpilot runs with another msgq layout, or the queue is left over from one (a reboot clears it)",
			path, size, readers, segmentSize, want)
	}
	return nil
}

// checkQueues proves the layout of all queues before mapd creates the first one.
func checkQueues() error {
	readers, err := maxReaders()
	if err != nil {
		return err
	}
	sizes, err := installedQueueSizes()
	if err != nil {
		return err
	}
	for _, name := range queueNames {
		size, defined := sizes[name]
		if defined && size == 0 {
			return fmt.Errorf("openpilot defines the service %s, but its queue size cannot be read", name)
		}
		if !defined && len(sizes) > 0 && name != "mapdCli" { // openpilot does not use mapdCli
			slog.Warn("openpilot does not define this service, using the built-in queue size", "service", name)
		}
		if err := checkQueue(name, sizes.segmentSize(name), readers); err != nil {
			return err
		}
	}
	return nil
}

func initQueue(name string) (gomsgq.Msgq, error) {
	msgq := gomsgq.Msgq{}
	readers, err := maxReaders()
	if err != nil {
		return msgq, err
	}
	sizes, err := installedQueueSizes()
	if err != nil {
		return msgq, err
	}
	size := sizes.segmentSize(name)
	if err := checkQueue(name, size, readers); err != nil {
		return msgq, err
	}
	return msgq, msgq.Init(name, size, readers)
}

// openQueue is the only way to open a queue. A wrong layout corrupts the messages
// of other openpilot processes, so mapd stops instead of guessing one.
func openQueue(name string) gomsgq.Msgq {
	checkQueuesOnce.Do(func() {
		if err := checkQueues(); err != nil {
			refuse(err)
		}
	})
	msgq, err := initQueue(name)
	if err != nil {
		refuse(err)
	}
	return msgq
}

func refuse(err error) {
	slog.Error("mapd stops, it cannot share queues with openpilot", "error", err)
	os.Exit(layoutExitCode)
}
