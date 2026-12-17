package ipohunter

// t5meta.go — label bulan transaksi T5 dinamis (sumber v101d, L14651–L14661).
// Aturan: "BulanLalu - BulanIni Tahun" bila tahun sama, "BulanLalu TahunLalu -
// BulanIni TahunIni" bila lintas tahun. month_short dipakai header kolom
// "(Lot) <short>" / "% <short>". Nama bulan mengikuti ejaan Indonesia
// (Agu/Okt/Nov/Des, bukan Aug/Oct/Dec).

import (
	"time"
)

var bulanFullID = []string{
	"Januari", "Februari", "Maret", "April", "Mei", "Juni",
	"Juli", "Agustus", "September", "Oktober", "November", "Desember",
}

var bulanShortID = []string{
	"Jan", "Feb", "Mar", "Apr", "Mei", "Jun",
	"Jul", "Agu", "Sep", "Okt", "Nov", "Des",
}

// T5Meta adalah label periode transaksi T5.
type T5Meta struct {
	MonthLabel string `json:"month_label"`
	MonthShort string `json:"month_short"`
	YearPrev   int    `json:"year_prev"`
	YearCurr   int    `json:"year_curr"`
}

// BuildT5Meta menghitung label bulan berjalan relatif terhadap bulan lalu.
func BuildT5Meta(now time.Time) T5Meta {
	cm := int(now.Month()) - 1 // 0-based
	cy := now.Year()
	pm := (cm + 11) % 12
	py := cy
	if cm == 0 {
		py = cy - 1
	}

	label := bulanFullID[pm] + " - " + bulanFullID[cm] + " " + itoa(cy)
	if py != cy {
		label = bulanFullID[pm] + " " + itoa(py) + " - " + bulanFullID[cm] + " " + itoa(cy)
	}
	return T5Meta{
		MonthLabel: label,
		MonthShort: bulanShortID[cm],
		YearPrev:   py,
		YearCurr:   cy,
	}
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	buf := [8]byte{}
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}