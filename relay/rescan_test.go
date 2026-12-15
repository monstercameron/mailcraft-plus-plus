// SPDX-License-Identifier: MIT
package main

import (
	"encoding/json"
	"fmt"
	"testing"
)

func rescanFixture(t *testing.T) *mailboxDoc {
	t.Helper()
	msgs := map[uint64]json.RawMessage{}
	for id := uint64(1); id <= 420; id++ {
		label := "Travel"
		if id%2 == 0 {
			label = "Other"
		}
		msgs[id] = json.RawMessage(fmt.Sprintf(`{"id":%d,"uid":%d,"account":1,"folder":2,"categories":[%q,"Personal"]}`, id, id, label))
	}
	msgs[500] = json.RawMessage(`{"id":500,"account":1,"folder":3,"categories":["Travel","Personal"]}`)
	msgs[501] = json.RawMessage(`{"id":501,"account":1,"folder":3,"categories":["Other"]}`)
	msgs[502] = json.RawMessage(`{"id":502,"account":1,"folder":3,"categories":["Travel"],"draft":true}`)
	msgs[503] = json.RawMessage(`{"id":503,"account":1,"folder":5,"categories":["Travel"]}`)
	b, err := asJSON(map[string]any{
		"messages":   msgs,
		"accounts":   json.RawMessage(`[{"id":1,"incoming":{"host":"imap.gmail.com"}}]`),
		"folders":    json.RawMessage(`[{"id":2,"account":1,"kind":"inbox","uidValidity":11},{"id":3,"account":1,"kind":"custom"},{"id":4,"account":1,"kind":"custom"},{"id":5,"account":1,"kind":"junk"}]`),
		"pending":    json.RawMessage(`[{"move":{"account":1,"message":500,"from":"INBOX","uid":500,"to":3}},{"move":{"account":1,"message":501,"from":"INBOX","uid":501,"to":3}}]`),
		"categories": json.RawMessage(`[{"name":"Travel"},{"name":"Other"}]`),
		"rules":      json.RawMessage(`[{"account":1,"id":8,"enabled":true,"conditions":[{"type":"category","value":"Travel"}],"actions":[{"type":"moveTo","value":3}]}]`),
	})
	if err != nil {
		t.Fatal(err)
	}
	d, err := parseDoc(b)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestRescanDeletedAndGrace(t *testing.T) {
	a, b := rescanFixture(t), rescanFixture(t)
	b.fields["categories"] = json.RawMessage(`[{"name":"Other"}]`)
	b.messages[500] = json.RawMessage(`{"id":500,"account":1,"folder":3,"categories":["Personal"]}`)
	q := updateRescan(a, b, rescanQueue{}, 500)
	if q.Due != 60500 || len(q.Items) != 211 || q.Items[500].UID != 500 || !q.Items[500].Managed || q.Items[2].UID != 0 {
		t.Fatal(q.Due, len(q.Items), q.Items[500])
	}
	c := rescanFixture(t)
	q = updateRescan(b, c, q, 42000)
	if q.Due != 102000 || len(q.Items) != 211 {
		t.Fatal("addition must reset grace and retain original affected set")
	}
	d := rescanFixture(t)
	d.fields["neuralGuidance"] = json.RawMessage(`[{"account":1,"rule":8,"category":"Travel","include":"airlines"}]`)
	q = updateRescan(c, d, q, 43000)
	if q.Due != 102000 || q.Total != 211 || len(q.Items) != 211 {
		t.Fatal("guidance alone must leave any existing recheck alone")
	}
	if len(q.window()) != rescanWindow {
		t.Fatal("unbounded batch")
	}
	e := rescanFixture(t)
	e.fields["rescanReceipt"] = json.RawMessage(`{"account":1,"all":99999}`)
	q = updateRescan(d, e, q, 50000)
	if q.Due != 0 || len(q.Items) != 2 || q.Items[501].UID != 501 || q.Items[501].Managed {
		t.Fatal("explicit filed half must leave Inbox and junk to their own flows", q)
	}
}

func TestRescanOffPageRenameAndReceipts(t *testing.T) {
	d := rescanFixture(t)
	raw, _ := d.encode(d.messages)
	v, err := project(raw, "base", 0)
	if err != nil || v.visible[1] {
		t.Fatal("first item must be off-page")
	}
	edit, _ := parseDoc(v.body)
	edit.fields["categories"] = json.RawMessage(`[{"name":"Trips"},{"name":"Other"}]`)
	edit.fields["rules"] = json.RawMessage(`[{"account":1,"id":8,"enabled":true,"conditions":[{"type":"category","value":"Trips"}],"actions":[{"type":"moveTo","value":3}]}]`)
	body, _ := edit.encode(edit.messages)
	saved, merged, err := v.merge(body)
	if err != nil {
		t.Fatal(err)
	}
	var batch struct {
		Generation uint64
		Rows       []struct {
			ID      uint64
			Message json.RawMessage
			Tags    []string
		}
	}
	if err = json.Unmarshal(saved.rescan, &batch); err != nil || len(batch.Rows) != 16 || len(batch.Rows[0].Message) == 0 || len(batch.Rows[0].Tags) != 2 {
		t.Fatal("missing rename or unloaded row", err)
	}
	reopened, err := project(merged, saved.rev, 0)
	if err != nil {
		t.Fatal(err)
	}
	page, _ := parseDoc(reopened.body)
	if page.fields["rescanJobs"] != nil || page.fields["rescanBatch"] == nil {
		t.Fatal("must restore only first window")
	}
	page.messages[1] = batch.Rows[0].Message
	page.fields["rescanReceipt"] = json.RawMessage(fmt.Sprintf(`{"account":1,"generation":%d,"done":[1]}`, batch.Generation))
	body, _ = page.encode(page.messages)
	_, merged, err = reopened.merge(body)
	if err != nil {
		t.Fatal(err)
	}
	full, _ := parseDoc(merged)
	q := readQueue(full)
	if len(q.Items) != 210 || q.Items[1].UID != 0 || len(full.messages) != 424 {
		t.Fatal("ack did not commit with message or lost mail")
	}
}
