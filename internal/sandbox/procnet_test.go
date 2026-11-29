package sandbox

import (
	"slices"
	"testing"
)

// only the columns the parser reads: sl, local address:port, remote, state.
const procNetTCP = `
  sl  local_address rem_address   st
   0: 00000000:0050 00000000:0000 0A
   1: 0100007F:1F90 0100007F:C350 01
`

const procNetTCP6 = `
   0: 00000000000000000000000000000000:0050 00000000000000000000000000000000:0000 0A
   1: 00000000000000000000000000000000:1F91 00000000000000000000000000000000:0000 0A
`

func TestParseListeningPorts(t *testing.T) {
	// 0x50 = 80 listens on v4 and v6, counted once
	// 0x1F90 = 8080 is an open connection (01), not listening
	// 0x1F91 = 8081 listens on v6 only
	got := ParseListeningPorts([]byte(procNetTCP + procNetTCP6))
	if want := []uint16{80, 8081}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}
