// SPDX-License-Identifier: MIT
package main

import (
	"github.com/emersion/go-imap/v2"
	"testing"
)

func TestCacheBounded(t *testing.T) {
	rows := []entry{{UID: 1, Size: 8 << 20}, {UID: 2, Size: 9 << 20}, {UID: 3, Size: 0}}
	for n := 4; n < 50; n++ {
		rows = append(rows, entry{UID: imap.UID(n), Size: 15})
	}
	got := 0
	for _, batch := range warmBatches(rows) {
		var size int64
		for _, m := range batch {
			size += m.Size
			got++
		}
		if size > 8<<20 || len(batch) > 16 || len(batch) == 0 {
			t.Fatal("batch exceeded bound")
		}
	}
	if got != 47 {
		t.Fatal(got)
	}
}
