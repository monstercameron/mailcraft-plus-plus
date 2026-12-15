// SPDX-License-Identifier: MIT
package main

import (
	"bytes"
	"encoding/json"
	"net/mail"
	"slices"
	"sort"

	"github.com/emersion/go-imap/v2"
)

// These are live source UIDs, not local message IDs. Nothing is refiled.
// The browser can use ordinary message actions on the same canonical rows.
type mailWindow struct {
	All, Inbox, Unread                []imap.UID
	AllTotal, InboxTotal, UnreadTotal int
}

func (m mailboxMessage) effectiveRead(inbox uint64, src entry) bool {
	if m.ID == 0 || (m.Folder == inbox && m.Synced != nil && m.Synced.UID == uint32(src.UID) && m.Synced.Read == m.Read) {
		return slices.Contains(src.Flags, imap.FlagSeen)
	}
	return m.Read
}

func (d *mailboxDoc) mailWindow(idx *index, page int) *mailWindow {
	if len(d.inbox) != 1 {
		return nil
	}
	var inbox inboxFolder
	for _, f := range d.inbox {
		inbox = f
	}
	if inbox.UIDValidity != idx.Validity {
		return nil
	}
	type candidate struct {
		uid           imap.UID
		date          int64
		inbox, unread bool
	}
	orders := make([]candidate, 0, len(idx.Rows))
	for _, src := range idx.Rows {
		if hasDraftFlag(src.Flags) {
			continue
		}
		m, known := d.byUID[uint32(src.UID)]
		if known && (m.ID == 0 || m.Account != inbox.Account || m.Draft || !d.visibleFolders[m.Folder]) {
			continue
		}
		date := m.Received
		if !known {
			if msg, err := mail.ReadMessage(bytes.NewReader(src.Header)); err == nil {
				if t, err := msg.Header.Date(); err == nil {
					date = t.Unix()
				}
			}
		}
		inInbox := !known || m.Folder == inbox.ID
		orders = append(orders, candidate{src.UID, max(0, min(date, 253402300799)), inInbox, inInbox && !m.effectiveRead(inbox.ID, src)})
	}
	// The complete index already has descending UIDs to break equal dates.
	sort.SliceStable(orders, func(i, j int) bool { return orders[i].date > orders[j].date })
	list := &mailWindow{All: []imap.UID{}, Inbox: []imap.UID{}, Unread: []imap.UID{}}
	for _, m := range orders {
		if list.AllTotal/inboxPageSize == page {
			list.All = append(list.All, m.uid)
		}
		list.AllTotal++
		if m.inbox {
			if list.InboxTotal/inboxPageSize == page {
				list.Inbox = append(list.Inbox, m.uid)
			}
			list.InboxTotal++
		}
		if m.unread {
			if list.UnreadTotal/inboxPageSize == page {
				list.Unread = append(list.Unread, m.uid)
			}
			list.UnreadTotal++
		}
	}
	return list
}

func mailboxAccount(raw []byte) string {
	var envelope struct{ Accounts []struct{ Email string } }
	if json.Unmarshal(raw, &envelope) == nil && len(envelope.Accounts) == 1 && envelope.Accounts[0].Email != "" {
		return accountID(envelope.Accounts[0].Email)
	}
	return ""
}
