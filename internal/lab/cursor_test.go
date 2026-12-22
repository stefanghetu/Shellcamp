package lab

import (
	"testing"
	"time"
)

func TestCursorRoundTrip(t *testing.T) {
	c := cursor{at: time.Date(2026, 12, 14, 17, 42, 0, 123456000, time.UTC), id: 2}
	got, err := decodeCursor(c.encode())
	if err != nil {
		t.Fatal(err)
	}
	if !got.at.Equal(c.at) || got.id != c.id {
		t.Fatalf("got %v, want %v", got, c)
	}
}

func TestDecodeCursorRejectsGarbage(t *testing.T) {
	// empty, not base64, no "|", bad time, bad id
	for _, s := range []string{"", "!!!", "bm8tcGlwZQ", "eHw1", "MjAyNi0xMi0xNFQxNzo0MjowMFp8eA"} {
		if _, err := decodeCursor(s); err == nil {
			t.Errorf("decodeCursor(%q) accepted garbage", s)
		}
	}
}

func TestEscapeLike(t *testing.T) {
	if got := escapeLike(`100%_a\b`); got != `100\%\_a\\b` {
		t.Fatalf("got %q", got)
	}
}
