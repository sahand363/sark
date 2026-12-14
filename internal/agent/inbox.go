package agent

import (
	"encoding/json"
	"fmt"
	"log"
	"sync/atomic"
	"time"

	"github.com/sahand363/sark/internal/llm"
	"github.com/sahand363/sark/internal/store"
)

// Mid-run messages: a message sent while a chat is running waits in the
// run's inbox (also saved under the KV key inbox:<chat>, so a restart does
// not lose it) and is added to the conversation before the next model call.

// MidRunPrefix starts a mid-run message as the model sees it.
const MidRunPrefix = "[New message from user while you were working]"

var queueSeq atomic.Int64

func nextQueueID() int64 {
	if queueSeq.Load() == 0 {
		queueSeq.CompareAndSwap(0, time.Now().UnixNano())
	}
	return queueSeq.Add(1)
}

func inboxKey(chatID int64) string { return fmt.Sprintf("inbox:%d", chatID) }

// saveInbox persists the run's unread messages ("" when none).
func (a *Agent) saveInbox(r *Run) {
	r.saveMu.Lock()
	defer r.saveMu.Unlock()
	v := ""
	if q := r.inboxSnapshot(); len(q) > 0 {
		b, err := json.Marshal(q)
		if err != nil {
			log.Printf("inbox: %v", err)
			return
		}
		v = string(b)
	}
	if err := a.st.SetKV(inboxKey(r.ChatID), v); err != nil {
		log.Printf("inbox: %v", err)
	}
}

// deliver adds queued messages to the conversation, in order.
func (a *Agent) deliver(r *Run, q []queuedMsg) {
	for _, m := range q {
		sm := a.storeMidRun(r.ChatID, m)
		if sm == nil {
			continue
		}
		r.emit("dequeued", map[string]any{"id": m.ID})
		r.emit("message", sm)
	}
	a.saveInbox(r)
}

func (a *Agent) storeMidRun(chatID int64, m queuedMsg) *store.StoredMessage {
	text := a.withNote(chatID, a.withEditorChanges(chatID, m.Text))
	sm := &store.StoredMessage{ChatID: chatID, Msg: llm.Message{Role: "user", Content: text, Images: m.Images, MidRun: true}}
	if err := a.st.AddMessage(sm); err != nil {
		log.Printf("save queued message: %v", err)
		return nil
	}
	return sm
}

// restartWith starts a new run for messages that arrived just as the
// previous run finished: the first starts it, the rest queue behind it.
func (a *Agent) restartWith(chatID int64, q []queuedMsg) {
	for _, m := range q {
		if _, err := a.Send(chatID, m.Text, m.Images...); err != nil {
			log.Printf("restart with queued message: %v", err)
			_ = a.storeMidRun(chatID, m)
		}
	}
}

// Interrupt cancels only the tool call the chat's run is executing. The tool
// returns "interrupted by user" and the loop goes on to read new messages.
// It reports false when no tool call is running.
func (a *Agent) Interrupt(chatID int64) bool {
	r := a.Get(chatID)
	if r == nil || r.Finished() {
		return false
	}
	if !r.interrupt() {
		return false
	}
	r.emit("notice", "Interrupted the current step.")
	return true
}

// RecoverInboxes saves messages that were still queued when the server
// stopped into their chats, so nothing the user sent is lost.
func (a *Agent) RecoverInboxes() {
	chats, err := a.st.ListChats()
	if err != nil {
		return
	}
	for _, c := range chats {
		v, _ := a.st.GetKV(inboxKey(c.ID))
		if v == "" {
			continue
		}
		var q []queuedMsg
		if err := json.Unmarshal([]byte(v), &q); err == nil {
			for _, m := range q {
				_ = a.storeMidRun(c.ID, m)
			}
		}
		_ = a.st.SetKV(inboxKey(c.ID), "")
	}
}

// midRunText is how a mid-run message reads in the model's history.
func midRunText(m llm.Message) string {
	if !m.MidRun || m.Role != "user" {
		return m.Content
	}
	return MidRunPrefix + "\n" + m.Content
}
