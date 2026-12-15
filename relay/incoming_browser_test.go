// SPDX-License-Identifier: MIT
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
)

// Interactive test: MAIL_INCOMING_TEST=1 go test -run TestIncomingBrowser -timeout 15m -v.
// No live providers, credentials or personal account data. The oldest job fails twice.
func TestIncomingBrowser(t *testing.T) {
	if os.Getenv("MAIL_INCOMING_TEST") != "1" {
		t.Skip("local browser fixture")
	}
	const email = "inbox@example.org"
	s, err := newRelay("../dist/web", "http://127.0.0.1:8792", "")
	if err != nil {
		t.Fatal(err)
	}
	s.store, err = openStorage(t.TempDir()+"/test.sqlite", make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	defer s.store.db.Close()
	s.mailDial = func(context.Context, string) (net.Conn, error) { return nil, errors.New("offline fixture") }
	var guard sync.Mutex
	calls := map[string]int{}
	active := 0
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/jev" {
			var req struct{ Input []mailPrompt }
			if json.NewDecoder(r.Body).Decode(&req) != nil || len(req.Input) < 2 {
				w.WriteHeader(400)
				return
			}
			if strings.Contains(req.Input[len(req.Input)-1].Content, "quota demo") {
				w.WriteHeader(429)
				fmt.Fprint(w, `{"error":{"code":"credit_balance_exhausted"}}`)
				return
			}
			// Make the interactive fixture show exactly which edits reached the model boundary.
			content := "Demo only. Received text (no live model connected)\n\n" + req.Input[len(req.Input)-1].Content
			if strings.Contains(req.Input[0].Content, "Independently review") {
				content = "UNSURE"
				if strings.Contains(req.Input[1].Content, "Notice 4") {
					content = "JUNK"
				}
				if strings.Contains(req.Input[1].Content, "Notice 5") {
					content = "LEGITIMATE"
				}
				fmt.Println("Luna review", content)
			}
			if strings.Contains(req.Input[0].Content, "email-list") {
				fmt.Println("List summary requested")
				time.Sleep(4 * time.Second)
				content = "Revised agenda requested by Friday for review at Monday's planning meeting."
			}
			fmt.Fprintf(w, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":%q}]}]}`, content)
			return
		}
		var in struct {
			State     struct{ Subject string }
			Questions map[string]any
		}
		if json.NewDecoder(r.Body).Decode(&in) != nil {
			w.WriteHeader(400)
			return
		}
		guard.Lock()
		active++
		calls[in.State.Subject]++
		n := calls[in.State.Subject]
		fmt.Printf("subject %q attempt %d active %d\n", in.State.Subject, n, active)
		guard.Unlock()
		defer func() { guard.Lock(); active--; guard.Unlock() }()
		time.Sleep(700 * time.Millisecond)
		if in.State.Subject == "Notice 1" && n <= 2 {
			w.WriteHeader(503)
			return
		}
		results := map[string]any{}
		for k := range in.Questions {
			score := 0.02
			if k == "spam" && in.State.Subject == "Notice 2" || k == "tag0" && in.State.Subject != "Notice 3" {
				score = 0.99
			}
			if k == "spam" && (in.State.Subject == "Notice 4" || in.State.Subject == "Notice 5" || in.State.Subject == "Notice 6") {
				score = 0.86
			}
			results[k] = map[string]any{"type": "noul", "noul": score}
		}
		json.NewEncoder(w).Encode(map[string]any{"answers": results})
	}))
	defer model.Close()
	s.jev = endpoint{model.URL + "/jev", ""}
	s.llm = endpoint{model.URL, ""}
	s.responsesAPI = true
	s.llmModel = defaultMailModel
	idx := index{Validity: 55}
	for i := 6; i > 0; i-- {
		head := fmt.Sprintf("From: Sender <sender%d@example.org>\r\nTo: Test <inbox@example.org>\r\nSubject: Notice %d\r\nMessage-ID: <msg-%d@example.org>\r\nDate: Mon, 14 Dec 2026 13:00:0%d +0000\r\n\r\n", i, i, i, i)
		mime := head + "I`d like to have a revised agenda by Friday.\r\n"
		if i == 3 {
			head = strings.TrimSuffix(head, "\r\n") + "MIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=qa123\r\n\r\n"
			mime = head + "--qa123\r\nContent-Type: text/plain\r\n\r\nPlease revise the agenda by Friday.\r\n--qa123\r\nContent-Type: text/plain\r\nContent-Disposition: attachment; filename=agenda.txt\r\n\r\nFriday agenda\r\n--qa123--\r\n"
		}
		uid := imap.UID(10 + i)
		idx.Rows = append(idx.Rows, entry{uid, int64(len(mime)), nil, []byte(head)})
		if err = s.store.putMail(bodyID(accountID(email), 55, uid), []byte(mime)); err != nil {
			t.Fatal(err)
		}
	}
	data, _ := json.Marshal(idx)
	if err = s.store.putMail(accountID(email), data); err != nil {
		t.Fatal(err)
	}
	mailbox := `{"version":1,"accounts":[{"id":1,"name":"Demo","email":"inbox@example.org","kind":"imap","incoming":{"host":"imap.gmail.com","port":993,"security":"tls"},"outgoing":{"host":"smtp.gmail.com","port":465,"security":"tls"}}],"folders":[{"id":2,"account":1,"name":"Inbox","kind":"inbox","remote":"INBOX","uidValidity":55,"uidSeen":10},{"id":3,"account":1,"name":"Receipts","kind":"custom"},{"id":5,"account":1,"name":"Junk E-mail","kind":"junk"}],"categories":[{"name":"Receipts","color":[30,130,130]}],"messages":{},"rules":[{"id":4,"name":"Receipts","enabled":true,"conditions":[{"type":"category","value":"Receipts"}],"actions":[{"type":"moveTo","value":3}],"account":1,"stop":true}],"nextId":11}`
	for name, value := range map[string]string{"mailbox": mailbox, "preferences": `{"neuralAfter":[1,55,10],"neuralSpam":true,"neuralLunaReview":true}`} {
		tag := "\"test\""
		_, err = s.store.db.Exec("INSERT INTO documents VALUES(?,?,?,1)", name, tag, s.store.seal("doc/"+name+"/"+tag, []byte(value)))
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Fatal(http.ListenAndServe("127.0.0.1:8792", s))
}
