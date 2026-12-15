// SPDX-License-Identifier: MIT
package main

import (
	"encoding/json"
	"testing"
)

func TestImportantPinsStayBoundedAndReversible(t *testing.T) {
	rows := map[uint64]mailboxMessage{}
	marks := map[uint64]map[string]bool{}
	for i := uint64(1); i <= 300; i++ {
		rows[i] = mailboxMessage{ID: i, Account: 1, Folder: 2, UID: uint32(i)}
		if i <= 50 {
			marks[i] = map[string]bool{"important": i != 49}
		}
	}
	doc := map[string]any{"folders": []inboxFolder{{ID: 2, Account: 1, Kind: "inbox"}}, "messages": rows, "learnedImportance": map[string]any{"marks": marks}}
	raw, _ := json.Marshal(doc)
	first, e := project(raw, "v1", 0)
	if e != nil || len(first.visible) != 232 || !first.visible[50] || first.visible[49] || first.total != 300 {
		t.Fatal("bad priority projection", e)
	}
	edited, e := parseDoc(first.body)
	if e != nil {
		t.Fatal(e)
	}
	marks[50]["important"] = false
	edited.fields["learnedImportance"], _ = json.Marshal(doc["learnedImportance"])
	data, e := edited.encode(edited.messages)
	if e != nil {
		t.Fatal(e)
	}
	_, full, e := first.merge(data)
	if e != nil {
		t.Fatal(e)
	}
	after, e := project(full, "v2", 0)
	if e != nil || after.visible[50] || after.total != 300 {
		t.Fatal("mark did not clear", e)
	}
	page, e := project(full, "v2", 1)
	if e != nil || !page.visible[50] || len(page.visible) != 100 {
		t.Fatal("off-page message lost", e)
	}
}
