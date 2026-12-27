package cereal

import (
	"fmt"
	"log/slog"
	"os"
	"regexp"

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
)

var (
	shmDir = "/dev/shm/"

	numReadersPattern = regexp.MustCompile(`(?m)^\s*#\s*define\s+NUM_READERS\s+([0-9]+)\b`)

	// every queue mapd or its cli opens; all are checked before the first one is touched
	queueNames = []string{
		"mapdOut", "mapdExtendedOut", "mapdIn", "mapdCli", "carState", "modelV2",
		"selfdriveState", "gpsLocation", "gpsLocationExternal",
	}
)

// CheckMsgqLayout proves, without opening a queue for writing, that openpilot uses our layout.
func CheckMsgqLayout() error {
	header := os.Getenv("MAPD_MSGQ_HEADER")
	if header == "" {
		header = "/data/openpilot/msgq_repo/msgq/msgq.h"
	}
	contents, err := os.ReadFile(header)
	if err != nil {
		return fmt.Errorf("cannot prove the msgq layout: %w", err)
	}
	match := numReadersPattern.FindSubmatch(contents)
	if match == nil {
		return fmt.Errorf("cannot prove the msgq layout: no NUM_READERS in %s", header)
	}
	if string(match[1]) != fmt.Sprint(msgqReaders) {
		return fmt.Errorf("%s has NUM_READERS %s, this mapd is built for %d", header, match[1], msgqReaders)
	}
	if !gomsgq.IsPrefixedMsgq() {
		return fmt.Errorf("msgq queues are not prefixed: start mapd with USE_MSGQ_PREFIX=true")
	}

	// The queues in use are the truth about the running processes, msgq.h only about the source.
	dir := shmDir + gomsgq.MSGQ_PREFIX
	if gomsgq.OPENPILOT_PREFIX != "" {
		dir += gomsgq.OPENPILOT_PREFIX + "/"
	}
	for _, name := range queueNames {
		info, err := os.Stat(dir + name)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("cannot check queue %s: %w", name, err)
		}
		want := settings.GetSegmentSize(name) + msgqHeaderSize
		if info.Size() != 0 && info.Size() != want { // 0: another process is creating it now
			return fmt.Errorf("queue %s has %d bytes, this mapd needs %d (%d readers): other msgq version or an old queue (a reboot clears it)",
				dir+name, info.Size(), want, msgqReaders)
		}
	}
	return nil
}

// openQueue is the only way mapd opens a queue.
func openQueue(name string) gomsgq.Msgq {
	if err := CheckMsgqLayout(); err != nil {
		slog.Error("MAPD REFUSES TO START: msgq layout does not fit", "error", err)
		fmt.Fprintf(os.Stderr, "MAPD REFUSES TO START: msgq layout does not fit: %v\n", err)
		os.Exit(layoutExitCode)
	}
	msgq := gomsgq.Msgq{}
	if err := msgq.Init(name, settings.GetSegmentSize(name), msgqReaders); err != nil {
		panic(err)
	}
	return msgq
}
