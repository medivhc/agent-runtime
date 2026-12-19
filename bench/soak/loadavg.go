package main

import (
	"os"
	"strconv"
	"strings"
)

// parseLoadAvg parses the 1/5/15-minute load averages from the first line of
// Linux /proc/loadavg. Trailing runnable/total and pid fields are ignored.
func parseLoadAvg(raw []byte) ([3]float64, bool) {
	var out [3]float64
	line := strings.SplitN(string(raw), "\n", 2)[0]
	fields := strings.Fields(line)
	if len(fields) < 3 {
		return out, false
	}
	for i := 0; i < 3; i++ {
		v, err := strconv.ParseFloat(fields[i], 64)
		if err != nil {
			return [3]float64{}, false
		}
		out[i] = v
	}
	return out, true
}

func readLoadAvg(path string) ([3]float64, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return [3]float64{}, false
	}
	return parseLoadAvg(raw)
}

func hostLoadAvg() ([3]float64, bool) {
	return readLoadAvg("/proc/loadavg")
}
