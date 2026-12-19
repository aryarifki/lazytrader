package idx

import (
	"testing"
	"time"
)

// TestSetRate memverifikasi pacing anggaran ADENDUM 3: 12/menit -> gap 5 detik,
// nilai <= 0 -> default 350 ms. Tidak menyentuh jaringan.
func TestSetRate(t *testing.T) {
	c := &Client{}
	if c.minGap != 0 {
		t.Fatalf("minGap awal bukan nol: %v", c.minGap)
	}
	c.SetRate(12)
	if want := 5 * time.Second; c.minGap != want {
		t.Fatalf("SetRate(12): minGap = %v, want %v", c.minGap, want)
	}
	c.SetRate(20)
	if want := 3 * time.Second; c.minGap != want {
		t.Fatalf("SetRate(20): minGap = %v, want %v", c.minGap, want)
	}
	c.SetRate(0)
	if want := 350 * time.Millisecond; c.minGap != want {
		t.Fatalf("SetRate(0): minGap = %v, want %v", c.minGap, want)
	}
	c.SetRate(-1)
	if want := 350 * time.Millisecond; c.minGap != want {
		t.Fatalf("SetRate(-1): minGap = %v, want %v", c.minGap, want)
	}
}
