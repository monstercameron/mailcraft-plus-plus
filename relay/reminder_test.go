// SPDX-License-Identifier: MIT
package main

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

func TestOffPageReminders(t *testing.T) {
	now := time.Now().UTC()
	day := func(delta int) string { return now.AddDate(0, 0, delta).Format(time.DateOnly) }
	rows := map[uint64]map[string]any{}
	for i := uint64(1); i <= 300; i++ {
		rows[i] = map[string]any{"id": i, "account": 1, "folder": 2, "uid": i}
	}
	reminders := []map[string]any{
		{"message": 1, "day": day(1)},
		{"message": 2, "day": day(1), "dismissed": true},
		{"message": 3, "day": day(-4)},
		{"message": 4, "day": day(10)},
		{"message": 1, "day": day(0)},
	}
	doc := map[string]any{"folders": []inboxFolder{{ID: 2, Account: 1, Kind: "inbox"}}, "messages": rows, "mailDateReminders": reminders}
	raw, _ := json.Marshal(doc)
	first, e := project(raw, "v", 0)
	if e != nil || !first.visible[1] || len(first.visible) != 201 || first.total != 300 || !first.visible[101] {
		t.Fatal("due row did not accompany stable page", e)
	}
	for _, id := range []uint64{2, 3, 4} {
		if first.visible[id] {
			t.Fatal("dismissed or distant row appeared", id)
		}
	}
	second, e := project(raw, "v", 1)
	if e != nil || len(second.visible) != 100 || !second.visible[1] {
		t.Fatal("original page changed", e)
	}
	edited, e := parseDoc(first.body)
	if e != nil {
		t.Fatal(e)
	}
	edited.fields["mailDateReminders"] = json.RawMessage(fmt.Sprintf(`[{"message":1,"day":%q,"dismissed":true}]`, day(1)))
	changed, _ := edited.encode(edited.messages)
	_, merged, e := first.merge(changed)
	if e != nil {
		t.Fatal(e)
	}
	restored, e := project(merged, "v2", 0)
	if e != nil || len(restored.visible) != 200 || restored.visible[1] || restored.total != 300 {
		t.Fatal("dismissal changed normal page", e)
	}
	original, e := project(merged, "v2", 1)
	if e != nil || !original.visible[1] || !original.visible[2] || len(original.visible) != 100 {
		t.Fatal("dismissal lost off-page mail", e)
	}
	for id := 5; id < 100; id++ {
		reminders = append(reminders, map[string]any{"message": id, "day": day(1)})
	}
	doc["mailDateReminders"] = reminders
	raw, _ = json.Marshal(doc)
	capped, e := project(raw, "v3", 0)
	if e != nil || len(capped.visible) != 232 {
		t.Fatal("reminder projection is not bounded", e)
	}
}
