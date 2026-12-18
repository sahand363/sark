package store

// Every model call that is billed to a chat is one usage row. The chat's
// header totals are the sum of these rows (plus whatever older versions
// counted before rows existed, shown as "other"), so the per-reply lines and
// the background entries add up to the header exactly.

const usageSchema = `
CREATE TABLE IF NOT EXISTS usage_log (id INTEGER PRIMARY KEY AUTOINCREMENT, chat_id INTEGER NOT NULL,
  turn INTEGER NOT NULL DEFAULT 0, msg_id INTEGER NOT NULL DEFAULT 0, kind TEXT NOT NULL, model TEXT NOT NULL DEFAULT '',
  input INTEGER NOT NULL DEFAULT 0, output INTEGER NOT NULL DEFAULT 0, cached INTEGER NOT NULL DEFAULT 0,
  cost REAL NOT NULL DEFAULT 0, created INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS usage_log_chat ON usage_log(chat_id, turn);
`

// Usage kinds. Turn kinds belong to the reply line of their turn; the rest
// are background entries.
const (
	UsageReply    = "reply"     // the request that produced the turn's answer
	UsageToolStep = "tool_step" // a request that answered with tool calls
	UsageNudge    = "nudge"     // a request made after an auto-continue nudge
	UsageSummary  = "summary"
	UsageMemory   = "memory"
	UsageTitle    = "title"
)

// Usage is one billed model call.
type Usage struct {
	ID      int64   `json:"id"`
	ChatID  int64   `json:"chat_id"`
	Turn    int64   `json:"turn"`   // the user message that started the turn
	MsgID   int64   `json:"msg_id"` // the assistant message it produced (0 = background)
	Kind    string  `json:"kind"`
	Model   string  `json:"model"`
	Input   int     `json:"input"`
	Output  int     `json:"output"`
	Cached  int     `json:"cached"`
	Cost    float64 `json:"cost"`
	Created int64   `json:"created"`
}

// TurnUsage is the sum of the requests of one turn, shown under its last
// assistant message.
type TurnUsage struct {
	Requests int     `json:"requests"`
	Input    int     `json:"input"`
	Output   int     `json:"output"`
	Cached   int     `json:"cached"`
	Cost     float64 `json:"cost"`
}

func isTurnKind(k string) bool { return k == UsageReply || k == UsageToolStep || k == UsageNudge }

// AddUsage records one call and adds it to the chat totals in one
// transaction. ctxTokens is stored as the chat's last context size when > 0.
func (s *Store) AddUsage(u *Usage, ctxTokens int) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	u.Created = now()
	r, err := tx.Exec(`INSERT INTO usage_log(chat_id,turn,msg_id,kind,model,input,output,cached,cost,created) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		u.ChatID, u.Turn, u.MsgID, u.Kind, u.Model, u.Input, u.Output, u.Cached, u.Cost, u.Created)
	if err != nil {
		return err
	}
	u.ID, _ = r.LastInsertId()
	if ctxTokens > 0 {
		_, err = tx.Exec(`UPDATE chats SET cost=cost+?,tokens_in=tokens_in+?,tokens_out=tokens_out+?,last_context_tokens=?,updated=? WHERE id=?`, u.Cost, u.Input, u.Output, ctxTokens, now(), u.ChatID)
	} else {
		_, err = tx.Exec(`UPDATE chats SET cost=cost+?,tokens_in=tokens_in+?,tokens_out=tokens_out+?,updated=? WHERE id=?`, u.Cost, u.Input, u.Output, now(), u.ChatID)
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

// ChatUsage returns every usage row of a chat, oldest first.
func (s *Store) ChatUsage(chatID int64) ([]Usage, error) {
	rows, err := s.db.Query(`SELECT id,chat_id,turn,msg_id,kind,model,input,output,cached,cost,created FROM usage_log WHERE chat_id=? ORDER BY id`, chatID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Usage
	for rows.Next() {
		var u Usage
		if err := rows.Scan(&u.ID, &u.ChatID, &u.Turn, &u.MsgID, &u.Kind, &u.Model, &u.Input, &u.Output, &u.Cached, &u.Cost, &u.Created); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// TurnTotals sums the turn rows of a chat by turn and returns, for each
// turn, its anchor (the newest assistant message of the turn) and its sum,
// plus the set of messages that belong to a turn.
func TurnTotals(us []Usage) (anchors map[int64]TurnUsage, inTurn map[int64]bool) {
	type acc struct {
		anchor int64
		t      TurnUsage
	}
	turns := map[int64]*acc{}
	inTurn = map[int64]bool{}
	for _, u := range us {
		if !isTurnKind(u.Kind) {
			continue
		}
		a := turns[u.Turn]
		if a == nil {
			a = &acc{}
			turns[u.Turn] = a
		}
		a.anchor = max(a.anchor, u.MsgID)
		a.t.Requests++
		a.t.Input += u.Input
		a.t.Output += u.Output
		a.t.Cached += u.Cached
		a.t.Cost += u.Cost
		inTurn[u.MsgID] = true
	}
	anchors = map[int64]TurnUsage{}
	for _, a := range turns {
		anchors[a.anchor] = a.t
	}
	return anchors, inTurn
}

// attachTurnUsage marks messages of a page with their turn sums.
func (s *Store) attachTurnUsage(chatID int64, msgs []StoredMessage) {
	if len(msgs) == 0 {
		return
	}
	us, err := s.ChatUsage(chatID)
	if err != nil || len(us) == 0 {
		return
	}
	anchors, in := TurnTotals(us)
	for i := range msgs {
		if t, ok := anchors[msgs[i].ID]; ok {
			t := t
			msgs[i].Turn = &t
		}
		msgs[i].InTurn = in[msgs[i].ID]
	}
}
