// SPDX-License-Identifier: MIT
package main

import (
	"encoding/json"
	"github.com/emersion/go-imap/v2"
	"testing"
)

func TestArrivalCursorsAndPinnedRetries(t *testing.T) {
	rows := make([]entry, 0)
	messages := map[uint64]mailboxMessage{}
	for i := 450; i > 0; i-- {
		rows = append(rows, entry{UID: imap.UID(i)})
		messages[uint64(i)] = mailboxMessage{ID: uint64(i), Account: 1, Folder: 2, UID: uint32(i), Date: int64(i)}
	}
	after := imap.UID(100)
	for after < 450 {
		batch := arrivals(rows, after, 32)
		if len(batch) == 0 || len(batch) > 32 {
			t.Fatal("wrong batch size")
		}
		for _, r := range batch {
			if r.UID != after+1 {
				t.Fatal("gap")
			}
			after = r.UID
		}
	}
	if len(arrivals(rows, 450, 32)) != 0 {
		t.Fatal("replayed a completed UID")
	}
	data, err := json.Marshal(map[string]any{"folders": []inboxFolder{{ID: 2, Account: 1, Kind: "inbox", UIDValidity: 10}}, "messages": messages,
		"neuralQueue": map[string]any{"account": 1, "epoch": 10, "through": 445, "pending": map[string]any{"401": map[string]any{"due": 8899}}}})
	if err != nil {
		t.Fatal(err)
	}
	view, err := project(data, "rev", 2)
	if err != nil {
		t.Fatal(err)
	}
	if !view.visible[401] || !view.visible[450] || view.visible[399] || len(view.visible) != 56 {
		t.Fatal("wrong resume page")
	}
	_, merged, err := view.merge(view.body)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := parseDoc(merged)
	if err != nil || len(doc.messages) != 450 {
		t.Fatal("lost off-page mail")
	}
}
