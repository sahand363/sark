package server

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/sahand363/sark/internal/llm"
	"github.com/sahand363/sark/internal/store"
)

func TestTracesAndMessagesPagingAPI(t *testing.T) {
	s, _ := testServer(t)
	mux := mustMux(s)
	c := &store.Chat{Title: "p"}
	if err := s.st.CreateChat(c); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 300; i++ {
		s.st.AddTrace(c.ID, "tool_call", map[string]int{"i": i})
	}
	for i := 0; i < 130; i++ {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		s.st.AddMessage(&store.StoredMessage{ChatID: c.ID, Msg: llm.Message{Role: role, Content: "m"}})
	}
	w, m := do(t, mux, "GET", fmt.Sprintf("/api/traces?chat_id=%d&page=0&size=40", c.ID), nil)
	if w.Code != 200 || m["total"].(float64) != 300 || m["pages"].(float64) != 8 || m["page"].(float64) != 8 || len(m["items"].([]any)) != 20 {
		t.Fatalf("last page: %d %v %v %v", w.Code, m["total"], m["pages"], m["page"])
	}
	_, m = do(t, mux, "GET", fmt.Sprintf("/api/traces?chat_id=%d&page=3&size=40", c.ID), nil)
	if m["page"].(float64) != 3 || len(m["items"].([]any)) != 40 {
		t.Fatalf("page 3: %v", m["page"])
	}
	_, m = do(t, mux, "GET", fmt.Sprintf("/api/traces?chat_id=%d&page=1&size=100000", c.ID), nil)
	if m["size"].(float64) != 500 {
		t.Fatalf("size not clamped: %v", m["size"])
	}
	msgs, _ := s.st.Messages(c.ID, 0)
	_, m = do(t, mux, "GET", fmt.Sprintf("/api/traces?chat_id=%d&msg_id=%d&size=40", c.ID, msgs[1].ID), nil)
	if m["focus_id"] == nil || m["page"] == nil {
		t.Fatalf("msg_id: %v", m)
	}
	// old live form still returns a plain list
	w, _ = do(t, mux, "GET", fmt.Sprintf("/api/traces?chat_id=%d&after=0", c.ID), nil)
	if w.Body.Bytes()[0] != '[' {
		t.Fatal("after= should return a list")
	}
	_, m = do(t, mux, "GET", fmt.Sprintf("/api/chats/%d?page_size=50", c.ID), nil)
	mp := m["msg_page"].(map[string]any)
	if len(m["messages"].([]any)) != 30 || mp["pages"].(float64) != 3 || mp["page"].(float64) != 3 {
		t.Fatalf("chat lazy: %d msgs %v", len(m["messages"].([]any)), mp)
	}
	_, m = do(t, mux, "GET", fmt.Sprintf("/api/chats/%d/messages?page=1&size=50", c.ID), nil)
	if len(m["items"].([]any)) != 50 || m["page"].(float64) != 1 {
		t.Fatalf("messages page 1: %v", m["page"])
	}
	_, m = do(t, mux, "GET", fmt.Sprintf("/api/chats/%d", c.ID), nil)
	if len(m["messages"].([]any)) != 130 || m["msg_page"] != nil {
		t.Fatal("without page_size all messages come back")
	}
}

func mustMux(s *Server) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/traces", s.traces)
	mux.HandleFunc("GET /api/chats/{id}", s.getChat)
	mux.HandleFunc("GET /api/chats/{id}/messages", s.chatMessages)
	return mux
}
