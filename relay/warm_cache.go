// SPDX-License-Identifier: MIT
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/emersion/go-imap/v2"
)

// The operator can stage the remaining Inbox bodies for a large browser scan.
// Same read-only IMAP and encrypted cache as normal sync, no document writes.
// Take at most 16 messages (8 MiB) per request on a single connection.
func warmBatches(rows []entry) [][]entry {
	var out [][]entry
	var part []entry
	var size int64
	for _, m := range rows {
		if m.UID == 0 || m.Size < 1 || m.Size > 8<<20 {
			continue
		}
		if len(part) >= 16 || size+m.Size > 8<<20 {
			out = append(out, part)
			part = nil
			size = 0
		}
		part = append(part, m)
		size += m.Size
	}
	if len(part) > 0 {
		out = append(out, part)
	}
	return out
}
func warmCache(parent context.Context, dbPath string, reader io.Reader, log io.Writer) error {
	var auth login
	if json.NewDecoder(io.LimitReader(reader, 2048)).Decode(&auth) != nil || auth.Email == "" || auth.Password == "" {
		return errLogin
	}
	key, err := loadKey(dbPath)
	if err != nil {
		return err
	}
	st, err := openStorage(dbPath, key)
	clear(key)
	if err != nil {
		return err
	}
	defer st.db.Close()
	s := &relay{store: st, mailDial: mailDial, imap: "imap.gmail.com:993"}
	ctx, cancel := context.WithTimeout(parent, 45*time.Minute)
	defer cancel()
	account := accountID(auth.Email)
	idx, err := st.completeIndex(ctx, account)
	if err != nil || idx == nil {
		return errInbox
	}
	cached := map[string]bool{}
	dbRows, err := st.db.QueryContext(ctx, "SELECT id FROM gmail WHERE id LIKE ?", fmt.Sprintf("%s/%d/%%", account, idx.Validity))
	if err != nil {
		return errStorage
	}
	for dbRows.Next() {
		var id string
		if dbRows.Scan(&id) != nil {
			dbRows.Close()
			return errStorage
		}
		cached[id] = true
	}
	if dbRows.Close() != nil || dbRows.Err() != nil {
		return errStorage
	}
	var pending []entry
	for _, m := range idx.Rows {
		if !cached[bodyID(account, idx.Validity, m.UID)] && m.Size > 0 && m.Size <= 8<<20 {
			pending = append(pending, m)
		}
	}
	fmt.Fprintln(log, "eligible", len(pending))
	if len(pending) == 0 {
		return nil
	}
	c, sel, err := s.connect(ctx, auth)
	if err != nil {
		return errors.New("cache connection unavailable")
	}
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	if sel.UIDValidity != idx.Validity {
		return errInbox
	}
	total := 0
	for i, batch := range warmBatches(sortedHeaders(pending)) {
		start := time.Now()
		var ids imap.UIDSet
		lengths := map[imap.UID]entry{}
		for _, m := range batch {
			ids.AddNum(m.UID)
			lengths[m.UID] = m
		}
		msgs, e := c.Fetch(ids, &imap.FetchOptions{UID: true, BodySection: []*imap.FetchItemBodySection{{Peek: true}}}).Collect()
		if e != nil {
			return errors.New("read-only fetch interrupted")
		}
		var size int64
		for _, m := range msgs {
			want, ok := lengths[m.UID]
			if !ok || len(m.BodySection) != 1 || !matchesLiteral(want, m.BodySection[0].Bytes) || len(m.BodySection[0].Bytes) > browserLimit {
				continue
			}
			delete(lengths, m.UID)
			id := bodyID(account, idx.Validity, m.UID)
			_, err := st.db.ExecContext(ctx, "INSERT OR IGNORE INTO gmail(id,content) VALUES(?,?)", id, st.seal("gmail/"+id, m.BodySection[0].Bytes))
			if err != nil {
				return errStorage
			}
			size += want.Size
			total++
		}
		if i%20 == 0 {
			fmt.Fprintln(log, "cached", total)
		}
		if !pause(ctx, max(time.Second, time.Duration(size)*time.Second/(1<<20))-time.Since(start)) {
			return ctx.Err()
		}
	}
	fmt.Fprintln(log, "complete", total)
	return nil
}
