package sandbox

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// ParseListeningPorts returns the listening ports from /proc/net/tcp or tcp6.
// A line reads "0: 00000000:0050 00000000:0000 0A ...": local address:port
// in hex (0x50 = 80), then remote, then state (0A = LISTEN).
func ParseListeningPorts(data []byte) []uint16 {
	var ports []uint16
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) < 4 || f[3] != "0A" {
			continue // header, or not listening
		}
		_, hexPort, _ := strings.Cut(f[1], ":")
		p, err := strconv.ParseUint(hexPort, 16, 16)
		if err == nil && !slices.Contains(ports, uint16(p)) { // v4 and v6 list the same port
			ports = append(ports, uint16(p))
		}
	}
	return ports
}

// Key reads key from a flat keyed cgroup file, lines of "key value".
func Key(data []byte, key string) (uint64, error) {
	for line := range strings.Lines(string(data)) {
		if f := strings.Fields(line); len(f) == 2 && f[0] == key {
			return strconv.ParseUint(f[1], 10, 64)
		}
	}
	return 0, fmt.Errorf("no %s in the cgroup file", key)
}
