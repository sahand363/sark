package store

import (
	"database/sql"
	"encoding/json"
	"errors"
)

// CtxRecordsPerChat is how many request records each chat keeps.
const CtxRecordsPerChat = 200

// maxCtxRecordBytes caps one stored record.
const maxCtxRecordBytes = 400 << 10

// CtxRecord is what one model request contained (the context inspector).
type CtxRecord struct {
	ID        int64           `json:"id"`
	ChatID    int64           `json:"chat_id"`
	MessageID int64           `json:"message_id"` // the assistant message it produced (0 = none)
	Created   int64           `json:"created"`
	Data      json.RawMessage `json:"data"`
}

// AddCtxRecord stores a request record and drops the chat's oldest ones
// beyond CtxRecordsPerChat.
func (s *Store) AddCtxRecord(chatID, messageID int64, data []byte) (int64, error) {
	if len(data) > maxCtxRecordBytes || !json.Valid(data) {
		data, _ = json.Marshal(map[string]any{"error": "record too large to keep", "bytes": len(data)})
	}
	r, err := s.db.Exec(`INSERT INTO ctx_records(chat_id,message_id,created,data) VALUES(?,?,?,?)`, chatID, messageID, now(), string(data))
	if err != nil {
		return 0, err
	}
	id, _ := r.LastInsertId()
	_, _ = s.db.Exec(`DELETE FROM ctx_records WHERE chat_id=? AND id NOT IN (SELECT id FROM ctx_records WHERE chat_id=? ORDER BY id DESC LIMIT ?)`,
		chatID, chatID, CtxRecordsPerChat)
	return id, nil
}

// CtxRecordForMessage returns the record of the request that produced a message.
func (s *Store) CtxRecordForMessage(chatID, messageID int64) (CtxRecord, error) {
	var c CtxRecord
	var d string
	err := s.db.QueryRow(`SELECT id,chat_id,message_id,created,data FROM ctx_records WHERE chat_id=? AND message_id=? ORDER BY id DESC LIMIT 1`, chatID, messageID).
		Scan(&c.ID, &c.ChatID, &c.MessageID, &c.Created, &d)
	if errors.Is(err, sql.ErrNoRows) {
		return c, ErrNotFound
	}
	c.Data = json.RawMessage(d)
	return c, err
}

// CtxRecordCount returns how many records a chat keeps (tests).
func (s *Store) CtxRecordCount(chatID int64) int {
	n := 0
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM ctx_records WHERE chat_id=?`, chatID).Scan(&n)
	return n
}
