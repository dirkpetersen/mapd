package cereal

import (
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"pfeifer.dev/mapd/settings"
)

// Newer openpilot versions keep cereal inside the openpilot package.
var cerealDirs = []string{"openpilot/cereal", "cereal"}

var installedQueueSizes = sync.OnceValues(func() (queueSizes, error) {
	return findQueueSizes(openpilotDir())
})

// findQueueSizes uses the first cereal folder with service definitions. Without
// one the sizes are unknown, unless the user set the reader capacity by hand,
// which is how mapd runs on a machine without openpilot.
func findQueueSizes(root string) (queueSizes, error) {
	for _, dir := range cerealDirs {
		if sizes, found := detectQueueSizes(filepath.Join(root, dir)); found {
			return sizes, nil
		}
	}
	if readers, err := settings.Settings.EffectiveMsgqQueueSize(); err == nil && readers > 0 {
		slog.Warn("no openpilot service definitions found, using built-in queue sizes", "openpilot", root)
		return queueSizes{}, nil
	}
	return nil, fmt.Errorf("queue sizes are unknown, no services.h or services.py in %s/{%s}", root, strings.Join(cerealDirs, ","))
}

// queueSizes has the bytes per service. 0 is a service that openpilot defines
// with a size that mapd cannot read.
type queueSizes map[string]int64

func (sizes queueSizes) segmentSize(name string) int64 {
	if size := sizes[name]; size > 0 {
		return size
	}
	return settings.GetSegmentSize(name)
}

var (
	// Require both decimation and queue size: legacy headers end at decimation.
	headerService = regexp.MustCompile(`(?m)^\s*\{\s*"(\w+)"\s*,\s*\{\s*"(\w+)"\s*,\s*(?:true|false)\s*,\s*[\d.]+\s*,\s*-?\d+\s*,\s*(\d+)\s*\}\s*\}`)
	queueClass    = regexp.MustCompile(`(?m)^class QueueSize\b[^\n]*:\s*\n((?:[ \t]+[^\n]*\n|\n)*)`)
	queueMember   = regexp.MustCompile(`(?m)^[ \t]+(\w+)\s*=\s*([^#\n]+)`)
	queueDefault  = regexp.MustCompile(`\bqueue_size\s*(?::\s*QueueSize)?\s*=\s*([^,)\n]+)`)
	serviceName   = regexp.MustCompile(`(?m)^\s*(?:\{\s*"(\w+)"\s*,\s*\{|["'](\w+)["']\s*:)`)
	pythonService = regexp.MustCompile(`(?m)^\s*["'](\w+)["']\s*:\s*\(\s*(?:True|False)\s*,\s*([^()#]+)\)\s*,?\s*$`)
)

// detectQueueSizes reports found also for older definitions, which have no queue sizes.
func detectQueueSizes(dir string) (sizes queueSizes, found bool) {
	sizes = make(queueSizes)
	source := ""
	if data, err := os.ReadFile(filepath.Join(dir, "services.py")); err == nil {
		found = true
		source += string(data) + "\n"
		parseServiceTuples(string(data), sizes)
	}
	// Prefer the resolved byte counts compiled into openpilot's native clients.
	if data, err := os.ReadFile(filepath.Join(dir, "services.h")); err == nil {
		found = true
		source += string(data)
		for _, m := range headerService.FindAllStringSubmatch(string(data), -1) {
			if size := sizeProduct(m[3]); m[1] == m[2] && size > 0 {
				sizes[m[1]] = size
			}
		}
	}
	if len(sizes) > 0 { // else these definitions are older than the queue sizes
		for _, m := range serviceName.FindAllStringSubmatch(source, -1) {
			sizes[m[1]+m[2]] += 0
		}
	}
	return sizes, found
}

func parseServiceTuples(source string, sizes queueSizes) {
	source = regexp.MustCompile(`#[^\n]*`).ReplaceAllString(source, "") + "\n"
	members := make(map[string]int64)
	if class := queueClass.FindStringSubmatch(source); class != nil {
		for _, m := range queueMember.FindAllStringSubmatch(class[1], -1) {
			members["QueueSize."+m[1]] = sizeProduct(m[2])
		}
	}
	var defaultExpr string
	if m := queueDefault.FindStringSubmatch(source); m != nil {
		defaultExpr = m[1]
	}
	for _, m := range pythonService.FindAllStringSubmatch(source, -1) {
		// After should_log: frequency, optional decimation, optional queue size.
		fields := strings.Split(strings.TrimSuffix(strings.TrimSpace(m[2]), ","), ",")
		expr := defaultExpr
		switch len(fields) {
		case 1, 2:
		case 3:
			expr = fields[2]
		default:
			continue
		}
		size, ok := members[strings.TrimSpace(expr)]
		if !ok {
			size = sizeProduct(expr)
		}
		if size > 0 {
			sizes[m[1]] = size
		}
	}
}

// Accept integer byte counts and products like 250 * 1024 without running Python.
func sizeProduct(expr string) int64 {
	size := int64(1)
	for factor := range strings.SplitSeq(expr, "*") {
		n, err := strconv.ParseInt(strings.TrimSpace(factor), 10, 64)
		if err != nil || n <= 0 || size > math.MaxInt64/n {
			return 0
		}
		size *= n
	}
	return size
}
