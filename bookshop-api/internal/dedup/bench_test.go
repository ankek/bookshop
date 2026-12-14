package dedup

import (
	"fmt"
	"math/rand/v2"
	"testing"
	"time"
)

// synthRows builds n synthetic rows (DEC-116) where about dupPct percent are
// copies of an earlier row (same title and authors, sometimes the same ISBN).
func synthRows(n, dupPct int) []Row {
	rng := rand.New(rand.NewPCG(1, 2))
	base := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	rows := make([]Row, 0, n)
	for i := range n {
		id := int64(i + 1)
		if i > 0 && rng.IntN(100) < dupPct {
			r := rows[rng.IntN(len(rows))]
			r.ID = id
			r.FileType = "fb2"
			r.AddedAt = base.Add(time.Duration(i) * time.Minute)
			rows = append(rows, r)
			continue
		}
		rows = append(rows, Row{
			ID:           id,
			Title:        fmt.Sprintf("Synthetic Title %d Volume", i),
			Authors:      []string{fmt.Sprintf("Given%d Family%d", i%977, i)},
			ISBN13:       synthISBN13(i),
			Language:     "en",
			FileType:     "epub",
			PrimarySize:  int64(1000 + i%5000),
			AddedAt:      base.Add(time.Duration(i) * time.Minute),
			Completeness: i % 9,
		})
	}
	return rows
}

// synthISBN13 returns a valid ISBN-13 for every third row, else "".
func synthISBN13(i int) string {
	if i%3 != 0 {
		return ""
	}
	body := fmt.Sprintf("978%09d", i)
	return body + string(rune('0'+isbn13Check(body)))
}

func BenchmarkGroup100k(b *testing.B) {
	rows := synthRows(100_000, 8)
	b.ReportAllocs()
	b.ResetTimer()
	var gs []Cluster
	for i := 0; i < b.N; i++ {
		gs = Group(rows, nil)
	}
	if len(gs) == 0 {
		b.Fatal("expected duplicate groups in the synthetic data")
	}
}
